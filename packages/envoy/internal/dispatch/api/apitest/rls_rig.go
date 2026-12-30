//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func ServeAnswer(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return testwait.Receive(t, request.Method+" "+request.URL.String()+" to answer", answered)
}

var (
	CompatibilityDigest      = regexp.MustCompile(`sha256:[0-9a-f]{64}`)
	CompatibilitySecret      = regexp.MustCompile(`"(token|secret)":"[^"]*"`)
	CompatibilityBodyTag     = regexp.MustCompile(`(its ETag is \\"[0-9]+-)[0-9a-f]{64}`)
	CompatibilityHexTag      = regexp.MustCompile(`(tour-|session-tour-[a-z]+-|arch-|mapped-|snippet-)[0-9a-f]{8}`)
	CompatibilityEventTag    = regexp.MustCompile(`tour-envelope-[0-9a-f-]+`)
	CompatibilityEventID     = regexp.MustCompile(`"event_id":[0-9]+`)
	CompatibilityTokenPrefix = regexp.MustCompile(`"prefix":"[A-Za-z0-9_-]{8}"`)
)
