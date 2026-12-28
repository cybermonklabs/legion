package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestANativeStopNoticeOfAHeldIssueDispatchShowsDoneTakesNoReceipt delivers another project's
// issue.stopped notice through the native issue worker to an issue an earlier stop holds. R36's
// receipt rule excludes an issue Dispatch shows done: such a recipient keeps the stop that holds it
// and takes no receipt of the later stop, so nothing records that stop against a closed issue. The
// control: the same held recipient while Dispatch shows it in backlog takes the receipt of the later
// stop and keeps the earlier stop.
func TestANativeStopNoticeOfAHeldIssueDispatchShowsDoneTakesNoReceipt(t *testing.T) {
	t.Parallel()
	const held, first, second = "LEGION-360", "OTHER-1", "OTHER-2"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	for _, tc := range []struct {
		name    string
		shown   string
		receipt int64
	}{
		{name: "a held issue Dispatch shows done", shown: record.DoneStatus},
		{name: "control: a held issue Dispatch shows in backlog", shown: "backlog", receipt: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: held, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: held, Title: held, Phase: phase.Done, Generation: 1, Status: "backlog",
				DispatchStatus: tc.shown, Rank: "U", LastDispatchSeq: 3, HandedOver: true})
			if _, err := pool.Exec(ctx, `update issues set stopped_by = $2 where key = $1`, held, first); err != nil {
				t.Fatalf("seed the stop of %s that holds %s: %v", first, held, err)
			}
			receipts := func() map[string]record.StopSeen {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+held, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, held)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen
			}
			notice := issueEvent(held, 4, intake.StopReachedEventType, person, map[string]any{"by": second, "by_seq": 7, "cause": "backlog"})
			snapshot := dispatch.WorkflowSnapshot{Issue: held, Project: "LEGION", Open: tc.shown != record.DoneStatus, Labeled: true,
				Status: tc.shown, Revision: 4}
			edit := func(seq int64) json.RawMessage {
				return issueEvent(held, seq, "issue.updated", person, map[string]any{"key": held, "title": held, "status": "backlog", "rank": "U",
					"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{"title"}})
			}
			// The board's log holds the issue's whole history, as Dispatch's does: every read of an open
			// issue reads its log after the record's cursor (R45).
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1004: notice}},
				log: map[string][]json.RawMessage{held: {edit(1), edit(2), edit(3), notice}}, snapshot: &snapshot}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			engine.UseTaskSynchronize()
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: held, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4}); err != nil {
				t.Fatalf("the worker's read of %s's notice on %s: %v", second, held, err)
			}
			got, seen := readIssue(t, pool, held), receipts()
			if got.StoppedBy != first || seen[second].BySeq != tc.receipt {
				t.Fatalf("%s, held by %s and shown %s in Dispatch, after %s's notice is stopped by %q with receipts %+v; want it held by %s and %s's receipt at %d",
					held, first, tc.shown, second, got.StoppedBy, seen, first, second, tc.receipt)
			}
		})
	}
}
