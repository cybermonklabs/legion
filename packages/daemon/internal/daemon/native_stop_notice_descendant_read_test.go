package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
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

type failingHistoryBoard struct {
	*nativeRecoveryBoard
	failing string
	reads   atomic.Int64
}

func (b *failingHistoryBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key == b.failing {
		b.reads.Add(1)
		return nil, errors.New("the history of " + key + " is unavailable")
	}
	return b.nativeRecoveryBoard.EventsAfter(ctx, key, after)
}

func (b *failingHistoryBoard) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if issue == b.failing {
		b.reads.Add(1)
		return dispatch.EventPage{}, errors.New("the history of " + issue + " is unavailable")
	}
	return b.nativeRecoveryBoard.EventsPage(ctx, issue, after)
}

func queuedRead(q *taskIssueQueue, key string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.issues[key] != nil
}

// TestANativeStopNoticeDoesNotWaitOnADescendantsHistory delivers another project's stop notice to
// the native issue worker while Dispatch cannot answer for the history of a child of the recipient.
// The recipient's own effect must not wait on that read:
//   - a notice of an issue this project does not record is acknowledged, and the child's history is
//     not read: the stop walks beneath no unrecorded recipient;
//   - a notice of a running issue holds it and ends its session on that first read, though the
//     child's history cannot be read. The stop walks beneath it to nothing and wakes the child this
//     daemon records beneath it, which, once Dispatch answers for it, takes the stop from its own
//     notice at its own sequence (R36 gives each open descendant its own notice; R45).
func TestANativeStopNoticeDoesNotWaitOnADescendantsHistory(t *testing.T) {
	t.Parallel()
	const source, bySeq = "OTHER-1", 21
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	notice := func(key string, seq int64) json.RawMessage {
		return issueEvent(key, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	}
	edit := func(key string, seq int64) json.RawMessage {
		return issueEvent(key, seq, "issue.updated", person, map[string]any{"key": key, "title": key, "status": "in_progress", "rank": "U",
			"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{"title"}})
	}
	processed := func(t *testing.T, pool *store.Pool, event int64) (done bool) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
			intake.DispatchEventID(event)).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	rig := func(t *testing.T, pool *store.Pool, records *record.Postgres, recipient, child string) (*taskIssueQueue, *failingHistoryBoard) {
		t.Helper()
		under := recipient
		snapshot := dispatch.WorkflowSnapshot{Issue: recipient, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2}
		board := &failingHistoryBoard{failing: child, nativeRecoveryBoard: &nativeRecoveryBoard{
			nativeStopBoard: &nativeStopBoard{
				events:   map[int64]json.RawMessage{1002: notice(recipient, 2)},
				children: map[string][]dispatch.IssueSummary{recipient: {{Key: child, Status: "in_progress", Parent: &under}}},
			},
			log:      map[string][]json.RawMessage{recipient: {edit(recipient, 1), notice(recipient, 2)}},
			snapshot: &snapshot,
		}}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		queue := nativeStopQueue(t, pool, records, board, engine)
		queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
		return queue, board
	}

	t.Run("a notice of an issue this project does not record", func(t *testing.T) {
		t.Parallel()
		const recipient, child = "LEGION-410", "LEGION-411"
		pool, records := isolatedOutboxPool(t), record.NewStore()
		queue, board := rig(t, pool, records, recipient, child)

		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2}); err != nil {
			t.Fatalf("the notice of the unrecorded %s, while the history of its child %s cannot be read: %v; want it acknowledged", recipient, child, err)
		}
		if !processed(t, pool, 1002) {
			t.Fatalf("the notice of the unrecorded %s is not recorded as applied", recipient)
		}
		if got := board.reads.Load(); got != 0 {
			t.Fatalf("the notice of the unrecorded %s read the history of its child %s %d times, want none", recipient, child, got)
		}
	})

	t.Run("a notice of a running issue", func(t *testing.T) {
		t.Parallel()
		const recipient, child = "LEGION-412", "LEGION-413"
		ctx := t.Context()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: recipient, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: recipient, Title: recipient, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
		worker := mustClaimToken(t, recipient, claim.RoleImplementer)
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $2, $3, 1, 'ses-recipient', '/sessions/recipient.jsonl', 'idle', 0, 0, 0, 0)`,
			string(worker), recipient, string(claim.RoleImplementer)); err != nil {
			t.Fatalf("seed the implementer claim of %s: %v", recipient, err)
		}
		ends := func() (rows int64) {
			t.Helper()
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'end_session'`, recipient).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		receipt := func(key string) int64 {
			t.Helper()
			seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+key, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
				return records.StopsSeen(ctx, tx, key)
			})
			if err != nil {
				t.Fatal(err)
			}
			return seen[source].BySeq
		}
		under := recipient
		putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: recipient, Parent: &under, Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 2})
		queue, board := rig(t, pool, records, recipient, child)
		before := ends()

		if err := queue.reconcile(ctx, intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2}); err != nil {
			t.Fatalf("the notice of the running %s, while the history of its child %s cannot be read: %v; want it applied", recipient, child, err)
		}
		if got := readIssue(t, pool, recipient); got.StoppedBy != source || record.InWorkflow(*got) || receipt(recipient) != bySeq || ends() == before {
			t.Fatalf("%s after its own notice, while the history of its child %s cannot be read, stands at %s/%s, stopped by %q, receipt %d, end rows %d (were %d); want it stopped by %s at %d and its session ended",
				recipient, child, got.Phase, got.Status, got.StoppedBy, receipt(recipient), ends(), before, source, bySeq)
		}
		if got := readIssue(t, pool, child).StoppedBy; got != "" || !queuedRead(queue, child) {
			t.Fatalf("the child %s after its parent's notice, while its history cannot be read, is stopped by %q, read queued %t; want it unmarked by the walk and its own read queued",
				child, got, queuedRead(queue, child))
		}

		board.failing = ""
		board.log[child] = []json.RawMessage{edit(child, 1), edit(child, 2), notice(child, 3)}
		childSnapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Status: "in_progress", Revision: 3}
		board.snapshot = &childSnapshot
		queue.client = nativeRecoverySnapshots{snapshot: &childSnapshot}
		if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Reload: true}); err != nil {
			t.Fatalf("the woken read of %s: %v", child, err)
		}
		if got := readIssue(t, pool, child); got.StoppedBy != source || receipt(child) != bySeq {
			t.Fatalf("the child %s after its woken read, whose log holds its own notice of %s's stop at 3, stands at %s/%s, stopped by %q, receipt %d; want it stopped by %s at %d",
				child, source, got.Phase, got.Status, got.StoppedBy, receipt(child), source, bySeq)
		}
	})
}

