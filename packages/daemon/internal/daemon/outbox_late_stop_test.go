package daemon

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type placedClaimStore struct {
	outboxClaimStore
	tree atomic.Pointer[string]
}

func (s *placedClaimStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if tree := s.tree.Load(); tree != nil {
		c.Tree = *tree
	}
	return s.outboxClaimStore.AdmitClaim(ctx, c)
}

// issueReadHook runs meanwhile once, right after the first read of issue once it is armed: after a row has read
// what it reads before its issue, and before the row acts on what it read.
type issueReadHook struct {
	record.Store
	issue     string
	armed     atomic.Bool
	meanwhile func()
}

func (s *issueReadHook) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := s.Store.Issue(ctx, tx, key)
	if key == s.issue && s.armed.CompareAndSwap(true, false) {
		s.meanwhile()
	}
	return issue, err
}

// stopElsewhereAfterRead runs the stop a start makes of its issue's claims in other trees (stopElsewhereWhile), with
// meanwhile between the start's reads and that stop.
func stopElsewhereAfterRead(ctx context.Context, runner *outbox, issue record.Issue, meanwhile func()) error {
	seen := runner.readRuns(issue.Key)
	meanwhile()
	return runner.stopElsewhereWhile(ctx, issue, seen, nil)
}

// stopElsewhereRead is a start's stop of the issue's workers in other trees (stopElsewhere) with the runs of the
// issue's claims read at the call, as a start row reads them right before it reads the issue it is handed.
func (r *outbox) stopElsewhereRead(ctx context.Context, issue record.Issue) error {
	return r.stopElsewhere(ctx, issue, r.readRuns(issue.Key))
}

func lateStopIssue(key, tree string, generation uint64) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: generation, Status: "todo", Rank: "V"}
}

// TestAStartRowBetweenAStopsChecksAndItsCutKeepsTheRunItBegan lets a start row reach the running worker after a stop
// row has made its checks and before the stop's cut (record 33f01ad1, gap 1): the start records its row, and may hand
// the worker its task, before any process starts. The stop was decided on the run before that start, so it ends
// nothing of the start's run and the row finishes at once.
func TestAStartRowBetweenAStopsChecksAndItsCutKeepsTheRunItBegan(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, op := range []record.SuperviseOp{"end_session", "step_stop"} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, lateStopIssue(key, key, 2))
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, key, claim.RoleImplementer)
			var machine *supervise.Machine
			var armed atomic.Bool
			before, came := 0, false
			sup.deps.BeforeStartCut = func(ctx context.Context, _ supervise.RequestEnd) {
				if !armed.CompareAndSwap(true, false) {
					return
				}
				if err := machine.StartedBy(ctx, 1000, nil); err != nil {
					t.Errorf("record the start row that reaches the worker: %v", err)
				}
				before, came = endsOf(rt, token), true
			}
			launchedClaim(t, sup, key, key, claim.RoleImplementer)
			machine, _ = sup.Machine(token)
			runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, key),
				project: "legion", log: quietLogger(), now: time.Now}
			row := mustOutboxRow(t, key, record.SuperviseRequest{Op: op, Tree: key, Role: claim.RoleImplementer, Generation: 2,
				Reason: "the stop was written before the start"}, time.Now())
			row.ID = 100
			armed.Store(true)
			err := runner.execute(t.Context(), row)
			if !came {
				t.Fatalf("the stop (%v) never came between its checks and its cut, so this case tests nothing", err)
			}
			if c := machine.Claim(); err != nil || c.RunsNothing() || c.LastStartRow != 1000 || endsOf(rt, token) != before {
				t.Fatalf("the stop = %v, with the worker %s at start row %d after %d more stops or releases; want the stop done and the run of the start at row 1000 going on",
					err, c.State, c.LastStartRow, endsOf(rt, token)-before)
			}
		})
	}
}

