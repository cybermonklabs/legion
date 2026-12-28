package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// TestAMissedCloseIsClearedByTheLinkReadAndTheNextReadNamesTheHead is the supported refresh for a
// pull request whose close event never arrived. Its row still says open, so a counted read keeps
// its head in flight. The link read (record.OutboxKindPullRequestLinkRead) asks GitHub, applies the
// closed state it reads, and the next counted read names the head as work no merge holds.
func TestAMissedCloseIsClearedByTheLinkReadAndTheNextReadNamesTheHead(t *testing.T) {
	t.Parallel()
	const head = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
	for _, tc := range []struct {
		name     string
		linkRead bool
		pending  bool
	}{
		{name: "without the link read the head stays in flight", pending: true},
		{name: "after the link read the head is named unmerged", linkRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Verifying, "testing")
			// The row says open; GitHub says the pull request closed without a merge.
			seedLinks(t, pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86}},
				linkedPullRow("CAPTURE-1", "acme/widgets", 86, "legion/CAPTURE-1", head))
			github := newLinkedGitHub(t, linkedPull{repo: "acme/widgets", number: 86, branch: "legion/CAPTURE-1", base: "main",
				head: head, state: "closed"})
			rig := newLinkedRig(t, pool, github)
			records := record.NewStore()
			issue := linkedIssue(t, pool, "CAPTURE-1")
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenAt: time.Now().UTC()}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation,
					Task: "t", PlanVersion: 1, BlockText: "Task t.", State: record.TaskWaiting}}, nil); err != nil {
					return err
				}
				return records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "t", head)
			}); err != nil {
				t.Fatalf("store the plan of %s: %v", issue.Key, err)
			}
			if tc.linkRead {
				runner := rig.outbox()
				row := mustOutboxRow(t, issue.Key, record.PullRequestLinkRead{Repo: "acme/widgets", Number: 86}, rig.clock.Now())
				if err := runner.execute(ctx, row); err != nil {
					t.Fatalf("the link read of acme/widgets#86: %v", err)
				}
				if got := linkedRow(t, pool, "acme/widgets", 86); got.State != record.PullRequestClosed {
					t.Fatalf("after the link read acme/widgets#86 is %s, want closed: the read applied nothing", got.State)
				}
			}
			handler := &outboxFactHandler{}
			reader := rig.outbox()
			reader.handlers = []intake.Handler{handler}
			reader.dispatch = &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, rig.clock.Now())
			if err := reader.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			pending := slices.ContainsFunc(capturedInFlightHeads(t, handler), func(held unmergedHeadEvidence) bool {
				return held.Head == head
			})
			if pending != tc.pending {
				t.Fatalf("the counted read holds %s in flight = %t, want %t", head, pending, tc.pending)
			}
			if !slices.ContainsFunc(capturedUnmergedHeads(t, handler), func(held unmergedHeadEvidence) bool { return held.Head == head }) {
				t.Fatalf("the counted read left %s out of the unmerged heads", head)
			}
		})
	}
}
