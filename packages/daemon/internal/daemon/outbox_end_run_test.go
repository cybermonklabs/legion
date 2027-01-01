package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// lateEndRig is a claim of an issue that moved from oldTree to its own tree, still running in oldTree, whose
// machine lets one end that passed its first checks reach it late: another stop ends the run the end was decided
// on, the claim moves to nextTree, and its next run spawns there, all before the end goes on.
type lateEndRig struct {
	runner  *outbox
	rt      *fake.Runtime
	machine *supervise.Machine
	token   claim.Token
	armed   atomic.Bool
	moved   chan error
	// endsBefore is the count of stops and releases the runtime had when the next run spawned.
	endsBefore atomic.Int64
}

const lateEndOldTree, lateEndKey = "LEGION-207", "LEGION-208"

func newLateEndRig(t *testing.T, nextTree string) *lateEndRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: lateEndKey, Tree: lateEndKey, Project: "LEGION", Title: lateEndKey,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r := &lateEndRig{rt: rt, moved: make(chan error, 1)}
	sup.deps.BeforeStartCut = func(ctx context.Context, _ supervise.RequestEnd) {
		if !r.armed.CompareAndSwap(true, false) {
			return
		}
		r.moved <- r.runAfter(ctx, nextTree)
	}
	r.token = launchedClaim(t, sup, lateEndOldTree, lateEndKey, claim.RoleImplementer)
	r.machine, _ = sup.Machine(r.token)
	r.runner = &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, lateEndOldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	return r
}

func (r *lateEndRig) ends() int64 {
	return int64(len(r.rt.CallsOf("Stop")) + len(r.rt.CallsOf("Release")))
}

func (r *lateEndRig) runAfter(ctx context.Context, tree string) error {
	if err := r.machine.Handle(ctx, supervise.RequestEnd{Claim: r.token, Reason: "another stop ended the run first", CutsTurn: true}); err != nil {
		return err
	}
	if r.machine.Claim().Tree != tree {
		if err := r.machine.Retree(ctx, tree); err != nil {
			return err
		}
	}
	if err := r.machine.Handle(ctx, supervise.RequestSpawn{Claim: r.token}); err != nil {
		return err
	}
	r.endsBefore.Store(r.ends())
	return nil
}

// wantMovedFirst reports whether the armed move ran, and fails the test with its error.
func (r *lateEndRig) wantMovedFirst(t *testing.T) {
	t.Helper()
	select {
	case err := <-r.moved:
		if err != nil {
			t.Fatalf("end the run, move the claim and spawn its next run: %v", err)
		}
	default:
		t.Fatal("no end came between its first checks and its cut, so this case tests nothing")
	}
}

// lateEndSenders are the senders of an end decided on the claim's run in the tree its issue left. Each reads the runs
// of the issue's claims before it reads the issue and names the run it read, so the claim's machine refuses its end
// once the claim has begun a later run, and the refusal is final: the sender is done. waits marks a sender whose
// refused end would answer that the row runs again (wait.ErrWaiting); none does now.
func lateEndSenders() []struct {
	name  string
	waits bool
	stop  func(t *testing.T, r *lateEndRig) error
} {
	return []struct {
		name  string
		waits bool
		stop  func(t *testing.T, r *lateEndRig) error
	}{
		{"a start in the issue's tree that stops its claims elsewhere (stopElsewhereWhile)", false, func(t *testing.T, r *lateEndRig) error {
			return r.runner.stopElsewhereWhile(t.Context(), record.Issue{Key: lateEndKey, Tree: lateEndKey}, r.runner.readRuns(lateEndKey), nil)
		}},
		{"an end of the tree the issue left (stopInLeftTree)", false, func(t *testing.T, r *lateEndRig) error {
			return r.runner.execute(t.Context(), mustOutboxRow(t, lateEndKey, record.SuperviseRequest{Op: "end_session", Tree: lateEndOldTree,
				Role: claim.RoleImplementer, Generation: 1, Reason: "the stop queued before the tree changed", CutsTurn: true}, time.Now()))
		}},
	}
}

func TestALateEndOfAClaimsRunInTheTreeItLeftEndsNotItsRunInTheIssuesTree(t *testing.T) {
	t.Parallel()
	for _, sender := range lateEndSenders() {
		t.Run(sender.name, func(t *testing.T) {
			t.Parallel()
			r := newLateEndRig(t, lateEndKey)
			r.armed.Store(true)
			if err := sender.stop(t, r); err != nil && !(sender.waits && errors.Is(err, wait.ErrWaiting)) {
				t.Fatalf("the stop of the claim's run in tree %s = %v, want it done: the claim runs in the issue's tree now", lateEndOldTree, err)
			}
			r.wantMovedFirst(t)
			c := r.machine.Claim()
			if c.RunsNothing() || c.Tree != lateEndKey || c.Generation != 2 || r.ends() != r.endsBefore.Load() {
				t.Fatalf("the claim is %s at generation %d in tree %s after %d more stops or releases; want its run after the end's running at generation 2 in tree %s, and nothing ended",
					c.State, c.Generation, c.Tree, r.ends()-r.endsBefore.Load(), lateEndKey)
			}
		})
	}
}