// TestATreesCloseDecidedBeforeALaterRunOfItsIssueEndsNothingOfIt runs a tree's close on its ordinary path (record
// 33f01ad1, gap 3). After the close read the issue, another stop ends the agent's run and a task launch, which writes
// no start row, starts the agent's next run in the same tree. The close was decided before that run, so it leaves it.
func TestATreesCloseDecidedBeforeALaterRunOfItsIssueEndsNothingOfIt(t *testing.T) {
	t.Parallel()
	const tree, child = "LEGION-208", "LEGION-209"
	pool := isolatedOutboxPool(t)
	records := &issueReadHook{Store: record.NewStore(), issue: child}
	ended := time.Now().Add(-time.Minute)
	putOutboxIssue(t, pool, records, record.Issue{Key: tree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: tree, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &ended})
	parent := tree
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: tree, Parent: &parent, Title: child, Phase: phase.Done, Generation: 1, Status: "done", Rank: "V"})
	closing := mustOutboxRow(t, child, record.SuperviseRequest{Op: "tree_close", Tree: tree, Role: claim.RoleImplementer,
		Generation: 1, Linger: 1}, time.Now())
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		closing.ID, err = records.EnqueueID(ctx, tx, closing)
		return err
	}); err != nil {
		t.Fatalf("queue the tree's close of the child's agent: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, tree, child, claim.RoleImplementer)
	machine, _ := sup.Machine(token)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: outboxTreeStore(t, pool), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	var started supervise.Claim
	var endsBefore int
	records.meanwhile = func() {
		ctx := t.Context()
		if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "another stop ended the run first", CutsTurn: true}); err != nil {
			t.Errorf("end the agent's run: %v", err)
			return
		}
		if err := machine.StartTaskProcess(ctx, "", supervise.EndsWithIssue, nil); err != nil {
			t.Errorf("start the agent's next run by a task launch: %v", err)
			return
		}
		readyClaimAs(t, sup, token, claim.RoleImplementer, "ses-"+string(claim.RoleImplementer))
		started, endsBefore = machine.Claim(), endsOf(rt, token)
	}
	records.armed.Store(true)
	err := runner.execute(t.Context(), closing)
	if records.armed.Load() {
		t.Fatalf("the close (%v) never read its issue, so this test shows nothing", err)
	}
	if c := machine.Claim(); err != nil || c.RunsNothing() || started.Generation == 0 || c.Generation != started.Generation || endsOf(rt, token) != endsBefore {
		t.Fatalf("the close = %v, with the agent %s at generation %d after %d more stops or releases; want the close done and the run at generation %d going on",
			err, c.State, c.Generation, endsOf(rt, token)-endsBefore, started.Generation)
	}
}

// TestAStartsStopElsewhereLeavesARunBegunAfterItsRead runs the stop a start in the issue's tree makes of the issue's
// workers in other trees (record 33f01ad1, gap 5; review 6579320973, point 19). After the start read the issue, the
// issue is back in the tree it left, and its worker there is ended and starts its next run there. The stop was
// decided before that run, so it leaves it.
func TestAStartsStopElsewhereLeavesARunBegunAfterItsRead(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := lateStopIssue(key, key, 2)
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
	machine, _ := sup.Machine(token)
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	var started supervise.Claim
	var endsBefore int
	err := stopElsewhereAfterRead(t.Context(), runner, issue, func() {
		ctx := t.Context()
		back := issue
		back.Tree = oldTree
		putOutboxIssue(t, pool, records, back)
		if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "another stop ended the run first", CutsTurn: true}); err != nil {
			t.Errorf("end the worker's run: %v", err)
			return
		}
		if err := machine.StartTaskProcess(ctx, "", supervise.EndsWithIssue, nil); err != nil {
			t.Errorf("start the worker's next run by a task launch: %v", err)
			return
		}
		readyClaimAs(t, sup, token, claim.RoleImplementer, "ses-"+string(claim.RoleImplementer))
		started, endsBefore = machine.Claim(), endsOf(rt, token)
	})
	if c := machine.Claim(); err != nil || c.RunsNothing() || c.Tree != oldTree || started.Generation == 0 || c.Generation != started.Generation ||
		endsOf(rt, token) != endsBefore {
		t.Fatalf("the start's stop = %v, with the worker %s at generation %d in tree %s after %d more stops or releases; want the stop done and the run at generation %d in tree %s going on",
			err, c.State, c.Generation, c.Tree, endsOf(rt, token)-endsBefore, started.Generation, oldTree)
	}
}

