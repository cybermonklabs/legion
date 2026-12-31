package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

type lateStopRig struct {
	pool    *store.Pool
	records record.Store
	placed  *placedClaimStore
	sup     *supervisor
	rt      *fake.Runtime
	token   claim.Token
	machine *supervise.Machine
	runner  *outbox
	armed   atomic.Bool
	before  int
	came    bool
}

func newLateStopRig(t *testing.T, issue record.Issue, tree string, meanwhile func(context.Context, *lateStopRig)) *lateStopRig {
	t.Helper()
	r := &lateStopRig{pool: isolatedOutboxPool(t), records: record.NewStore(), placed: &placedClaimStore{},
		token: mustClaimToken(t, issue.Key, claim.RoleImplementer)}
	putOutboxIssue(t, r.pool, r.records, issue)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	r.sup.deps.Store = r.placed
	r.sup.deps.BeforeStartCut = func(ctx context.Context, _ supervise.RequestEnd) {
		if r.armed.CompareAndSwap(true, false) {
			meanwhile(ctx, r)
			r.before, r.came = r.ends(), true
		}
	}
	launchedClaim(t, r.sup, tree, issue.Key, claim.RoleImplementer)
	r.machine, _ = r.sup.Machine(r.token)
	r.runner = &outbox{pool: r.pool, records: r.records, supervisor: r.sup, trees: outboxTreeStore(t, r.pool, tree),
		project: "legion", log: quietLogger(), now: time.Now}
	r.armed.Store(true)
	return r
}

func (r *lateStopRig) ends() int { return len(r.rt.CallsOf("Stop")) + len(r.rt.CallsOf("Release")) }

func (r *lateStopRig) moveTo(t *testing.T, ctx context.Context, issue, tree string) {
	t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		member, err := r.records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		root, err := r.records.Issue(ctx, tx, tree)
		if err != nil {
			return err
		}
		return engine.AdoptMember(ctx, tx, *member, *root, intake.AdoptedChild{Issue: issue, Parent: tree, Status: member.Status})
	}); err != nil {
		t.Fatalf("move %s into tree %s: %v", issue, tree, err)
	}
	r.placed.tree.Store(&tree)
}

func (r *lateStopRig) spawn(ctx context.Context, _ string) error {
	if err := r.machine.StartedBy(ctx, 1000, nil); err != nil {
		return err
	}
	return r.machine.Handle(ctx, supervise.RequestSpawn{Claim: r.token})
}

func (r *lateStopRig) launchTask(ctx context.Context, tree string) error {
	if err := r.machine.Retree(ctx, tree); err != nil {
		return err
	}
	return r.machine.StartTaskProcess(ctx, "", supervise.EndsWithIssue, nil)
}

func (r *lateStopRig) startAgain(t *testing.T, ctx context.Context, tree string, start func(*lateStopRig, context.Context, string) error, turn bool) {
	t.Helper()
	if err := r.machine.Handle(ctx, supervise.RequestEnd{Claim: r.token, Reason: "another stop ended the worker first"}); err != nil {
		t.Fatalf("end the worker in the old tree: %v", err)
	}
	r.placed.tree.Store(&tree)
	if err := start(r, ctx, tree); err != nil {
		t.Fatalf("start the worker in tree %s: %v", tree, err)
	}
	readyClaimAs(t, r.sup, r.token, claim.RoleImplementer, "ses-"+string(claim.RoleImplementer))
	if turn {
		if err := r.machine.Handle(ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
			t.Fatalf("start the worker's turn in tree %s: %v", tree, err)
		}
	}
}

func (r *lateStopRig) wantRun(t *testing.T, state supervise.ClaimState, generation uint64, tree string) {
	t.Helper()
	if c := r.machine.Claim(); c.State != state || c.Generation != generation || c.Tree != tree || r.ends() != r.before {
		t.Fatalf("the worker is %s at generation %d in tree %s after %d more stops or releases, want it %s at generation %d in tree %s going on",
			c.State, c.Generation, c.Tree, r.ends()-r.before, state, generation, tree)
	}
}

func (r *lateStopRig) wantEnded(t *testing.T) {
	t.Helper()
	if c := r.machine.Claim(); c.State != supervise.StateQueued || r.ends() == r.before {
		t.Fatalf("the worker is %s in tree %s after %d more stops or releases, want its run ended", c.State, c.Tree, r.ends()-r.before)
	}
}

func lateStopIssue(key, tree string, generation uint64) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Phase: phase.Done, Generation: generation, Status: "done", Rank: "V"}
}

