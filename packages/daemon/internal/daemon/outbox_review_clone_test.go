package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The removal of an issue's workspace at its linger's expiry removes the retired review clone an
// earlier build kept for the issue's reviewer with it, so no reviewed issue leaves that checkout
// on the daemon's host. A removal whose issue has no retired clone removes nothing else. Another
// issue's claim blocked inside a runtime call while this removal runs holds nothing of it.
func TestAWorkspaceRemovalRemovesTheReviewCloneWithIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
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
	// Another issue can be blocked inside a runtime call while this cleanup retires nothing.
	otherToken := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)
	other := liveClaim(2, otherToken, sup.deps.PluginContract)
	other.Token, other.Project, other.Tree, other.Issue, other.Role = otherToken, "legion", "LEGION-209", "LEGION-209", claim.RoleImplementer
	other.State = supervise.StateIdle
	machine, _, err := sup.Create(t.Context(), other, "")
	if err != nil {
		t.Fatal(err)
	}
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	rt.HoldResume(func() {
		close(entered)
		<-released
	})
	relaunched := make(chan error, 1)
	go func() {
		relaunched <- machine.Handle(context.Background(), supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: *other.Locator, Kind: runtime.Gone, Detail: "the process ended"},
		})
	}()
	testwait.Receive(t, "the other issue's runtime call holding its machine lock", entered)
	removed := make(chan error, 1)
	go func() { removed <- runner.execute(context.Background(), row) }()
	if err := testwait.Receive(t, "workspace cleanup while another issue's runtime lock is held", removed); err != nil {
		t.Fatalf("execute workspace removal: %v", err)
	}
	release()
	if err := testwait.Receive(t, "the other issue's released relaunch", relaunched); err != nil {
		t.Fatalf("finish the unrelated relaunch: %v", err)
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

// A review role the deployment defines works in the issue's workspace, as the reviewer does, so
// the removal of that workspace, with the retired review clone beside it, waits while any such
// role's claim of the issue still runs, and runs once every one of them has retired. Another
// issue's retired clone stays.
func TestCustomReviewWorkKeepsTheWorkspaceUntilItsClaimRetires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, project: "legion",
		log: quietLogger(), stateDir: t.TempDir(),
		remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }}
	repo := ghrepo.MustParse(issue.Repo)
	retired, err := workspace.ReviewLocation(runner.stateDir, repo, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(retired, 0o700); err != nil {
		t.Fatal(err)
	}
	var machines []*supervise.Machine
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		token, err := claim.NewToken("legion", issue.Key, role)
		if err != nil {
			t.Fatal(err)
		}
		machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Key, Issue: issue.Key, Role: role, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatal(err)
		}
		machines = append(machines, machine)
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatal(err)
		}
	}
	other, err := workspace.ReviewLocation(runner.stateDir, repo, "LEGION-2080")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	row := mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: issue.Generation}, time.Now())
	for _, machine := range machines {
		if err := runner.execute(ctx, row); err == nil || removals != 0 {
			t.Fatalf("removal while %s runs = %v, removals %d, want a wait", machine.Claim().Role, err, removals)
		}
		if _, err := os.Stat(retired); err != nil {
			t.Fatalf("a live review claim's issue lost its retired clone %s: %v", retired, err)
		}
		if err := machine.Handle(ctx, supervise.RequestStop{Claim: machine.Claim().Token, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatal(err)
		}
		if got := machine.Claim().State; got != supervise.StateRetired {
			t.Fatalf("stopped custom review claim is %s, want retired", got)
		}
	}
	if err := runner.execute(ctx, row); err != nil || removals != 1 {
		t.Fatalf("removal after retirement = %v, removals %d, want once", err, removals)
	}
	if _, err := os.Stat(retired); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("retired review clone %s remains: %v", retired, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another issue's clone was removed: %v", err)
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
