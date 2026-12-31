package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type historicParkBoard struct {
	*nativeRecoveryBoard
	row dispatch.Issue
}

func (b *historicParkBoard) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return b.row, nil
}

func TestAControllersParkTheWorkerMissedIsTakenWhileDispatchShowsTheRootBackAtWork(t *testing.T) {
	t.Parallel()
	const root = "LEGION-390"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	controller := dispatch.Actor{Kind: "session", ID: "ses-controller"}
	labelled := []string{dispatch.LegionLabel}
	event := func(seq int64, actor dispatch.Actor, status string, changed []string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": labelled,
			"resolved_repo": "acme/widgets", "changed": changed}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(root, seq, "issue.updated", actor, payload)
	}
	running := event(1, person, "in_progress", []string{"title"}, nil)
	park := event(2, controller, "backlog", []string{"status"}, map[string]any{"status_role": string(claim.RoleController)})
	for _, tc := range []struct {
		name  string
		log   []json.RawMessage
		shown string
	}{
		{name: "the row shows the root back in progress at 4 after a direct move at 3", shown: "in_progress",
			log: []json.RawMessage{running, park, event(3, person, "in_progress", []string{"status"}, nil),
				event(4, person, "in_progress", []string{"title"}, nil)}},
		{name: "control: the row still shows the park at 4", shown: "backlog",
			log: []json.RawMessage{running, park, event(3, person, "backlog", []string{"title"}, nil),
				event(4, person, "backlog", []string{"title"}, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			if _, err := pool.Exec(ctx, `update issues set handed_over = true where key = $1`, root); err != nil {
				t.Fatalf("persist the handover of %s: %v", root, err)
			}
			if got := readIssue(t, pool, root); !got.HandedOver || !got.TaskRootNeedsHistory(4) {
				t.Fatalf("premise: %s is recorded handed over %t, needing its history through 4 %t; want both",
					root, got.HandedOver, got.TaskRootNeedsHistory(4))
			}
			writer := mustClaimToken(t, root, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
				string(writer), root, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", root, err)
			}
			ends := func() (rows int64) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'end_session'`, root).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			receipt := func() int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+root, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, root)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[root].BySeq
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: tc.shown, Revision: 4}
			stored := map[int64]json.RawMessage{}
			for i, raw := range tc.log {
				stored[1001+int64(i)] = raw
			}
			board := &historicParkBoard{
				nativeRecoveryBoard: &nativeRecoveryBoard{
					nativeStopBoard: &nativeStopBoard{events: stored},
					log:             map[string][]json.RawMessage{root: tc.log},
					snapshot:        &snapshot,
				},
				row: dispatch.Issue{Key: root, Project: "LEGION", Title: root, Status: tc.shown, HandedOver: true, LastSeq: 4},
			}
			if board.row.Status != snapshot.Status || board.row.LastSeq != snapshot.Revision || board.row.HandedOver != snapshot.Labeled {
				t.Fatalf("premise: Dispatch's row %+v and the workflow snapshot %+v disagree", board.row, snapshot)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			before := ends()

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4}); err != nil {
				t.Fatalf("the worker's first read of %s at 4, Dispatch showing %s: %v", root, tc.shown, err)
			}
			got := readIssue(t, pool, root)
			if got.StoppedBy != root || record.InWorkflow(*got) || receipt() != 2 || ends() == before {
				t.Fatalf("%s after the first read at 4, Dispatch showing %s, stands at %s/%s, stopped by %q, receipt %d, end rows %d (were %d); want it stopped by itself at 2 and its session ended",
					root, tc.shown, got.Phase, got.Status, got.StoppedBy, receipt(), ends(), before)
			}
		})
	}
}
