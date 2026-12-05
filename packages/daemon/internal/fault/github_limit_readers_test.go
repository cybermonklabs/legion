package fault_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

func TestTheGitHubRateLimitReadersAgree(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
		limit  bool
	}{
		{"primary without headers", http.StatusForbidden, `{"message":"API rate limit exceeded"}`, true},
		{"secondary without headers", http.StatusForbidden, `{"message":"You have exceeded a secondary rate limit"}`, true},
		{"429", http.StatusTooManyRequests, `{}`, true},
		{"plain 403", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, op := range fault.Operations() {
				if op.Boundary != fault.GitHubBoundary {
					continue
				}
				got := fault.GitHub(op.Op, row.status, nil, row.body) == fault.Transient
				if (row.limit || op.Op == fault.GitHubRateLimit || op.Op == fault.GitHubRepositoryLimit) && got != row.limit {
					t.Errorf("%s transient = %v, want %v", op.Op, got, row.limit)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}))
			defer server.Close()
			counter := githubrate.NewCounter()
			counter.Register("test-token", "test-installation")
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer test-token")
			response, err := (&http.Client{Transport: counter.Transport(nil)}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if noted := !counter.SecondaryUntil("test-installation").IsZero(); noted != row.limit {
				t.Errorf("counter noted a wait = %v, want %v", noted, row.limit)
			}
		})
	}
}
