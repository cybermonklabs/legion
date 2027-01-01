package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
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

type heldHistoryBoard struct {
	*nativeRecoveryBoard
	held    string
	release chan struct{}
	answer  error
	once    sync.Once
}

func (b *heldHistoryBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key == b.held {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if b.answer != nil {
			return nil, b.answer
		}
	}
	return b.nativeRecoveryBoard.EventsAfter(ctx, key, after)
}

func (b *heldHistoryBoard) answerAfter(wait time.Duration) {
	go func() {
		time.Sleep(wait)
		b.open()
	}()
}

func (b *heldHistoryBoard) open() { b.once.Do(func() { close(b.release) }) }

func TestAnActiveRecipientStopsBeforeAnyDescendantHistoryReturns(t *testing.T) {
	t.Parallel()
	const source, bySeq, bound = "OTHER-1", 31, 10 * time.Second
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	notice := func(key string, seq int64) json.RawMessage {
		return issueEvent(key, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	}
	edit := func(key string, seq int64) json.RawMessage {
		return issueEvent(key, seq, "issue.updated", person, map[string]any{"key": key, "title": key, "status": "in_progress", "rank": "U",
			"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{"title"}})
	}
	for _, arm := range []struct {
		name, recipient, child string
		answer                 error
		after                  time.Duration
	}{
		{name: "the child's history stays open", recipient: "LEGION-420", child: "LEGION-421", after: time.Hour},
		{name: "the child's history fails after the bound", recipient: "LEGION-422", child: "LEGION-423",
			answer: errors.New("the history of LEGION-423 is unavailable"), after: bound + 2*time.Second},
		{name: "control: the child's history answers at once", recipient: "LEGION-424", child: "LEGION-425"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			recipient, child, under := arm.recipient, arm.child, arm.recipient
			putOutboxIssue(t, pool, records, record.Issue{Key: recipient, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: recipient, Title: recipient, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			putOutboxIssue(t, pool, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: recipient, Parent: &under, Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 2})
			worker := mustClaimToken(t, recipient, claim.RoleImplementer)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, $3, 1, 'ses-recipient', '/sessions/recipient.jsonl', 'idle', 0, 0, 0, 0)`,
				string(worker), recipient, string(claim.RoleImplementer)); err != nil {
				t.Fatalf("seed the implementer claim of %s: %v", recipient, err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: recipient, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 2}
			board := &heldHistoryBoard{held: child, release: make(chan struct{}), answer: arm.answer, nativeRecoveryBoard: &nativeRecoveryBoard{
				nativeStopBoard: &nativeStopBoard{
					events:   map[int64]json.RawMessage{1002: notice(recipient, 2)},
					children: map[string][]dispatch.IssueSummary{recipient: {{Key: child, Status: "in_progress", Parent: &under}}},
				},
				log:      map[string][]json.RawMessage{recipient: {edit(recipient, 1), notice(recipient, 2)}, child: {edit(child, 1), edit(child, 2)}},
				snapshot: &snapshot,
			}}
			t.Cleanup(board.open)
			if arm.after > 0 {
				board.answerAfter(arm.after)
			} else {
				board.open()
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

			applied := make(chan error, 1)
			go func() {
				applied <- queue.reconcile(ctx, intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2})
			}()
			select {
			case err := <-applied:
				if err != nil {
					t.Fatalf("the notice of the running %s: %v; want it applied", recipient, err)
				}
			case <-time.After(bound):
				t.Fatalf("the notice of the running %s was not applied within %s while the history of its child %s had not returned",
					recipient, bound, child)
			}
			ends, receipt := 0, int64(0)
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'end_session'`, recipient).Scan(&ends); err != nil {
				t.Fatal(err)
			}
			seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+recipient, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
				return records.StopsSeen(ctx, tx, recipient)
			})
			if err != nil {
				t.Fatal(err)
			}
			receipt = seen[source].BySeq
			if got := readIssue(t, pool, recipient); got.StoppedBy != source || record.InWorkflow(*got) || receipt != bySeq || ends == 0 {
				t.Fatalf("%s within %s of its own notice stands at %s/%s, stopped by %q, receipt %d, %d session ends; want it held by %s at %d and its writer's session ended",
					recipient, bound, got.Phase, got.Status, got.StoppedBy, receipt, ends, source, bySeq)
			}
			if got := readIssue(t, pool, child); arm.after > 0 && got.StoppedBy != "" {
				t.Fatalf("the child %s, whose own notice is withheld, is stopped by %q after its parent's notice; want it held by no stop", child, got.StoppedBy)
			}
		})
	}
}
