package server

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/dibs/pkg/auth"
	"github.com/hivecommons/dibs/pkg/deps"
	"github.com/hivecommons/dibs/pkg/match"
	"github.com/hivecommons/dibs/pkg/ratelimit"
	"github.com/hivecommons/dibs/pkg/registry"
	"github.com/hivecommons/dibs/pkg/store"
)

// TestRateLimitsAcrossSessionsAndBasePath exercises the assembled server: two
// sessions of one identity share a budget, at the root and behind a prefix,
// and a refused refinement never reaches the LLM.
func TestRateLimitsAcrossSessionsAndBasePath(t *testing.T) {
	for _, base := range []string{"", "/ideas"} {
		t.Run("base="+base, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.New(dir)
			if err != nil {
				t.Fatal(err)
			}
			reg, err := registry.New(dir)
			if err != nil {
				t.Fatal(err)
			}
			one := ratelimit.Budget{PerHour: 1}
			limiter, err := ratelimit.New(dir, map[ratelimit.Op]ratelimit.Budget{ratelimit.OpCreate: one, ratelimit.OpRefine: one})
			if err != nil {
				t.Fatal(err)
			}
			var llmCalls atomic.Int64
			llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				llmCalls.Add(1)
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Title\n\nBody"}}]}`))
			}))
			defer llm.Close()
			h := New(Config{
				BasePath: base,
				Hub: &auth.FakeHub{Sessions: map[string]auth.Identity{
					"laptop": {Username: "alice"},
					"phone":  {Username: "Alice"},
				}},
				Deps: deps.Deps{Store: st, Registry: reg, Limiter: limiter, Engine: &match.Engine{Store: st, Registry: reg, LLM: &match.LLM{BaseURL: llm.URL}}},
			})
			idea := map[string]string{"title": "T", "body": "B", "visibility": "private"}
			for path, ok := range map[string]int{"/api/ideas": http.StatusCreated, "/api/refine": http.StatusOK} {
				if rec := doJSON(t, h, "POST", base+path, "laptop", idea); rec.Code != ok {
					t.Fatalf("%s first = %d: %s", path, rec.Code, rec.Body.String())
				}
				rec := doJSON(t, h, "POST", base+path, "phone", idea)
				if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
					t.Fatalf("%s second session = %d, Retry-After %q", path, rec.Code, rec.Header().Get("Retry-After"))
				}
			}
			if n := llmCalls.Load(); n != 1 {
				t.Fatalf("LLM calls = %d, want 1", n)
			}
			// An unauthenticated request is rejected before the limiter.
			if rec := doJSON(t, h, "POST", base+"/api/ideas", "", idea); rec.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous = %d, want 401", rec.Code)
			}
		})
	}
}