// TestARefusedEndOfAClaimStillInTheTreeItLeftLeavesTheLaterRunToTheNextStop lets another stop end the claim's run in
// the tree its issue left, and the claim start its next run in that same tree, between a stop's first checks and its
// cut. The stop was decided before that run began, so the claim's machine refuses it, and the refusal is final: the
// stop is done and the later run goes on. The next stop, decided on the later run, ends it.
func TestARefusedEndOfAClaimStillInTheTreeItLeftLeavesTheLaterRunToTheNextStop(t *testing.T) {
	t.Parallel()
	for _, sender := range lateEndSenders() {
		t.Run(sender.name, func(t *testing.T) {
			t.Parallel()
			r := newLateEndRig(t, lateEndOldTree)
			r.armed.Store(true)
			err := sender.stop(t, r)
			r.wantMovedFirst(t)
			if err != nil {
				t.Fatalf("the stop decided before the claim's later run = %v, want it done without acting: its refusal is final", err)
			}
			if c := r.machine.Claim(); c.RunsNothing() || c.Tree != lateEndOldTree || c.Generation != 2 || r.ends() != r.endsBefore.Load() {
				t.Fatalf("the claim is %s at generation %d in tree %s after %d more stops or releases; want its later run at generation 2 in tree %s going on and nothing ended",
					c.State, c.Generation, c.Tree, r.ends()-r.endsBefore.Load(), lateEndOldTree)
			}
			if err := sender.stop(t, r); err != nil {
				t.Fatalf("the next stop = %v, want it done", err)
			}
			if c := r.machine.Claim(); !c.RunsNothing() || c.Tree != lateEndOldTree || r.ends() == r.endsBefore.Load() {
				t.Fatalf("after the next stop the claim is %s at generation %d in tree %s after %d more stops or releases; want its later run in tree %s, which the issue left, stopped",
					c.State, c.Generation, c.Tree, r.ends()-r.endsBefore.Load(), lateEndOldTree)
			}
		})
	}
}

// moveClaimRun moves the claim of machine as a claim whose issue moved to tree: it ends the claim's run, points the
// claim at tree, and starts and readies the claim's next run there with the claim's session.
func moveClaimRun(ctx context.Context, machine *supervise.Machine, tree string) error {
	held := machine.Claim()
	if err := machine.Handle(ctx, supervise.RequestEnd{Claim: held.Token, Reason: "the claim's issue moved to another tree", CutsTurn: true}); err != nil {
		return fmt.Errorf("end the claim's run: %w", err)
	}
	if err := machine.Retree(ctx, tree); err != nil {
		return err
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: held.Token}); err != nil {
		return fmt.Errorf("spawn the claim's next run: %w", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: held.Token, Generation: generation},
		supervise.RequestRegister{Claim: held.Token, Generation: generation, Session: held.Session,
			SessionFile: "/tmp/" + strings.TrimPrefix(held.Session, "ses-") + ".jsonl"},
		supervise.RequestReady{Claim: held.Token, Generation: generation, Session: held.Session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			return fmt.Errorf("handle %T of the claim's next run: %w", ev, err)
		}
	}
	if c := machine.Claim(); c.RunsNothing() || c.Tree != tree || c.Generation == held.Generation {
		return fmt.Errorf("the claim's next run is %s at generation %d in tree %s, want a run after generation %d running in %s",
			c.State, c.Generation, c.Tree, held.Generation, tree)
	}
	return nil
}

func TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning(t *testing.T) {
	t.Parallel()
	const newTree = "LEGION-300"
	r := newPauseRig(t, claim.RoleArchitect)
	sup, _ := r.supervisor()
	var relaunching, armed atomic.Bool
	paused := sup.deps.Paused
	// The claim's next run starts before the pause's flag reaches its gate, so the pause's end meets that run.
	sup.deps.Paused = func() (int64, bool) {
		if relaunching.Load() {
			return 0, false
		}
		return paused()
	}
	var machine *supervise.Machine
	moved := make(chan error, 1)
	sup.deps.BeforeStartCut = func(ctx context.Context, _ supervise.RequestEnd) {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		relaunching.Store(true)
		defer relaunching.Store(false)
		moved <- moveClaimRun(ctx, machine, newTree)
	}
	token := launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleArchitect)
	machine, _ = sup.Machine(token)
	held := r.pauseLegion()
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	armed.Store(true)
	if err := runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleArchitect, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())); err != nil {
		t.Fatalf("the pause's stop of the claim that moved at its moment = %v, want it done", err)
	}
	select {
	case err := <-moved:
		if err != nil {
			t.Fatalf("end the claim's run, move it and start its next run: %v", err)
		}
	default:
		t.Fatal("the claim never moved at the pause's moment, so this case tests nothing")
	}
	if c := machine.Claim(); !c.RunsNothing() || c.Locator != nil || c.Tree != newTree {
		t.Fatalf("after the pause's stop the claim is %s in tree %s with process %+v; want no agent of the project running, in the old tree or in %s",
			c.State, c.Tree, c.Locator, newTree)
	}
	if got := r.stops(held.ID, claim.RoleArchitect); len(got) != 1 || got[0].end != store.PauseStopStopped {
		t.Fatalf("the claim's stops = %+v, want one ended stopped", got)
	}
}

