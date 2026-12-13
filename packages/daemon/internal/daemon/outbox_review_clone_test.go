package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The removal of an issue's workspace at its linger's expiry removes the retired review clone an
// earlier build kept for the issue's reviewer with it, so no reviewed issue leaves that checkout
// on the daemon's host. A removal whose issue has no retired clone removes nothing else.
func TestAWorkspaceRemovalRemovesTheReviewCloneWithIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, project: "legion", log: quietLogger(),
		stateDir: t.TempDir(),
		remove:   func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil },
	}
	review, err := workspace.ReviewLocation(runner.stateDir, ghrepo.MustParse(issue.Repo), issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(review, ".jj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(review, "notes.txt"), []byte("head\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row := mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: issue.Generation}, time.Now())
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute workspace removal: %v", err)
	}
	if removals != 1 {
		t.Fatalf("the issue's workspace was removed %d times, want once", removals)
	}
	for _, gone := range []string{review, review + ".removing"} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there after the workspace's removal: %v", gone, err)
		}
	}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("a removal with no review clone left: %v", err)
	}
}

// A tmux review fetches the commits its issue's shared clone lacks from GitHub at the name a
// configured rename serves, and under a configured git origin from the repository the shared clone
// is provisioned from there, its recorded name, never the renamed one the base does not mirror.
func TestAReviewFetchReachesTheRepositoryItsSharedCloneHolds(t *testing.T) {
	t.Parallel()
	recorded, served := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("acme-corp/gadgets")
	if got, want := reviewFetchURL(workspace.GitOrigin{}, recorded, served), workspace.GitHubURL(served); got != want {
		t.Errorf("with no git origin the review fetches from %s, want GitHub's %s", got, want)
	}
	origin := workspace.GitOrigin{Base: "https://git.example.test/mirror"}
	if got, want := reviewFetchURL(origin, recorded, served), origin.URL(recorded); got != want {
		t.Errorf("under %s the review fetches from %s, want the shared clone's %s", origin.Base, got, want)
	}
}
