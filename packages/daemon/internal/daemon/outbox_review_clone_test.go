package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A reviewer's own clone (workspace/reviewgit.go) is made from its issue's shared clone at the
// deterministic place workspace.ReviewLocation names, at the head of the issue's pull request the
// daemon records, under the issue's turn, which every provision and removal of the issue's
// workspace takes, and handed the repository's store lock free, for the clone to take around its
// steps on the shared clone, the checkout places, and a way to GitHub at the issue's recorded
// repository with the repository owner's read lease, for a head the shared clone lacks
// (workspace.OriginWithToken). A clone that cannot be made fails the call, naming the issue; under
// a runtime that provisions its own (a Sandbox pod), the host makes none.
func TestAReviewCloneIsMadeUnderItsIssuesTurnWithTheStoreLockFree(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	stateDir := t.TempDir()
	located, err := workspace.Location(stateDir, repo, "S1-2")
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	var made []workspace.ReviewRequest
	var refuse error
	var turnTaken <-chan struct{}
	var r *outbox
	r = &outbox{
		stateDir: stateDir, tokens: outboxTokens{}, log: quietLogger(),
		supervisor: &supervisor{deps: supervise.Deps{Runtime: rt, RefreshGate: supervise.NewRefreshGate(0)}},
		provisionReview: func(_ context.Context, request workspace.ReviewRequest) error {
			made = append(made, request)
			turn, release := r.provisions.issues.take(located.Dir)
			turnTaken = lockBeside(turn, release)
			if !stillHeld(turnTaken) {
				t.Error("the review clone was made outside its issue's turn")
			}
			shared, releaseStore := r.provisions.stores.take(located.Clone)
			if request.StoreLock != sync.Locker(shared) {
				releaseStore()
				t.Errorf("the review clone was handed store lock %p, want its repository's %p", request.StoreLock, shared)
			} else if !takenFree(lockBeside(shared, releaseStore)) {
				t.Error("the review clone was handed its repository's store lock held, want it free for the clone to take")
			}
			if request.CheckoutSlot == nil {
				t.Error("the review clone was handed no checkout places")
			}
			return refuse
		},
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	if err := r.ensureReviewClone(context.Background(), "S1-2", repo, claim.RoleReviewer, "release/v7.1", head); err != nil {
		t.Fatalf("ensureReviewClone: %v", err)
	}
	testwait.Receive(t, "the issue's turn after ensureReviewClone returned", turnTaken)
	review, err := workspace.ReviewLocation(stateDir, repo, "S1-2", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if len(made) != 1 {
		t.Fatalf("made %d review clones, want one", len(made))
	}
	if got := made[0]; got.Clone != located.Clone || got.Dir != review || got.Repo != repo || got.Issue != "S1-2" || got.DefaultBranch != "release/v7.1" || got.Head != head {
		t.Errorf("the review clone was asked of %+v, want the shared clone %s into %s for S1-2 of %s at %s, release/v7.1 its default", got, located.Clone, review, repo, head)
	}
	if made[0].Origin.IsZero() || made[0].Origin.URL != workspace.GitHubURL(repo) {
		t.Errorf("the review clone was handed the way to origin %q (zero: %v), want %s, the issue's recorded repository", made[0].Origin.URL, made[0].Origin.IsZero(), workspace.GitHubURL(repo))
	}

	refuse = errors.New("the shared clone records no branch")
	if err := r.ensureReviewClone(context.Background(), "S1-2", repo, claim.RoleReviewer, "main", head); err == nil || !strings.Contains(err.Error(), "the review clone of S1-2") || !strings.Contains(err.Error(), "records no branch") {
		t.Errorf("ensureReviewClone with a clone that failed = %v, want the failure naming the issue", err)
	}
	testwait.Receive(t, "the issue's turn after a failing ensureReviewClone returned", turnTaken)
	made, refuse = nil, nil
	rt.InPod = true
	if err := r.ensureReviewClone(context.Background(), "S1-2", repo, claim.RoleReviewer, "main", head); err != nil {
		t.Fatalf("ensureReviewClone under a runtime that provisions its own: %v", err)
	}
	if len(made) != 0 {
		t.Errorf("a pod's review clone was made on the host %d times, want none", len(made))
	}
}

// The removal of an issue's workspace at its linger's expiry removes the reviewer's own clone of
// the issue with it, so no reviewed issue leaves a whole checkout on the daemon's host; and a
// removal whose issue has no review clone removes nothing else.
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
	review, err := workspace.ReviewLocation(runner.stateDir, ghrepo.MustParse(issue.Repo), issue.Key, claim.RoleReviewer)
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

func TestCustomReviewWorkKeepsEveryCloneUntilItsClaimRetires(t *testing.T) {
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
	var machines []*supervise.Machine
	var paths []string
	repo := ghrepo.MustParse(issue.Repo)
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		path, err := workspace.ReviewLocation(runner.stateDir, repo, issue.Key, role)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if role == claim.RoleReviewer {
			continue
		}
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
	other, err := workspace.ReviewLocation(runner.stateDir, repo, "LEGION-2080", "critic")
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
		for _, path := range paths {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("a live review claim lost clone %s: %v", path, err)
			}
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
	for _, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("retired review clone %s remains: %v", path, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another issue's clone was removed: %v", err)
	}
}
