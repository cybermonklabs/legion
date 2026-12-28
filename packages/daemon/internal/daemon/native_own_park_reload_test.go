package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestANativeReloadTakesTheOperatorsCommittedParkWithoutItsNotification: the operator asked the
// daemon to move the running root to icebox. The daemon recorded the write's asker, and Dispatch
// committed the write as the daemon's own move at the root's 8, but the daemon restarted before it
// applied it, and the notification of 8 never arrives. The issue worker first reads the root on a
// later title edit at 9. The root's log proves the park at 8, and the durable asker names the
// operator, so that read must hold the root: stopped by itself, its receipt at 8 and stop_seq 8. The
// control is the same stored move whose asker is the architect's: it stops nothing.
func TestANativeReloadTakesTheOperatorsCommittedParkWithoutItsNotification(t *testing.T) {
	t.Parallel()
	const root = "LEGION-340"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	event := func(seq int64, actor dispatch.Actor, status string, changed string) json.RawMessage {
		return issueEvent(root, seq, "issue.updated", actor, map[string]any{"key": root, "title": root, "status": status, "rank": "A",
			"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{changed}})
	}
	for _, tc := range []struct {
		name  string
		asker record.OwnWriteAsker
		holds bool
	}{
		{name: "the operator asked for the icebox", holds: true,
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "icebox", Requester: record.RequesterPerson, Person: "operator",
				Operation: "legion:set_status:" + root + ":operator"}},
		{name: "control: the architect's icebox",
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "icebox", Requester: claim.RoleArchitect,
				Operation: "legion:set_status:" + root + ":architect"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			engine.UseTaskSynchronize()
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Tree: root, Project: "LEGION", Title: root,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 7})
			recordOwnWriteIn(t, pool, tc.asker)
			park := event(8, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(root)}, "icebox", "status")
			edit := event(9, person, "icebox", "title")
			log := make([]json.RawMessage, 0, 9)
			for seq := int64(1); seq <= 7; seq++ {
				log = append(log, event(seq, person, "in_progress", "title"))
			}
			log = append(log, park, edit)
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "icebox", Revision: 9}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1008: park, 1009: edit}},
				log: map[string][]json.RawMessage{root: log}, snapshot: &snapshot}
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session,
				session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
				string(mustClaimToken(t, root, claim.RoleImplementer)), root, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s's generation 1: %v", root, err)
			}

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1009, Revision: 9}); err != nil {
				t.Fatalf("the worker's read of the title edit at 9: %v", err)
			}
			got := readIssue(t, pool, root)
			seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+root, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
				return records.StopsSeen(ctx, tx, root)
			})
			if err != nil {
				t.Fatal(err)
			}
			var ends int64
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'end_session'`, root).Scan(&ends); err != nil {
				t.Fatal(err)
			}
			if tc.holds && (got.StoppedBy != root || got.StopSeq != 8 || seen[root].BySeq != 8 || ends == 0) {
				t.Fatalf("%s after the title edit at 9 over the operator's park at 8 = stopped by %q at its own %d, receipt at %d, %d end rows; "+
					"want it stopped by itself at 8 with its receipt at 8 and its generation 1 run ended", root, got.StoppedBy, got.StopSeq, seen[root].BySeq, ends)
			}
			if !tc.holds && (got.StoppedBy != "" || ends != 0) {
				t.Fatalf("%s after the title edit at 9 over the architect's park at 8 = stopped by %q, %d end rows; want no stop and its run alone",
					root, got.StoppedBy, ends)
			}
		})
	}
}

type nativeRowBoard struct {
	*nativeStopBoard
	row dispatch.Issue
}

func (b *nativeRowBoard) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return b.row, nil
}