// endsOf counts the stops and releases of token's processes in rt.
func endsOf(rt *fake.Runtime, token claim.Token) int {
	n := 0
	for _, method := range []string{"Stop", "Release"} {
		for _, call := range rt.CallsOf(method) {
			if call.Locator.Claim == token {
				n++
			}
		}
	}
	return n
}

// A child's agent and its team's tasks go together: a tree's close that meets a child that moved out of the tree
// leaves both, and every other agent of the tree and its team's tasks go.
func TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds(t *testing.T) {
	t.Parallel()
	const tree, mover, other, newTree = "LEGION-208", "LEGION-209", "LEGION-210", "LEGION-300"
	for _, tc := range []struct {
		name     string
		reserved bool
	}{
		{name: "the close of a lingering tree"},
		{name: "the close that reserves the tree's cleanup", reserved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := &issueReadHook{Store: record.NewStore(), issue: mover}
			until := time.Now().Add(time.Hour)
			putOutboxIssue(t, pool, records, record.Issue{Key: tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: tree, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until})
			parent := tree
			for _, key := range []string{mover, other} {
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
					Tree: tree, Parent: &parent, Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"})
			}
			var admitted []string
			if tc.reserved {
				admitted = []string{tree}
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			// Each child's tester registers a session of its own: the daemon refuses a session another claim recorded.
			moving, staying := mustClaimToken(t, mover, claim.RoleTester), mustClaimToken(t, other, claim.RoleTester)
			moved := launchedClaimAs(t, sup, tree, mover, claim.RoleTester, "ses-"+mover, moving)
			stayed := launchedClaimAs(t, sup, tree, other, claim.RoleTester, "ses-"+other, staying)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
				trees: outboxTreeStore(t, pool, admitted...), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			// The child moves out of the tree after its close read the issue's tree, which still names the closed
			// tree, and before the close reaches the child's machine: the close read the child's run before its issue,
			// so the run the move begins is a later one.
			var afterMove supervise.Claim
			var endsAfterMove int
			records.meanwhile = func() {
				if err := moveClaimRun(t.Context(), moved, newTree); err != nil {
					t.Errorf("end the child's run, move it and start its next run: %v", err)
				}
				afterMove, endsAfterMove = moved.Claim(), endsOf(rt, moving)
			}
			records.armed.Store(true)
			teamTasksReleased := map[string]bool{}
			runner.releaseOutsideForTeam = func(_ context.Context, row record.OutboxRow, mayClose bool) error {
				if mayClose {
					teamTasksReleased[row.Issue] = true
				}
				return nil
			}
			for _, key := range []string{mover, other} {
				if err := runner.execute(t.Context(), mustOutboxRow(t, key, record.SuperviseRequest{Op: "tree_close", Tree: tree, Role: claim.RoleTester,
					Generation: 1, Linger: 1}, time.Now())); err != nil {
					t.Fatalf("the close of tree %s for the tester of %s = %v, want it done", tree, key, err)
				}
			}
			if records.armed.Load() {
				t.Fatal("the close of the child that moves never read its issue, so the child never moved and this case tests nothing")
			}
			if teamTasksReleased[mover] || !teamTasksReleased[other] {
				t.Fatalf("the team tasks released: of the child that moved %t, of the other child %t; want the moved child's kept with its agent and the other child's released with its agent",
					teamTasksReleased[mover], teamTasksReleased[other])
			}
			if c := moved.Claim(); c.RunsNothing() || c.Tree != newTree || c.Generation != afterMove.Generation || endsOf(rt, moving) != endsAfterMove {
				t.Fatalf("the child that moved is %s at generation %d in tree %s after %d more stops or releases; want its run at generation %d in tree %s going on, and nothing of it ended",
					c.State, c.Generation, c.Tree, endsOf(rt, moving)-endsAfterMove, afterMove.Generation, newTree)
			}
			if c := stayed.Claim(); !c.RunsNothing() || c.Tree != tree {
				t.Fatalf("the other child of the closed tree is %s in tree %s, want it stopped in %s", c.State, c.Tree, tree)
			}
		})
	}
}

