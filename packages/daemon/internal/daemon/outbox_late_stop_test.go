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
					if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
						t.Errorf("start the worker's turn in tree %s: %v", move.tree, err)
						return
					}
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
				if c := machine.Claim(); c.State != supervise.StateWorking || c.Generation != 2 || c.Tree != move.tree || ends() != before {
					t.Fatalf("the worker is %s at generation %d in tree %s after %d more stops or releases, want its turn at generation 2 in tree %s going on",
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
