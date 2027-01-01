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
