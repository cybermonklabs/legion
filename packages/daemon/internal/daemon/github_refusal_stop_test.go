package daemon

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestGitHubBoundaryRefusalIsWrittenOnlyAtTheStop(t *testing.T) {
	t.Parallel()
	t.Run("a permanent answer stops the base rule read", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/rules/branches/main" {
				t.Errorf("base rule read did not stop; requested %s", r.URL.Path)
			}
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		}))
		defer server.Close()
		pool := reviewPermissionPool(t)
		workflow := reviewPermissionRuntime(pool, server.URL, quietLogger())
		client := githubrest.Client{Token: "test-token", API: server.URL}
		pr := record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 42}
		for range 2 {
			if rules := workflow.readBaseRules(t.Context(), client, pr, "main"); rules.Unread == "" {
				t.Fatal("a refused rules read must leave the base rules unread")
			}
		}
		queued := noticesOfKind(t, pool, pr.Issue, record.BoundaryRefusedNotice)
		if len(queued) != 1 {
			t.Fatalf("permanently refused base rule reads wrote %d boundary_refused notices; want 1", len(queued))
		}
		checkBoundaryNotice(t, queued[0], "github", string(fault.GitHubBaseRules), "403")
	})
}