// TestAnEndOfTheTreeAnIssueLeftEndsTheRunItReadAlsoOnceTheIssueIsBackInThatTree moves the issue back to the tree the
// row names after the row read it in its own tree. The claim began no run since the row's read: its run in that tree
// is the one the end was decided on, so the end ends it. The issue's next start there begins a later run, which the end
// would leave.
func TestAnEndOfTheTreeAnIssueLeftEndsTheRunItReadAlsoOnceTheIssueIsBackInThatTree(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := record.Issue{Key: lateEndKey, Tree: lateEndKey, Project: "LEGION", Title: lateEndKey, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	var armed atomic.Bool
	// The issue moves back to the tree the row names after the row read it in its own tree and before the end
	// reaches the claim's lock.
	sup.deps.BeforeStartCut = func(context.Context, supervise.RequestEnd) {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		back := issue
		back.Tree = lateEndOldTree
		putOutboxIssue(t, pool, records, back)
	}
	token := launchedClaim(t, sup, lateEndOldTree, lateEndKey, claim.RoleImplementer)
	machine, _ := sup.Machine(token)
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, lateEndOldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	ends := func() int { return len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release")) }
	before := ends()
	armed.Store(true)
	err := runner.execute(t.Context(), mustOutboxRow(t, lateEndKey, record.SuperviseRequest{Op: "end_session", Tree: lateEndOldTree,
		Role: claim.RoleImplementer, Generation: 1, Reason: "the stop queued for the tree the issue left", CutsTurn: true}, time.Now()))
	if armed.Load() {
		t.Fatalf("the end (%v) never came between its first checks and the claim's lock, so this case tests nothing", err)
	}
	if err != nil {
		t.Fatalf("the end of tree %s after the issue came back to it = %v, want it done", lateEndOldTree, err)
	}
	if c := machine.Claim(); !c.RunsNothing() || c.Tree != lateEndOldTree || ends() == before {
		t.Fatalf("the claim is %s in tree %s after %d stops or releases; want the run in tree %s that the end was decided on ended",
			c.State, c.Tree, ends()-before, lateEndOldTree)
	}
}

// A stop decided on a claim's run in the tree its issue left, which comes while the claim's next run starts in the
// issue's tree, answers without waiting for that start: the claim the machine publishes names the issue's tree from
// before the start reaches the runtime, so nothing is left for the stop to end, and it does not wait for the machine
// that the start holds until the start ends. The runtime holds the start here until the stop has answered or 5
// seconds have passed.
func TestAStaleStopDoesNotWaitForTheStartOfTheClaimsNextRunInTheIssuesTree(t *testing.T) {
	t.Parallel()
	for _, sender := range lateEndSenders()[:2] {
		t.Run(sender.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newLateEndRig(t, lateEndKey)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.rt.HoldResume(func() {
				once.Do(func() { close(entered) })
				<-release
			})
			if err := r.machine.Handle(ctx, supervise.RequestEnd{Claim: r.token, Reason: "the move ends the run", CutsTurn: true}); err != nil {
				t.Fatal(err)
			}
			if err := r.machine.Retree(ctx, lateEndKey); err != nil {
				t.Fatal(err)
			}
			ends := r.ends()
			started := make(chan error, 1)
			go func() {
				started <- r.machine.Handle(context.WithoutCancel(ctx), supervise.RequestSpawn{Claim: r.token})
			}()
			select {
			case <-entered:
			case err := <-started:
				close(release)
				t.Fatalf("premise: the next run's start returned %v before it reached the runtime", err)
			case <-time.After(10 * time.Second):
				close(release)
				t.Fatal("premise: the next run's start never reached the runtime")
			}
			answered := make(chan error, 1)
			go func() { answered <- sender.stop(t, r) }()
			var stopErr error
			waited := false
			select {
			case stopErr = <-answered:
			case <-time.After(5 * time.Second):
				waited = true
			}
			close(release)
			if err := <-started; err != nil {
				t.Fatalf("the next run's start in tree %s: %v", lateEndKey, err)
			}
			if waited {
				stopErr = <-answered
				t.Errorf("the stop of the claim's run in tree %s waited for the start of its next run in tree %s, and answered %v only once the start ended",
					lateEndOldTree, lateEndKey, stopErr)
			}
			c := r.machine.Claim()
			if stopErr != nil || c.RunsNothing() || c.Tree != lateEndKey || r.ends() != ends {
				t.Errorf("the stop answered %v; the claim is %s at generation %d in tree %s after %d more stops or releases; want the stop done and the next run running in tree %s, nothing ended",
					stopErr, c.State, c.Generation, c.Tree, r.ends()-ends, lateEndKey)
			}
		})
	}
}
