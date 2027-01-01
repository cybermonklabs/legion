package lag

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestBehindWithoutTokenSendsNoRequest fails if a branch-activity client without a
// GitHub token sends any request: an anonymous call spends the hourly limit that
// every pod behind the cluster's address shares.
func TestBehindWithoutTokenSendsNoRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client func(baseURL string) *Client
	}{
		{"empty_token", func(baseURL string) *Client { return NewClientForURL("", baseURL) }},
		{"client_without_token", func(baseURL string) *Client { return &Client{GitHub: NewClientForURL("fixture-token", baseURL).GitHub} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.NotFound(w, r)
			}))
			t.Cleanup(server.Close)
			got, err := tc.client(server.URL+"/").Behind(t.Context(), lagRepo, lagRepoID, lagBranch, base, lagAt)
			if n := requests.Load(); n != 0 || err == nil {
				t.Errorf("Behind without a token = %v, %v after %d GitHub requests, want an error and no request", got, err, n)
			}
		})
	}
}

// TestBehindWithTokenSendsTheToken fails if a branch-activity client with a GitHub
// token sends no request, or sends a request without that token as its bearer
// credential. It is the control for TestBehindWithoutTokenSendsNoRequest: a client
// that refused every request would pass that test and fail this one.
func TestBehindWithTokenSendsTheToken(t *testing.T) {
	const token = "fixture-token"
	var requests, unauthorized atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			unauthorized.Add(1)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	got, err := NewClientForURL(token, server.URL+"/").Behind(t.Context(), lagRepo, lagRepoID, lagBranch, base, lagAt)
	if n, bad := requests.Load(), unauthorized.Load(); n == 0 || bad != 0 {
		t.Errorf("Behind with a token = %v, %v after %d GitHub requests, %d without the token; want at least one request, each with the token", got, err, n, bad)
	}
}
