package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestADeliveryForAStoppedClaimOfARootThatWaitsInTheLineWaitsForNoBootStart(t *testing.T) {
	t.Parallel()
	working := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	queued := working
	queued.Phase, queued.Generation, queued.Status = phase.Admitted, 2, "todo"
	queued.NextChange, queued.MembersOwed = 2, true
	for _, tc := range releaseDeliveries {
		for _, root := range []struct {
			name  string
			issue record.Issue
			runs  bool
		}{
			{"a root at work in a tree that runs", working, true},
			{"a root that waits in the line", queued, false},
		} {
			t.Run(tc.name+" for a claim of "+root.name, func(t *testing.T) {
				ctx := context.Background()
				stored := stoppedByRelease(t, tc.role)
				rig := newReleaseDeliveryRig(t, stored)
				putOutboxIssue(t, rig.pool, rig.records, root.issue)
				if root.issue.MembersOwed {
					if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
						return rig.records.OweMembers(ctx, tx, root.issue.Key)
					}); err != nil {
						t.Fatalf("owe the members of %s their return: %v", root.issue.Key, err)
					}
				}
				openTree(t, rig.pool, root.issue.Project, root.issue.Tree)
				recorded := readIssue(t, rig.pool, root.issue.Key)
				if recorded == nil {
					t.Fatalf("the premise: %s is not recorded", root.issue.Key)
				}
				var open, waitsInLine bool
				if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					lifecycle, err := record.RootFacts(ctx, rig.records, tx, *recorded)
					open, waitsInLine = lifecycle.OpenUnderWorkflow(), record.QueuedRoot(*recorded, lifecycle)
					return err
				}); err != nil || !open || waitsInLine == root.runs {
					t.Fatalf("the premise: the tree of %s stands open: %t, and its root waits in the line: %t, %v; want the tree open, and the root waiting: %t",
						root.issue.Key, open, waitsInLine, err, !root.runs)
				}
				machine := rig.supervise(t, stored)
				waited := rig.runner.awaitsBootStart(ctx, machine.View(), "the delivery")
				if !root.runs && waited != nil {
					t.Errorf("awaitsBootStart = %v; want no wait for a claim left to its root's promotion", waited)
				}
				if root.runs && (waited == nil || !strings.Contains(waited.Error(), "after the start the daemon's boot gives a claim the project release stopped")) {
					t.Errorf("awaitsBootStart = %v; want the wait for the start the daemon's boot gives", waited)
				}
				rig.publisher.setAbsent(notify.RoleTopicPrefix + string(stored.Token))
				rig.enqueue(t, tc.payload(stored.Token))
				if root.runs {
					rig.waits(t, "for a claim of a root at work in a tree that runs")
					return
				}
				rig.nobodyHolds(t, tc.kept, false, "for a claim of a root that waits in the line", 0, 0)
			})
		}
	}
}
