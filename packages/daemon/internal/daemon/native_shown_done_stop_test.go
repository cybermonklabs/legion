package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestANativeStopNoticeOfAHeldIssueDispatchShowsDoneTakesNoReceipt delivers another project's
// issue.stopped notice through the native issue worker to an issue Dispatch shows done. R36's
// receipt rule excludes such an issue: it keeps any stop that holds it, takes no receipt or mark of
// the later stop and no release from it, so nothing records that stop against a closed issue. That
// holds where this daemon's own observations still read backlog: the notice was written while the
// issue was open, then a person closed it, and the worker reads the fresh done snapshot before the
// close event reaches it. The control: the same held recipient while Dispatch shows it in backlog
// takes the receipt of the later stop and keeps the earlier stop.
func TestANativeStopNoticeOfAHeldIssueDispatchShowsDoneTakesNoReceipt(t *testing.T) {
	t.Parallel()
	const held, first, second = "LEGION-360", "OTHER-1", "OTHER-2"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	for _, tc := range []struct {
		name     string
		observed string // this daemon's record of Dispatch's status
		shown    string // the fresh snapshot's status
		unheld   bool
		receipt  int64
	}{
		{name: "a held issue Dispatch shows done", observed: record.DoneStatus, shown: record.DoneStatus},
		{name: "a held issue observed in backlog that Dispatch now shows done", observed: "backlog", shown: record.DoneStatus},
		{name: "an issue no stop holds, observed in backlog, that Dispatch now shows done", observed: "backlog", shown: record.DoneStatus, unheld: true},
		{name: "control: a held issue Dispatch shows in backlog", observed: "backlog", shown: "backlog", receipt: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: held, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: held, Title: held, Phase: phase.Done, Generation: 1, Status: "backlog",
				DispatchStatus: tc.observed, Rank: "U", LastDispatchSeq: 3, HandedOver: true})
			want := first
			if tc.unheld {
				want = ""
			} else if _, err := pool.Exec(ctx, `update issues set stopped_by = $2 where key = $1`, held, first); err != nil {
				t.Fatalf("seed the stop of %s that holds %s: %v", first, held, err)
			}
			worker := mustClaimToken(t, held, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-held', '/sessions/held.jsonl', 'idle', 0, 0, 0, 0)`,
				string(worker), held, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", held, err)
			}
			ends := func() (rows int64) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'end_session'`, held).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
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
			revision := int64(4)
			if tc.shown == record.DoneStatus && tc.observed != record.DoneStatus {
				revision = 5 // the person's close at 5 has not reached the worker
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: held, Project: "LEGION", Open: tc.shown != record.DoneStatus, Labeled: true,
				Status: tc.shown, Revision: revision}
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
			before := ends()
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: held, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4}); err != nil {
				t.Fatalf("the worker's read of %s's notice on %s: %v", second, held, err)
			}
			got, seen := readIssue(t, pool, held), receipts()
			if got.StoppedBy != want || seen[second].BySeq != tc.receipt || tc.shown == record.DoneStatus && ends() != before {
				t.Fatalf("%s, observed %s and shown %s in Dispatch, after %s's notice is stopped by %q with receipts %+v and end rows %d (were %d); want stopped by %q, %s's receipt at %d and no release where Dispatch shows it done",
					held, tc.observed, tc.shown, second, got.StoppedBy, seen, ends(), before, want, second, tc.receipt)
			}
		})
	}
}
