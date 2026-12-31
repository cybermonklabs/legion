//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func ListRead(t *testing.T, handler http.Handler, target string, options apitest.ListReadOptions) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	if options.Counted {
		ctx = context.WithValue(ctx, apitest.CountedRead{}, true)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", cmp.Or(options.Login, "alice"))
	if options.Trees {
		request.Header.Set(texttrees.Header, "1")
	}
	if options.Gzip {
		request.Header.Set("Accept-Encoding", "gzip")
	}
	if options.Etag != "" {
		request.Header.Set("If-None-Match", options.Etag)
	}
	if options.Timed {
		request.Header.Set(contracts.DispatchTimingHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func RequireListVary(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	named := map[string]bool{}
	for _, line := range response.Header().Values("Vary") {
		for _, field := range strings.Split(line, ",") {
			named[http.CanonicalHeaderKey(strings.TrimSpace(field))] = true
		}
	}
	for _, want := range []string{texttrees.Header, "Accept-Encoding"} {
		if !named[http.CanonicalHeaderKey(want)] {
			t.Errorf("%s: Vary = %q, want %s named in it", what, response.Header().Values("Vary"), want)
		}
	}
}
