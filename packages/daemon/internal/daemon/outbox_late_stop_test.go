package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
			return runner.stopElsewhereWhile(t.Context(), record.Issue{Key: key, Tree: key}, 0, nil)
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
		{"it is in the issue's tree", key, false},
		{"the issue moved twice, and it is in a third tree", thirdTree, true},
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

// TestAStopOfTheIssuesTreeEndsAWorkerStillInTheTreeItLeft runs a stop that was written after its issue moved, for a
// worker that still runs in the old tree. Only the tree that a stop names can be left, so this stop ends the worker.
func TestAStopOfTheIssuesTreeEndsAWorkerStillInTheTreeItLeft(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	for _, op := range []record.SuperviseOp{"end_session", "step_stop"} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
				DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
			machine, _ := sup.Machine(token)
			runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
				project: "legion", log: quietLogger(), now: time.Now}
			stop := mustOutboxRow(t, key, record.SuperviseRequest{Op: op, Tree: key, Role: claim.RoleImplementer, Generation: 2,
				Reason: "the step stopped after the move"}, time.Now())

			err := runner.execute(t.Context(), stop)

			if ends := len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release")); err != nil || !machine.Claim().RunsNothing() || ends != 1 {
				t.Fatalf("the stop = %v, with the worker %s in tree %s after %d ends; want the worker ended once", err, machine.Claim().State, machine.Claim().Tree, ends)
			}
		})
	}
}

// TestAnEndLeavesAWorkerThatStartedAfterIt runs an end whose worker a later start has reached in the same tree: a start
// for a task, which takes a number of its own, or a start row, whose own number it is. The number of
// the end and the number of that start tell which came first. A worker that started later stays; each other one ends.
func TestAnEndLeavesAWorkerThatStartedAfterIt(t *testing.T) {
	t.Parallel()
	const key, start = "LEGION-207", 20
	startedBy := map[string]func(context.Context, *supervise.Machine) error{
		"a start for a task": func(ctx context.Context, machine *supervise.Machine) error {
			machine.OrderTaskStart(start)
			return machine.KeepTaskStart(ctx)
		},
		"a start row": func(ctx context.Context, machine *supervise.Machine) error { return machine.StartedBy(ctx, start, nil) },
	}
	for _, row := range []struct {
		op   record.SuperviseOp
		kind string
	}{
		{"end_session", "a start for a task"}, {"step_stop", "a start for a task"}, {"issue_close", "a start for a task"},
		{"end_session", "a start row"}, {"step_stop", "a start row"}, {"issue_close", "a start row"},
	} {
		for _, order := range []struct {
			name      string
			row       int64
			unordered bool
			stays     bool
		}{
			{"the end was decided before the start", start - 1, false, true},
			{"the end was decided after the start", start + 1, false, false},
			{"the number of the end says nothing", start - 1, true, false},
		} {
			t.Run(string(row.op)+"/"+row.kind+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
					DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 1, Status: "todo", Rank: "V"})
				sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
				token := launchedClaim(t, sup, key, key, claim.RoleImplementer)
				machine, _ := sup.Machine(token)
				if err := startedBy[row.kind](t.Context(), machine); err != nil {
					t.Fatalf("store the number of the start: %v", err)
				}
				runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, key),
					project: "legion", log: quietLogger(), now: time.Now}
				end := mustOutboxRow(t, key, record.SuperviseRequest{Op: row.op, Tree: key, Role: claim.RoleImplementer, Generation: 1,
					Reason: "the end of the test", Unordered: order.unordered}, time.Now())
				end.ID = order.row
				if err := runner.execute(t.Context(), end); err != nil {
					t.Fatalf("run the end: %v", err)
				}
				ends := len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release"))
				if c := machine.Claim(); order.stays != (c.State == supervise.StateReady && ends == 0) || order.stays == c.RunsNothing() {
					t.Fatalf("the worker is %s after %d stops or releases, want it left alone: %t", c.State, ends, order.stays)
				}
			})
		}
	}
}

// TestAnEndOfAnEarlierRunEndsTheWorkerItWasWrittenFor runs an end that waited until its issue came back to its tree in
// a later generation. The worker that the end was written for still runs there, unless a later start made it.
func TestAnEndOfAnEarlierRunEndsTheWorkerItWasWrittenFor(t *testing.T) {
	t.Parallel()
	const key, start = "LEGION-207", 20
	for _, op := range []record.SuperviseOp{"end_session", "step_stop"} {
		for _, tc := range []struct {
			name    string
			started int64
			row     int64
			stays   bool
		}{
			{"the worker started before the end", start, start + 1, false},
			{"the worker started after the end", start, start - 1, true},
			{"the worker's start has no number", 0, start, true},
		} {
			t.Run(string(op)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
					DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 3, Status: "todo", Rank: "V"})
				sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
				token := launchedClaim(t, sup, key, key, claim.RoleImplementer)
				machine, _ := sup.Machine(token)
				if tc.started > 0 {
					machine.OrderTaskStart(tc.started)
					if err := machine.KeepTaskStart(t.Context()); err != nil {
						t.Fatalf("store the number of the start: %v", err)
					}
				}
				runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, key),
					project: "legion", log: quietLogger(), now: time.Now}
				end := mustOutboxRow(t, key, record.SuperviseRequest{Op: op, Tree: key, Role: claim.RoleImplementer, Generation: 1,
					Reason: "the issue moved to another tree"}, time.Now())
				end.ID = tc.row
				if err := runner.execute(t.Context(), end); err != nil {
					t.Fatalf("run the end: %v", err)
				}
				ends := len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release"))
				if c := machine.Claim(); tc.stays != (c.State == supervise.StateReady && ends == 0) || tc.stays == c.RunsNothing() {
					t.Fatalf("the worker is %s after %d stops or releases, want it left alone: %t", c.State, ends, tc.stays)
				}
			})
		}
	}
}

// TestAStartEndsNoWorkerElsewhereThatStartedAfterIt lets a start that waited find a worker of its issue in another
// tree. A worker that started there after that start belongs to a later decision, which ends it itself.
func TestAStartEndsNoWorkerElsewhereThatStartedAfterIt(t *testing.T) {
	t.Parallel()
	const otherTree, key, started = "LEGION-207", "LEGION-208", 20
	for _, tc := range []struct {
		name  string
		row   int64
		stays bool
	}{
		{"the worker started before it", started + 1, false},
		{"the worker started after it", started - 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
				DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := launchedClaim(t, sup, otherTree, key, claim.RoleImplementer)
			machine, _ := sup.Machine(token)
			machine.OrderTaskStart(started)
			if err := machine.KeepTaskStart(t.Context()); err != nil {
				t.Fatalf("store the number of the start: %v", err)
			}
			runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, otherTree),
				project: "legion", log: quietLogger(), now: time.Now}

			err := runner.stopElsewhere(t.Context(), issue, tc.row)

			if waits := errors.Is(err, wait.ErrWaiting); waits != tc.stays || err != nil && !waits {
				t.Fatalf("the start = %v, want it waiting for the worker: %t", err, tc.stays)
			}
			ends := len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release"))
			if c := machine.Claim(); tc.stays != (c.State == supervise.StateReady && ends == 0) || tc.stays == c.RunsNothing() {
				t.Fatalf("the worker is %s after %d stops or releases, want it left alone: %t", c.State, ends, tc.stays)
			}
		})
	}
}
