package mcpserver

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/hivecommons/dibs/pkg/ratelimit"
)

// A tool can only answer in-band, inside an HTTP 200. Clients such as
// `dibs ingest` recognize rate limiting by the HTTP status alone, so a
// refused submit_idea leaves its rejection in the request context and
// rejectionWriter sends that in place of the SDK's response.

type rejectionKey struct{}

// rejectSubmission records the refusal for the HTTP layer and returns the
// error the tool reports in-band, which is what a batch caller sees.
func rejectSubmission(ctx context.Context, err error) error {
	rej := ratelimit.RejectionFor(err)
	if rej == nil {
		return err
	}
	if rej.Status == http.StatusServiceUnavailable {
		slog.Error("rate limit store failed", "tool", "submit_idea", "err", err)
	}
	if slot, ok := ctx.Value(rejectionKey{}).(*atomic.Pointer[ratelimit.Rejection]); ok {
		slot.Store(rej)
	}
	return errors.New(rej.Message)
}

// serveWithRejection runs next so that a refused submit_idea answers with
// the HTTP status of its rejection. A JSON-RPC batch keeps the in-band
// error: one status for the whole batch would hide calls that succeeded and
// make the client submit them again.
func serveWithRejection(next http.Handler, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Body == nil || isBatch(w, r) {
		next.ServeHTTP(w, r)
		return
	}
	slot := &atomic.Pointer[ratelimit.Rejection]{}
	r = r.WithContext(context.WithValue(r.Context(), rejectionKey{}, slot))
	next.ServeHTTP(&rejectionWriter{ResponseWriter: w, slot: slot}, r)
}

// isBatch reports whether the body is a JSON array. It consumes only leading
// whitespace, under the endpoint's body limit; a read error resurfaces when
// the SDK reads the body.
func isBatch(w http.ResponseWriter, r *http.Request) bool {
	limited := http.MaxBytesReader(w, r.Body, maxMCPRequestBytes)
	br := bufio.NewReader(limited)
	r.Body = struct {
		io.Reader
		io.Closer
	}{br, limited}
	for {
		b, err := br.ReadByte()
		if err != nil {
			return false
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		_ = br.UnreadByte()
		return b == '['
	}
}

// rejectionWriter replaces a response that has not started yet with the
// recorded rejection, if any, and drops what the SDK writes instead.
type rejectionWriter struct {
	http.ResponseWriter
	slot     *atomic.Pointer[ratelimit.Rejection]
	started  bool
	rejected bool
}

// start settles, on the first write, which response is sent.
func (w *rejectionWriter) start() {
	if w.started {
		return
	}
	w.started = true
	rej := w.slot.Load()
	if rej == nil {
		return
	}
	w.rejected = true
	w.Header().Del("X-Accel-Buffering")
	rej.Write(w.ResponseWriter)
}

func (w *rejectionWriter) WriteHeader(code int) {
	if w.start(); !w.rejected {
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *rejectionWriter) Write(b []byte) (int, error) {
	if w.start(); w.rejected {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// FlushError lets http.ResponseController flush SSE events through the
// wrapper. A flush sends the headers, so it counts as starting the response.
func (w *rejectionWriter) FlushError() error {
	w.start()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *rejectionWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