// TestAStaleMoveStopDrivesNoRecoveryOfALaterRun gives a worker a launch with no process recorded, as a crash between its
// start and its stored locator leaves it, and moves its issue. A start row reaches the worker after the move's stop
// read the issue. The stop was decided before that start's run, so it ends nothing, and it searches for no process
// and adopts none (settleBeforeMove) before it knows that (Sol's review 8265100702, finding 2).
func TestAStaleMoveStopDrivesNoRecoveryOfALaterRun(t *testing.T) {
	t.Parallel()
	const agent, moved = "same-worker", "LEGION-210"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "next", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "next", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	const boot = "stale-move-stop-boot"
	c := supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch,
		Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
		t.Fatal(err)
	}
	running, err := r.rt.Spawn(ctx, runtime.SpawnSpec{Claim: worker, Project: r.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
		Role: c.Role, Generation: c.Generation, BootToken: boot})
	if err != nil {
		t.Fatal(err)
	}
	if unfinished, err := r.sup.restore(ctx, []supervise.Claim{c}); err != nil || len(unfinished) != 1 {
		t.Fatalf("restore the launch with no recorded process: %v, %v", unfinished, err)
	}
	m, found := r.sup.Machine(worker)
	if !found || !m.View().Claim.UnfinishedLaunch() {
		t.Fatalf("the restored claim is found %t, want a launch with no recorded process", found)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved); err != nil {
		t.Fatal(err)
	}
	records := &issueReadHook{Store: record.NewStore(), issue: custodyTestIssue, meanwhile: func() {
		if err := m.StartedBy(ctx, 1000, nil); err != nil {
			t.Errorf("record the start row that reaches the worker: %v", err)
		}
	}}
	ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: records, trees: st, project: r.project, log: quietLogger(), now: time.Now}
	records.armed.Store(true)
	err = ob.execute(ctx, mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "end_session", Tree: custodyTestIssue,
		Role: claim.RoleImplementer, Claim: worker, Generation: 1, Reason: "the child moved"}, time.Now()))
	if records.armed.Load() {
		t.Fatalf("the stop (%v) never read its issue, so this test shows nothing", err)
	}
	stopped := slices.ContainsFunc(r.rt.CallsOf("Stop"), func(call fake.Call) bool { return call.Locator.Incarnation == running.Incarnation })
	if held := m.View().Claim; err != nil || stopped || !held.UnfinishedLaunch() || held.LastStartRow != 1000 {
		t.Fatalf("the stale stop = %v, stopped the process %s %t and left the worker %s with locator %v at start row %d; want the stop done, no process found, adopted or stopped, and the launch unfinished",
			err, running.Incarnation, stopped, held.State, held.Locator, held.LastStartRow)
	}
}

