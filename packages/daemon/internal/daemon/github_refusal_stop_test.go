package daemon

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestGitHubBoundaryRefusalIsWrittenOnlyAtTheStop(t *testing.T) {
	t.Parallel()
	t.Run("the conflict confirm row reads again", func(t *testing.T) {
		rig := newReadRig(t, captureInImplementing, func(attempt int32) pullAnswer {
			if attempt == 1 {
				return pullAnswer{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}
			}
			return cleanPull
		})
		first := time.Now().UTC().Truncate(time.Microsecond)
		rig.firstRead(t, first)
		if ran := runSecondReads(t, rig.runner, first.Add(time.Minute)); ran != 1 {
			t.Fatalf("ran %d second reads, want one", ran)
		}
		due, attempts, queued := secondReadRow(t, rig.pool)
		if !queued || attempts != 1 {
			t.Fatalf("conflict confirm row queued = %t after %d attempts, want a retry", queued, attempts)
		}
		if got := len(noticesOfKind(t, rig.pool, "CAPTURE-1", record.BoundaryRefusedNotice)); got != 0 {
			t.Errorf("conflict confirm waits to read again but wrote %d boundary_refused notices; want 0", got)
		}
		if ran := runSecondReads(t, rig.runner, due); ran != 1 || rig.reads.Load() != 2 {
			t.Fatalf("retry ran %d rows and total reads = %d; want one row and two reads", ran, rig.reads.Load())
		}
	})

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
