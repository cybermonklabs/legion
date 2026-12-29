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

type hiddenChildBoard struct {
	*nativeRecoveryBoard
	hideChild bool
}

func (b hiddenChildBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	page, err := storedEventsPage(issue, after, b.log[issue])
	if err != nil || !b.hideChild {
		return page, err
	}
	bound := page.Last
	visible := dispatch.EventPage{Last: after, CoveredThrough: &bound}
	for _, raw := range page.Events {
		var event struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.Type != "child.status" {
			visible.Events, visible.Last = append(visible.Events, raw), event.Seq
		}
	}
	return visible, nil
}

// TestANativeStopNoticeAfterAHiddenChildEventIsApplied is
// TestANativeStopNoticeTheWorkerMissedIsAppliedAtItsOwnSequence with a child event at seq 3 on the
// running root's log, just before another project's stop notice at 4. Where Dispatch hides the
// child event from the daemon, the notice must still stop the run, missed (the worker reads only a
// later edit at 5) or delivered (the worker reads the notice itself). Each read is tried twice, as
// the reconcile's retry would, to show whether the stop ever applies. The controls show the same
// child event to the daemon.
func TestANativeStopNoticeAfterAHiddenChildEventIsApplied(t *testing.T) {
	t.Parallel()
	const root, source = "LEGION-350", "OTHER-1"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	labelled := []string{dispatch.LegionLabel}
	edit := func(seq int64, status string, changed ...string) json.RawMessage {
		return issueEvent(root, seq, "issue.updated", person, map[string]any{"key": root, "title": root, "status": status, "rank": "U",
			"labels": labelled, "resolved_repo": "acme/widgets", "changed": changed})
	}
	notice := func(seq int64) json.RawMessage {
		return issueEvent(root, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": 14, "cause": "backlog"})
	}
	child := func(seq int64) json.RawMessage {
		return issueEvent(root, seq, "child.status", person, map[string]any{"child_key": "PRIV-7", "from": "todo", "to": "in_progress"})
	}
	missed := intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1005, Revision: 5}
	delivered := intake.IssueHint{Issue: root, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4}
	for _, tc := range []struct {
		name     string
		hide     bool
		log      []json.RawMessage
		revision int64
		hint     intake.IssueHint
	}{
		{name: "a missed notice after a hidden child event", revision: 5, hint: missed, hide: true,
			log: []json.RawMessage{edit(1, "in_progress", "title"), edit(2, "in_progress", "title"), child(3), notice(4), edit(5, "in_progress", "title")}},
		{name: "control: a missed notice after a shown child event", revision: 5, hint: missed,
			log: []json.RawMessage{edit(1, "in_progress", "title"), edit(2, "in_progress", "title"), child(3), notice(4), edit(5, "in_progress", "title")}},
		{name: "a delivered notice right after a hidden child event", revision: 4, hint: delivered, hide: true,
			log: []json.RawMessage{edit(1, "in_progress", "title"), edit(2, "in_progress", "title"), child(3), notice(4)}},
		{name: "control: a delivered notice right after a shown child event", revision: 4, hint: delivered,
			log: []json.RawMessage{edit(1, "in_progress", "title"), edit(2, "in_progress", "title"), child(3), notice(4)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 2, HandedOver: true})
			worker := mustClaimToken(t, root, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
				string(worker), root, string(claim.RoleImplementer)); err != nil {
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
				return seen[source].BySeq
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: tc.revision}
			stored := make(map[int64]json.RawMessage, len(tc.log))
			for _, raw := range tc.log {
				var head struct {
					ID int64 `json:"id"`
				}
				if err := json.Unmarshal(raw, &head); err != nil {
					t.Fatal(err)
				}
				if tc.hide && head.ID == 1003 {
					continue
				}
				stored[head.ID] = raw
			}
			board := hiddenChildBoard{&nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored},
				log: map[string][]json.RawMessage{root: tc.log}, snapshot: &snapshot}, tc.hide}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			before := ends()
			for attempt := 1; attempt <= 2; attempt++ {
				if err := queue.reconcile(ctx, tc.hint); err != nil {
					t.Errorf("attempt %d of the worker's read of %s (%s at %d, Dispatch at %d): %v", attempt, root, tc.hint.Kind, tc.hint.Revision, tc.revision, err)
				}
			}
			got := readIssue(t, pool, root)
			if got.StoppedBy != source || record.InWorkflow(*got) || got.Generation != 1 || receipt() != 14 || ends() == before {
				t.Fatalf("%s after two reads, whose log holds %s's notice at 4, stands at %s/%s at %d, generation %d, stopped by %q, receipt %d, end rows %d (were %d); want generation 1 stopped by %s at 14 and its session ended",
					root, source, got.Phase, got.Status, got.LastDispatchSeq, got.Generation, got.StoppedBy, receipt(), ends(), before, source)
			}
		})
	}
}