// TestALateStopOfTheTreeAnIssueLeftLeavesTheWorkerInItsNewTree lets another stop end the worker in the old tree, and
// the worker start again in another tree, between the first checks of a late stop and what it ends. The worker is in
// no turn there, so only its tree keeps the late stop from it.
func TestALateStopOfTheTreeAnIssueLeftLeavesTheWorkerInItsNewTree(t *testing.T) {
	t.Parallel()
	const oldTree, key, thirdTree = "LEGION-207", "LEGION-208", "LEGION-300"
	senders := []struct {
		name string
		stop func(t *testing.T, runner *outbox) error
	}{
		{"a start that stops the issue's workers elsewhere", func(t *testing.T, runner *outbox) error {
			return runner.stopElsewhereWhile(t.Context(), record.Issue{Key: key, Tree: key}, runner.readRuns(key), nil)
		}},
		{"a stop written for the old tree", func(t *testing.T, runner *outbox) error {
			return runner.execute(t.Context(), mustOutboxRow(t, key, record.SuperviseRequest{Op: "end_session", Tree: oldTree,
				Role: claim.RoleImplementer, Generation: 1, Reason: "the stop was written before the tree changed", CutsTurn: true}, time.Now()))
		}},
	}
	// No case waits: the stop was decided before the worker's run in its new tree began, and that refusal is final.
	moves := []struct {
		name, tree string
		waits      bool
	}{
		{"it is in the issue's tree", key, false},
		{"the issue moved twice, and it is in a third tree", thirdTree, false},
	}
	for _, sender := range senders {
		for _, move := range moves {
			t.Run(sender.name+"/"+move.name, func(t *testing.T) {
				t.Parallel()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
					DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
				sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
				placed := &placedClaimStore{}
				sup.deps.Store = placed
				ends := func() int { return len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release")) }
				var armed atomic.Bool
				var before int
				moved := false
				var machine *supervise.Machine
				token := mustClaimToken(t, key, claim.RoleImplementer)
				sup.deps.BeforeStartCut = func(ctx context.Context, _ supervise.RequestEnd) {
					if !armed.CompareAndSwap(true, false) {
						return
					}
					if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "another stop ended the worker first"}); err != nil {
						t.Errorf("end the worker in the old tree: %v", err)
						return
					}
					placed.tree.Store(&move.tree)
					if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
						t.Errorf("start the worker in tree %s: %v", move.tree, err)
						return
					}
					readyClaimAs(t, sup, token, claim.RoleImplementer, "ses-"+string(claim.RoleImplementer))
					before, moved = ends(), true
				}
				launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
				machine, _ = sup.Machine(token)
				runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
					project: "legion", log: quietLogger(), now: time.Now}

				armed.Store(true)
				err := sender.stop(t, runner)
				if !moved {
					t.Fatalf("the late stop (%v) never came between its first checks and its cut, so this case tests nothing", err)
				}
				if waits := errors.Is(err, wait.ErrWaiting); waits != move.waits || err != nil && !waits {
					t.Fatalf("the late stop = %v, want waiting for the worker %t", err, move.waits)
				}
				if c := machine.Claim(); c.State != supervise.StateReady || c.Generation != 2 || c.Tree != move.tree || ends() != before {
					t.Fatalf("the worker is %s at generation %d in tree %s after %d more stops or releases, want it ready at generation 2 in tree %s",
						c.State, c.Generation, c.Tree, ends()-before, move.tree)
				}
			})
		}
	}
}

// TestAStopOfTheTreeAnIssueLeftCutsNoTurn runs a stop that may cut a turn, written while its issue was in the old
// tree, once the issue is in a tree of its own and its worker is still in the turn that began before the move.
func TestAStopOfTheTreeAnIssueLeftCutsNoTurn(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
	machine, _ := sup.Machine(token)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the worker's turn in tree %s: %v", oldTree, err)
	}
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	stop := mustOutboxRow(t, key, record.SuperviseRequest{Op: "end_session", Tree: oldTree, Role: claim.RoleImplementer, Generation: 1,
		Reason: "the tree of " + oldTree + " lingers", CutsTurn: true}, time.Now())
	ends := func() int { return len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release")) }

	if err := runner.execute(ctx, stop); !errors.Is(err, wait.ErrWaiting) || machine.Claim().State != supervise.StateWorking || ends() != 0 {
		t.Fatalf("the stop during the turn = %v, with the worker %s after %d ends; want it waiting and the turn going on", err, machine.Claim().State, ends())
	}
	endTurn(ctx, t, machine, token)
	if err := runner.execute(ctx, stop); err != nil || !machine.Claim().RunsNothing() || ends() != 1 {
		t.Fatalf("the stop after the turn = %v, with the worker %s after %d ends; want the worker ended once", err, machine.Claim().State, ends())
	}
}
