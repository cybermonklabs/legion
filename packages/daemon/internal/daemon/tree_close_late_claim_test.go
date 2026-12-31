package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// TestATreeCloseStopsAWorkerStoredAfterItsCloseRowsWereQueued drives the order that INFRA-10020's architect
// suspected can hold a tree's cleanup for ever. The root's architect runs, and in some rows the child's
// implementer runs too. The root closes as done and its linger expires, so the linger queues one tree_close row
// for each claim it reads at that moment (workflow's closeTreeRows over claimTargets). Only then is a late
// worker of the child stored, and its launch check passes, because nothing has reserved the tree's cleanup yet;
// in one row the late worker then starts a turn. Then the close rows run in the order the linger queued them.
// No close row names the late worker, and the cleanup counts every running claim of the tree (store's
// pendingTreeClaims). So the last close must stop the late worker, keep its claim queued with its session, and
// confirm the cleanup once.
func TestATreeCloseStopsAWorkerStoredAfterItsCloseRowsWereQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// named is true when the child's implementer ran at the linger's expiry, so that a close row names it.
		named  bool
		late   claim.Agent
		inTurn bool
	}{
		{name: "a worker of a child that held no claim at the linger's expiry", late: "implementer"},
		{name: "a second agent of a child whose first agent a close row names", named: true, late: "implementer-2"},
		{name: "a second agent in a turn", named: true, late: "implementer-2", inTurn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, root)
			parent := root.Key
			child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}
			putOutboxIssue(t, pool, records, child)
			trees := outboxTreeStore(t, pool, root.Key)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Store = trees
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION",
				pool: pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			closeOf := func(issue string, role claim.Role) record.OutboxRow {
				return mustOutboxRow(t, issue, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: role, Generation: 1, Linger: 1}, time.Now())
			}

			launchedClaim(t, sup, root.Key, root.Key, claim.RoleArchitect)
			closes := []record.OutboxRow{closeOf(root.Key, claim.RoleArchitect)}
			if tc.named {
				launchedClaim(t, sup, root.Key, child.Key, claim.RoleImplementer)
				closes = append(closes, closeOf(child.Key, claim.RoleImplementer))
			}
			until := time.Now().Add(-time.Minute)
			root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
			putOutboxIssue(t, pool, records, root)
			for _, row := range closes {
				enqueueOutbox(t, pool, records, row)
			}

			late, err := claim.AgentToken("legion", child.Key, tc.late)
			if err != nil {
				t.Fatal(err)
			}
			session := "ses-" + string(tc.late)
			machine := launchedClaimAs(t, sup, root.Key, child.Key, claim.RoleImplementer, session, late)
			if tc.inTurn {
				if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: late}); err != nil {
					t.Fatalf("the late worker's turn: %v", err)
				}
			}
			want := supervise.StateReady
			if tc.inTurn {
				want = supervise.StateWorking
			}
			if got := machine.Claim(); got.State != want || got.Tree != root.Key {
				t.Fatalf("the late worker before the closes = %s in %s; want %s in %s: its launch passed its check", got.State, got.Tree, want, root.Key)
			}

			for i, row := range closes {
				err := runner.execute(ctx, row)
				if i == len(closes)-1 {
					if err != nil {
						t.Fatalf("the last close of the tree = %v; want it to stop the late worker %s and confirm the cleanup", err, late)
					}
				} else if err != nil && !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("close %d of the tree = %v; want it to finish or wait for the claims a later close names", i, err)
				}
			}

			got := machine.Claim()
			if got.State != supervise.StateQueued || got.Tree != root.Key || got.Session != session {
				t.Fatalf("the late worker after the closes = %s in %s, session %q; want it queued in %s with its session %q kept",
					got.State, got.Tree, got.Session, root.Key, session)
			}
			released := 0
			for _, call := range rt.CallsOf("Release") {
				if call.Released.Claim == late {
					released++
				}
			}
			if released != 1 {
				t.Errorf("the runtime released the late worker %d times; want once", released)
			}
			stored, err := snapshotClaims(ctx, trees, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			found := false
			for _, c := range stored {
				if c.Tree == root.Key && !c.RunsNothing() {
					t.Errorf("the stored claim %s of the closed tree is %s; want every claim of the tree queued", c.Token, c.State)
				}
				if c.Token == late {
					found = true
					if c.State != supervise.StateQueued || c.Session != session {
						t.Errorf("the stored late worker = %s, session %q; want it queued with its session %q kept", c.State, c.Session, session)
					}
				}
			}
			if !found {
				t.Errorf("the claim of the late worker %s is not stored; want it kept, queued", late)
			}
			if live, err := trees.TreeLive(ctx, "legion", root.Key); err != nil || live {
				t.Errorf("the tree's lifecycle after the closes: live %t, %v; want its cleanup confirmed", live, err)
			}
			if releases := len(rt.CallsOf("CleanupTree")); releases != 1 {
				t.Errorf("the tree's resources were released %d times; want once", releases)
			}
		})
	}
}