func TestAHiddenStopNoticeWakesEveryRecordedDescendant(t *testing.T) {
	t.Parallel()
	const recipient, held, unheld, sameSource = "LEGION-414", "LEGION-415", "LEGION-416", "LEGION-417"
	const source = "OTHER-1"
	for _, hidden := range []bool{true, false} {
		name := "hidden source wakes every descendant"
		if !hidden {
			name = "named source leaves a descendant already held by that source"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: recipient, Tree: recipient, Project: "LEGION", Title: recipient,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1})
			for _, key := range []string{held, unheld, sameSource} {
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: recipient, Parent: record.ParentOf(recipient), Project: "LEGION", Title: key,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1})
			}
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := records.MarkStopped(ctx, tx, []string{held}, recipient); err != nil {
					return err
				}
				_, err := records.MarkStopped(ctx, tx, []string{sameSource}, source)
				return err
			})
			payload := map[string]any{"cause": "backlog"}
			if !hidden {
				payload["by"], payload["by_seq"] = source, 21
			}
			notice := issueEvent(recipient, 2, intake.StopReachedEventType, dispatch.Actor{Kind: "user", ID: "smoke"}, payload)
			board := &nativeStopBoard{events: map[int64]json.RawMessage{1002: notice}}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			if err := queue.applyStopReached(t.Context(), intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2}); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				key, by string
				queued  bool
			}{
				{key: held, by: recipient, queued: true},
				{key: unheld, queued: true},
				{key: sameSource, by: source, queued: hidden},
			} {
				if got := readIssue(t, pool, tc.key); got.StoppedBy != tc.by || got.Generation != 1 {
					t.Errorf("the notice changed descendant %s to %+v, want holder %q at generation 1 retained", tc.key, got, tc.by)
				}
				if got := queuedRead(queue, tc.key); got != tc.queued {
					t.Errorf("descendant %s has a queued read %t, want %t", tc.key, got, tc.queued)
				}
			}
		})
	}
}