// TestALateStopOfTheTreeAnIssueLeftLeavesTheTurnInItsNewTree lets another stop end the worker in the old tree, and
// the worker start its next turn in another tree, between the first checks of a late stop and what it ends.
func TestALateStopOfTheTreeAnIssueLeftLeavesTheTurnInItsNewTree(t *testing.T) {
	t.Parallel()
	const oldTree, key, thirdTree = "LEGION-207", "LEGION-208", "LEGION-300"
	senders := []struct {
		name string
		stop func(t *testing.T, runner *outbox) error
	}{
		{"a start that stops the issue's workers elsewhere", func(t *testing.T, runner *outbox) error {
			return runner.stopElsewhereWhile(t.Context(), record.Issue{Key: key, Tree: key}, nil)
		}},
		{"a stop written for the old tree", func(t *testing.T, runner *outbox) error {
			return runner.execute(t.Context(), mustOutboxRow(t, key, record.SuperviseRequest{Op: "end_session", Tree: oldTree,
				Role: claim.RoleImplementer, Generation: 1, Reason: "the stop was written before the tree changed", CutsTurn: true}, time.Now()))
		}},
	}
	moves := []struct {
		name, tree string
		waits      bool
	}{
		{"it works in the issue's tree", key, false},
		{"the issue moved twice, and it works in a third tree", thirdTree, true},
	}
	for _, sender := range senders {
		for _, move := range moves {
			t.Run(sender.name+"/"+move.name, func(t *testing.T) {
				t.Parallel()
				r := newLateStopRig(t, lateStopIssue(key, key, 2), oldTree, func(ctx context.Context, r *lateStopRig) {
					r.startAgain(t, ctx, move.tree, (*lateStopRig).spawn, true)
				})
				err := sender.stop(t, r.runner)
				if !r.came {
					t.Fatalf("the late stop (%v) never came between its first checks and its cut, so this case tests nothing", err)
				}
				if waits := errors.Is(err, wait.ErrWaiting); waits != move.waits || err != nil && !waits {
					t.Fatalf("the late stop = %v, want waiting for the worker %t", err, move.waits)
				}
				r.wantRun(t, supervise.StateWorking, 2, move.tree)
			})
		}
	}
}

// TestAStopWhoseIssueMovesUnderItEndsNoLaterStart moves the issue between a stop's read of it and the stop's end.
// The stop ends the run it was written for, and a start that the worker began since then keeps the row waiting.
func TestAStopWhoseIssueMovesUnderItEndsNoLaterStart(t *testing.T) {
	t.Parallel()
	const oldTree, key, newTree = "LEGION-207", "LEGION-208", "LEGION-300"
	for _, tc := range []struct {
		name      string
		op        record.SuperviseOp
		read, now string
		state     supervise.ClaimState
	}{
		{"an end of the session, the issue in the new tree", "end_session", oldTree, newTree, supervise.StateWorking},
		{"an end of the session, the issue back in the old tree", "end_session", newTree, oldTree, supervise.StateWorking},
		{"a step's stop, the issue in the new tree", "step_stop", oldTree, newTree, supervise.StateReady},
	} {
		for _, again := range []struct {
			name  string
			start func(*lateStopRig, context.Context, string) error
		}{
			{"a task launch", (*lateStopRig).launchTask},
			{"a start row", (*lateStopRig).spawn},
			{"no start", nil},
		} {
			t.Run(tc.name+", and "+again.name, func(t *testing.T) {
				t.Parallel()
				r := newLateStopRig(t, lateStopIssue(key, oldTree, 1), oldTree, func(ctx context.Context, r *lateStopRig) {
					r.moveTo(t, ctx, key, tc.now)
					if again.start != nil {
						r.startAgain(t, ctx, tc.now, again.start, tc.state == supervise.StateWorking)
					}
				})
				for _, root := range []string{oldTree, newTree} {
					putOutboxIssue(t, r.pool, r.records, lateStopIssue(root, root, 1))
				}
				if tc.read != oldTree {
					r.moveTo(t, t.Context(), key, tc.read)
				}
				row := mustOutboxRow(t, key, record.SuperviseRequest{Op: tc.op, Tree: oldTree, Role: claim.RoleImplementer, Generation: 1,
					Reason: "the stop was written before the issue moved", CutsTurn: tc.op == "end_session"}, time.Now())
				row.ID = 100
				err := r.runner.execute(t.Context(), row)
				if !r.came {
					t.Fatalf("the stop (%v) read the issue only after it had moved, so this case tests nothing", err)
				}
				if again.start == nil {
					if err != nil {
						t.Fatalf("the stop of a worker that did not start again = %v, want it done", err)
					}
					r.wantEnded(t)
					return
				}
				if !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the stop of a worker that has started again = %v, want waiting for the row's next run", err)
				}
				r.wantRun(t, tc.state, 2, tc.now)
				if err := r.runner.execute(t.Context(), row); err != nil {
					t.Fatalf("the row's next run = %v, want the row done", err)
				}
				r.wantRun(t, tc.state, 2, tc.now)
			})
		}
	}
}

func TestAStopDecidedInTheIssuesTreeEndsAWorkerThatStillRunsInTheTreeItLeft(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	for _, op := range []record.SuperviseOp{"end_session", "step_stop"} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			r := newLateStopRig(t, lateStopIssue(key, key, 2), oldTree, func(context.Context, *lateStopRig) {})
			if err := r.runner.execute(t.Context(), mustOutboxRow(t, key, record.SuperviseRequest{Op: op, Tree: key,
				Role: claim.RoleImplementer, Generation: 2, Reason: "the stop was written after the issue moved"}, time.Now())); err != nil {
				t.Fatalf("the stop = %v, want it done", err)
			}
			r.wantEnded(t)
		})
	}
}
