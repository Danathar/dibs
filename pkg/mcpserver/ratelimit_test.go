package mcpserver

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/dibs/pkg/ratelimit"
)

// limitedHandler serves the MCP endpoint with a budget of one idea an hour.
func limitedHandler(t *testing.T) (*tools, http.Handler, string) {
	t.Helper()
	tls := newTestTools(t)
	dir := filepath.Join(t.TempDir(), "limits")
	l, err := ratelimit.New(dir, map[ratelimit.Op]ratelimit.Budget{ratelimit.OpCreate: {PerHour: 1}})
	if err != nil {
		t.Fatalf("ratelimit.New: %v", err)
	}
	tls.cfg.Limiter = l
	return tls, NewHandler(tls.cfg), dir
}

const submitCall = `{"jsonrpc":"2.0","id":ID,"method":"tools/call","params":{"name":"submit_idea","arguments":{"title":"T","description":"D"}}}`

func submitBody(id string) string { return strings.Replace(submitCall, "ID", id, 1) }

func postMCP(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer github-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func storedIdeas(t *testing.T, tls *tools) int {
	t.Helper()
	ideas, err := tls.cfg.Store.ListByAuthor("alice")
	if err != nil {
		t.Fatal(err)
	}
	return len(ideas)
}

func TestSubmitIdeaRateLimitedAsHTTP429(t *testing.T) {
	tls, h, _ := limitedHandler(t)
	if rec := postMCP(h, submitBody("1")); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("first submit = %d: %s", rec.Code, rec.Body.String())
	}
	rec := postMCP(h, " \r\n\t"+submitBody("2"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("second submit = %d, Retry-After %q: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := strings.TrimSpace(rec.Body.String()); !strings.HasPrefix(got, `{"error":"You have reached the limit for new ideas.`) || strings.Contains(got, "\n") {
		t.Errorf("body = %q, want only the rejection", got)
	}
	if n := storedIdeas(t, tls); n != 1 {
		t.Fatalf("stored %d ideas, want 1", n)
	}
	// Tools without a budget still work.
	if rec := postMCP(h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_my_ideas","arguments":{}}}`); rec.Code != http.StatusOK {
		t.Fatalf("list_my_ideas = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSubmitIdeaBatchKeepsInBandError(t *testing.T) {
	tls, h, _ := limitedHandler(t)
	rec := postMCP(h, "\n["+submitBody("1")+","+submitBody("2")+"]")
	if rec.Code != http.StatusOK {
		t.Fatalf("batch = %d: %s", rec.Code, rec.Body.String())
	}
	if n := strings.Count(rec.Body.String(), "You have reached the limit"); n != 1 {
		t.Fatalf("limit errors = %d, want 1: %s", n, rec.Body.String())
	}
	if n := storedIdeas(t, tls); n != 1 {
		t.Fatalf("stored %d ideas, want 1", n)
	}
}

func TestSubmitIdeaLimiterFailureAsHTTP503(t *testing.T) {
	tls, h, dir := limitedHandler(t)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	rec := postMCP(h, submitBody("1"))
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), dir) {
		t.Fatalf("submit = %d: %s, want a generic 503", rec.Code, rec.Body.String())
	}
	if n := storedIdeas(t, tls); n != 0 {
		t.Fatalf("stored %d ideas, want 0", n)
	}
}

func TestRejectSubmissionPassesOtherErrors(t *testing.T) {
	other := errors.New("other")
	if got := rejectSubmission(context.Background(), other); got != other {
		t.Fatalf("err = %v, want it unchanged", got)
	}
}

func TestOversizedWhitespaceBodyIsRefused(t *testing.T) {
	_, h, _ := limitedHandler(t)
	if rec := postMCP(h, strings.Repeat(" ", maxMCPRequestBytes+1)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
	}
}

func TestRejectionWriterPassesThroughWithoutRejection(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
	serveWithRejection(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.Copy(w, r.Body)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush: %v", err)
		}
		if _, ok := w.(interface{ Unwrap() http.ResponseWriter }).Unwrap().(*httptest.ResponseRecorder); !ok {
			t.Error("Unwrap does not reach the underlying writer")
		}
	}), rec, req)
	if rec.Code != http.StatusAccepted || rec.Body.String() != "{}" || !rec.Flushed {
		t.Fatalf("response = %d %q flushed=%v", rec.Code, rec.Body.String(), rec.Flushed)
	}
}
