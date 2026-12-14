package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewCloneRemoval is an outbox whose acts are the ones given, the workspace removal row of an
// issue whose linger expired, that issue's workspace, and the retired review clone an earlier
// build kept for the issue's reviewer, with its `.jj` and a file.
type reviewCloneRemoval struct {
	runner  *outbox
	row     record.OutboxRow
	working workspace.Workspace
	review  string
}

func newReviewCloneRemoval(t *testing.T, acts workspaceActs) *reviewCloneRemoval {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, project: "legion", log: quietLogger(),
		stateDir: t.TempDir(),
		acts:     acts,
	}
	working, err := workspace.Location(runner.stateDir, ghrepo.MustParse(issue.Repo), issue.Key)
	if err != nil {
		t.Fatal(err)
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
	return &reviewCloneRemoval{runner: runner, row: row, working: working, review: review}
}

// gone fails t unless the retired review clone, and the name a removal moves it aside to, are
// both gone.
func (r *reviewCloneRemoval) gone(t *testing.T) {
	t.Helper()
	for _, gone := range []string{r.review, r.review + ".removing"} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there after the workspace's removal: %v", gone, err)
		}
	}
}

// The removal of an issue's workspace at its linger's expiry removes the retired review clone an
// earlier build kept for the issue's reviewer with it, so no reviewed issue leaves that checkout
// on the daemon's host. A removal whose issue has no retired clone removes nothing else.
func TestAWorkspaceRemovalRemovesTheReviewCloneWithIt(t *testing.T) {
	t.Parallel()
	removals := 0
	rig := newReviewCloneRemoval(t, outboxActs{
		remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil },
	})
	if err := rig.runner.execute(context.Background(), rig.row); err != nil {
		t.Fatalf("execute workspace removal: %v", err)
	}
	if removals != 1 {
		t.Fatalf("the issue's workspace was removed %d times, want once", removals)
	}
	rig.gone(t)
	if err := rig.runner.execute(context.Background(), rig.row); err != nil {
		t.Fatalf("a removal with no review clone left: %v", err)
	}
}

// answeringSwitch is a paneuser.Switch that answers each act at once with its done line, as a
// helper that made the act answers, and records the op and the act of each request it is sent.
// during, where set, runs while the act is in flight, before its answer.
type answeringSwitch struct {
	mu     sync.Mutex
	ops    []string
	during func()
}

var _ paneuser.Switch = (*answeringSwitch)(nil)

func (s *answeringSwitch) Host(_ context.Context, op string, request any, answer func(line []byte) error) error {
	asked, _ := request.(paneuser.WorkspaceRequest)
	s.mu.Lock()
	s.ops = append(s.ops, op+" "+asked.Act)
	s.mu.Unlock()
	if s.during != nil {
		s.during()
	}
	return answer([]byte(`{"kind":"` + paneuser.LineDone + `"}`))
}

// took is the op and the act of each request the daemon sent, in order.
func (s *answeringSwitch) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

// A retired review clone is the daemon's own under either mode, kept by a build before the shared
// review under a `reviews` the pane user never writes, so under a pane user the removal of its
// issue's workspace removes it in the daemon's own process too: the switch takes the workspace's
// removal alone. The clone goes under the issue's turn, the lock the workspace's removal holds, so
// an act of the issue that waited for that turn never finds the clone still there.
func TestAWorkspaceRemovalUnderAPaneUserRemovesTheReviewCloneInThisProcessUnderTheIssuesTurn(t *testing.T) {
	t.Parallel()
	host := &answeringSwitch{}
	rig := newReviewCloneRemoval(t, newPaneActs(paneUserOf(t, rigPaneUser, host), nil, ""))
	next := make(chan error, 1)
	host.during = func() {
		// The issue's turn is taken while the removal holds it, so it is the same turn, and the
		// wait for it ends only once the removal lets it go.
		turn, release := rig.runner.provisions.issues.take(rig.working.Dir)
		go func() {
			defer release()
			turn.Lock()
			defer turn.Unlock()
			_, err := os.Lstat(rig.review)
			next <- err
		}()
	}
	if err := rig.runner.execute(context.Background(), rig.row); err != nil {
		t.Fatalf("execute workspace removal: %v", err)
	}
	if took, want := host.took(), []string{paneuser.OpWorkspace + " " + paneuser.ActRemoveIssue}; !slices.Equal(took, want) {
		t.Fatalf("the switch took %q, want the workspace's removal alone, %q", took, want)
	}
	rig.gone(t)
	if err := testwait.Receive(t, "the issue's next turn", next); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the issue's next turn found the retired review clone %s: %v", rig.review, err)
	}
}

// A tmux review fetches the commits its issue's shared clone lacks from the reviewed pull
// request's repository on GitHub at the name a configured rename serves, and under a configured
// git origin from that repository there by its recorded name, never the renamed one the base does
// not mirror.
func TestAReviewFetchReachesTheReviewedRepositoryByTheNameItsOriginHolds(t *testing.T) {
	t.Parallel()
	recorded, served := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("acme-corp/gadgets")
	if got, want := reviewFetchURL(workspace.GitOrigin{}, recorded, served), workspace.GitHubURL(served); got != want {
		t.Errorf("with no git origin the review fetches from %s, want GitHub's %s", got, want)
	}
	origin := workspace.GitOrigin{Base: "https://git.example.test/mirror"}
	if got, want := reviewFetchURL(origin, recorded, served), origin.URL(recorded); got != want {
		t.Errorf("under %s the review fetches from %s, want the recorded name's %s", origin.Base, got, want)
	}
}
