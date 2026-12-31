package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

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

func TestRecoveringALabelRemovalWrittenWhileDoneLeavesTheReopenedRootUnheld(t *testing.T) {
	t.Parallel()
	const root = "LEGION-395"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	labelled, unlabelled := []string{dispatch.LegionLabel}, []string{}
	event := func(seq int64, status string, labels []string, changed []string, fields map[string]any) json.RawMessage {
		payload := map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": labels,
			"resolved_repo": "acme/widgets", "changed": changed}
		for name, value := range fields {
			payload[name] = value
		}
		return issueEvent(root, seq, "issue.updated", person, payload)
	}
	removed := map[string]any{"legion_label_change": "removed"}
	closedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name    string
		issue   record.Issue
		log     []json.RawMessage
		shown   string
		through int64
		taken   bool
	}{
		{name: "a verified closed root, its label removed while done, then reopened to icebox", shown: "icebox", through: 4,
			issue: record.Issue{Phase: phase.Done, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, ClosedOnChecksAt: &closedAt},
			log: []json.RawMessage{event(1, record.DoneStatus, labelled, []string{"title"}, nil),
				event(2, record.DoneStatus, unlabelled, []string{"labels"}, removed),
				event(3, "icebox", unlabelled, []string{"status"}, nil),
				event(4, "icebox", unlabelled, []string{"title"}, nil)}},
		{name: "control: a live root, its label removed while in progress", shown: "in_progress", through: 3, taken: true,
			issue: record.Issue{Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress"},
			log: []json.RawMessage{event(1, "in_progress", labelled, []string{"title"}, nil),
				event(2, "in_progress", unlabelled, []string{"labels"}, removed),
				event(3, "in_progress", unlabelled, []string{"title"}, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seeded := tc.issue
			seeded.Key, seeded.Repo, seeded.DefaultBranch, seeded.GitHubRepo = root, "acme/widgets", "main", "acme/widgets"
			seeded.Project, seeded.Tree, seeded.Title, seeded.Generation, seeded.Rank = "LEGION", root, root, 1, "U"
			seeded.LastDispatchSeq, seeded.HandedOver = 1, true
			putOutboxIssue(t, pool, records, seeded)
			if got := readIssue(t, pool, root); got.VerifiedClosedRoot() == tc.taken {
				t.Fatalf("premise: %s recorded at %s/%s stands at its verified close %t", root, got.Phase, got.Status, got.VerifiedClosedRoot())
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

			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: false, Status: tc.shown, Revision: tc.through}
			stored := map[int64]json.RawMessage{}
			for i, raw := range tc.log {
				stored[1001+int64(i)] = raw
			}
			board := &nativeRecoveryBoard{
				nativeStopBoard: &nativeStopBoard{events: stored},
				log:             map[string][]json.RawMessage{root: tc.log},
				snapshot:        &snapshot,
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			before := ends()

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1000 + tc.through, Revision: tc.through}); err != nil {
				t.Fatalf("the worker's read of %s at %d, Dispatch showing %s: %v", root, tc.through, tc.shown, err)
			}
			got := readIssue(t, pool, root)
			if !tc.taken {
				if got.StoppedBy != "" || receipt() != 0 || ends() != before {
					t.Fatalf("%s after the scan of its label removal while done and its reopen to icebox is stopped by %q, receipt %d, end rows %d (were %d); want no hold, no receipt and no end row",
						root, got.StoppedBy, receipt(), ends(), before)
				}
				return
			}
			if got.StoppedBy != root || receipt() != 2 || ends() == before {
				t.Fatalf("control: %s after the scan of its label removal while in progress is stopped by %q, receipt %d, end rows %d (were %d); want it held by itself at 2 and its session ended",
					root, got.StoppedBy, receipt(), ends(), before)
			}
		})
	}
}
