package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// An outbox start reads its issue once, near its start, and puts the role's claim that runs nothing in another
// tree into the issue's tree before it starts it. A person can move the issue in between. The start then moves the
// claim only while the issue is still placed in the tree the start read: otherwise it waits, and its next try
// reads the issue again, so no claim is put back into a tree the issue left. With the issue still there, the
// start moves the claim into it and starts the role.
func TestAnOutboxStartPutsTheClaimInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere(t *testing.T) {
	t.Parallel()
	const rootKey, childKey = "LEGION-207", "LEGION-208"
	for _, row := range []struct {
		name     string
		moveBack bool
		claimIn  string
	}{
		{name: "the issue stays in the tree the start read", claimIn: childKey},
		{name: "the issue moves back into its old root's tree after the start read it", moveBack: true, claimIn: rootKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC().Truncate(time.Microsecond)
			until := now.Add(-time.Minute)
			root := record.Issue{Key: rootKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: rootKey, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LingerUntil: &until}
			child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: childKey, Title: "child", Phase: phase.Planning, Generation: 2, Status: "in_progress", Rank: "B", HandedOver: true}
			fixture := newCarryFixture(t, now, root, child, rootKey, childKey)
			planner := launchedClaim(t, fixture.sup, rootKey, childKey, claim.RolePlanner)
			machine, _ := fixture.sup.Machine(planner)
			if err := machine.Handle(fixture.ctx, supervise.RequestEnd{Claim: planner}); err != nil {
				t.Fatalf("end the planner in the old tree: %v", err)
			}
			if machine.Claim().Tree != rootKey || !machine.Claim().RunsNothing() {
				t.Fatalf("the planner before the start is %s in tree %s, want it running nothing in tree %s", machine.Claim().State, machine.Claim().Tree, rootKey)
			}
			if row.moveBack {
				fixture.runner.passedStartStop = func(ctx context.Context, _ record.OutboxRow) {
					if _, err := fixture.pool.Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, childKey, rootKey); err != nil {
						t.Errorf("move %s back into tree %s: %v", childKey, rootKey, err)
					}
				}
			}
			starts := len(fixture.rt.CallsOf("Spawn")) + len(fixture.rt.CallsOf("Resume"))
			start := mustOutboxRow(t, childKey, record.SuperviseRequest{Op: "start", Tree: childKey, Role: claim.RolePlanner,
				Generation: 2, Phase: phase.Planning, Task: "Plan it."}, now)

			err := fixture.runner.execute(fixture.ctx, start)
			var stored string
			if err := fixture.pool.QueryRow(fixture.ctx, `select tree from claims where token = $1`, planner).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			started := slices.Concat(fixture.rt.CallsOf("Spawn"), fixture.rt.CallsOf("Resume"))[starts:]
			t.Logf("the start answered %v; the planner is %s in tree %s, stored in tree %s; started %d processes",
				err, machine.Claim().State, machine.Claim().Tree, stored, len(started))
			if machine.Claim().Tree != row.claimIn || stored != row.claimIn {
				t.Fatalf("the planner after the start is in tree %s, stored in tree %s; want tree %s", machine.Claim().Tree, stored, row.claimIn)
			}
			switch {
			case !row.moveBack && err != nil:
				t.Fatalf("the start of the issue in the tree it stays in = %v, want it started", err)
			case row.moveBack && (!errors.Is(err, wait.ErrWaiting) || !errors.Is(err, supervise.ErrStepLeft) || len(started) != 0):
				t.Fatalf("the start whose issue moved after it read it = %v and started %d processes, want a wait for the issue's move (%v) and no start",
					err, len(started), supervise.ErrStepLeft)
			}
		})
	}
}
