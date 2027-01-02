//go:build unix

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/roundtrip"
)

func TestGitHubSessionPassesARoleSessionsRedirectToTheClient(t *testing.T) {
	t.Parallel()
	const (
		archive = "https://codeload.github.com"
		tarball = "/repos/example-org/widgets/tarball/main"
		tarPath = "/example-org/widgets/legacy.tar.gz/refs/heads/main"
		zipPath = "/example-org/widgets/legacy.zip/refs/heads/main"
		signed  = "?token=fixture-archive-token"
		asset   = "/repos/example-org/widgets/releases/assets/42"
		object  = "/github-production-release-asset-2e65be/1296269/fixture-asset?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=fixture"
	)
	for _, row := range []struct{ name, method, source, location string }{
		{"tarball", http.MethodGet, tarball, archive + tarPath},
		{"signed tarball", http.MethodGet, tarball, archive + tarPath + signed},
		{"zipball", http.MethodGet, "/repos/example-org/widgets/zipball/main", archive + zipPath + signed},
		{"default branch", http.MethodGet, "/repos/example-org/widgets/tarball", archive + tarPath + signed},
		{"repository by id", http.MethodGet, "/repositories/1296269/tarball/main", archive + tarPath + signed},
		{"head", http.MethodHead, tarball, archive + tarPath + signed},
		{"release asset", http.MethodGet, asset, "https://objects.githubusercontent.com" + object},
		{"release asset on release-assets", http.MethodGet, asset, "https://release-assets.githubusercontent.com" + object},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var sent []*http.Request
			upstream := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
				sent = append(sent, req)
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {row.location}},
					Body:       http.NoBody,
					Request:    req,
				}, nil
			})
			relay := newGitHubSessionRelay("fixture-marker", "fixture-proxy", false, false, upstream, nil, nil, io.Discard, func() {})
			req := httptest.NewRequestWithContext(t.Context(), row.method, row.source, nil)
			req.Host = "api.github.com"
			req.Header.Set("Authorization", "Bearer fixture-marker")
			response := httptest.NewRecorder()
			relay.ServeHTTP(response, req)
			if location := response.Header().Get("Location"); response.Code != http.StatusFound || location != row.location || len(sent) != 1 {
				t.Fatalf("relay answered %d with Location %q after %d upstream requests; want 302 with %q after one", response.Code, location, len(sent), row.location)
			}
			if api := sent[0]; api.Method != row.method || api.URL.Host != "api.github.com" || api.URL.Path != row.source || api.Header.Get("Authorization") != "Bearer fixture-proxy" {
				t.Fatalf("the API request was %s %s%s with Authorization %q; want the authenticated %s api.github.com%s", api.Method, api.URL.Host, api.URL.Path, api.Header.Get("Authorization"), row.method, row.source)
			}
		})
	}
}
