package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestSupersedingAQueuedStatusKeepsItsReasonOnce(t *testing.T) {
	t.Parallel()
	const (
		issueKey = "LEGION-208"
		project  = "LEGION"
		repo     = "acme/widgets"
		reason   = "task test of LEGION-208 stays stopped: LEGION-208 verifies, and no task of it starts at the generation whose work ended"
	)
	step := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	for _, tc := range []struct {
		name      string
		reason    string
		final     string
		moveAfter bool
	}{
		{name: "the reason survives", reason: reason, final: "in_progress"},
		{name: "an ordinary row without a reason", final: "in_progress"},
		{name: "a person overtakes the replacement read", reason: reason, final: "needs_review", moveAfter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			issue := record.Issue{Key: issueKey, Tree: issueKey, Project: project, Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
				Title: issueKey, Rank: "U", Phase: phase.Held, Hold: &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped},
				OwnState: record.IssueVerifying, Generation: 1, Status: "retro", DispatchStatus: "retro", LastDispatchSeq: 1, HandedOver: true}
			if tc.reason == "" {
				issue.DispatchStatus, issue.LastDispatchSeq = "todo", 2
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: issueKey, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenAt: time.Now().UTC()}
				return records.PutPlan(ctx, tx, version, []record.PlanTask{
					{Issue: issueKey, Generation: 1, PlanVersion: 1, Task: "merge", BlockText: "Merge the change.", Merges: true,
						State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceMerge}},
					{Issue: issueKey, Generation: 1, PlanVersion: 1, Task: "test", BlockText: "Test the change.", DoesNotMerge: true,
						State: record.TaskStopped, Place: step, StoppedReason: "the architect stopped this task"},
					{Issue: issueKey, Generation: 1, PlanVersion: 1, Task: "follow", BlockText: "Implement the next part.", DoesNotMerge: true,
						State: record.TaskWaiting},
				}, []record.PlanStep{
					{Issue: issueKey, Generation: 1, Task: "merge", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-merge"},
					{Issue: issueKey, Generation: 1, Task: "test", Position: 1, Role: "tester", Type: "testing", Agent: "test-change"},
					{Issue: issueKey, Generation: 1, Task: "follow", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-follow"},
				})
			}); err != nil {
				t.Fatalf("seed the verifying and stopped tasks: %v", err)
			}

			if tc.reason != "" {
				result, err := intake.ApplyFact(ctx, pool, "dispatch", "todo-while-verifying", intake.DispatchIssue{
					Key: issueKey, ResolvedRepo: repo, Seq: 2, Type: "issue.updated", Status: "todo", Title: issueKey, Rank: "U",
					PersonActor: "operator", HandedOver: true, StatusChanged: true, StatusMoveSeq: 2,
					TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2},
				}, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply the person's todo while a task verifies: %+v, %v", result, err)
				}
			} else {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issueKey, record.OrdinaryStatusWrite("retro", "todo", ""), time.Now().UTC()))
			}
			before := queuedReasonRows(t, ctx, pool, issueKey)
			if len(before) == 0 || before[0].kind != record.OutboxKindDispatchStatus || before[0].statusKind != record.OrdinaryStatusRow ||
				before[0].status != "retro" || before[0].observed != "todo" {
				t.Fatalf("setup: expected an older retro status assertion over todo, got %+v", before)
			}
			if tc.reason != "" {
				if !((len(before) == 1 && before[0].body == tc.reason) ||
					(len(before) == 2 && before[0].body == "" && before[1].kind == record.OutboxKindDispatchMessage && before[1].body == tc.reason)) {
					t.Fatalf("setup: the todo did not queue its exact reason once: %+v", before)
				}
			} else if len(before) != 1 || before[0].body != "" {
				t.Fatalf("setup: the control has a reason or extra row: %+v", before)
			}

			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				current, err := records.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				if current == nil || current.OwnState != record.IssueVerifying || !record.HeldFor(*current, record.HoldTaskStopped) || current.DispatchStatus != "todo" {
					return fmt.Errorf("after the todo: wanted a held, verifying root with Dispatch at todo, got %+v", current)
				}
				stored, err := records.Plan(ctx, tx, issueKey, current.Generation)
				if err != nil {
					return err
				}
				follow, ok := stored.TaskOf("follow")
				if !ok {
					return fmt.Errorf("the fixture plan has no follow task")
				}
				if err := records.MoveTask(ctx, tx, follow.ID, step, record.TaskRunning); err != nil {
					return err
				}
				return engine.PutTaskStanding(ctx, tx, *current, follow.Task, false)
			}); err != nil {
				t.Fatalf("project the separate task's newer implementing state: %v", err)
			}
			var state, stoppedReason string
			if err := pool.QueryRow(ctx, `select state, stopped_reason from plan_tasks where issue = $1 and generation = 1 and task = 'test'`, issueKey).Scan(&state, &stoppedReason); err != nil || state != "stopped" || stoppedReason != "the architect stopped this task" {
				t.Fatalf("the original task's stop changed: state %q, reason %q, error %v", state, stoppedReason, err)
			}

			var statuses []queuedReasonRow
			var messages []queuedReasonRow
			for _, row := range queuedReasonRows(t, ctx, pool, issueKey) {
				if row.kind == record.OutboxKindDispatchStatus {
					statuses = append(statuses, row)
				} else {
					messages = append(messages, row)
				}
			}
			if len(statuses) != 1 || statuses[0].id <= before[0].id || statuses[0].statusKind != record.OrdinaryStatusRow ||
				statuses[0].status != "in_progress" || statuses[0].observed != "todo" || statuses[0].body != "" {
				t.Fatalf("the newer assertion over todo must replace the older retro assertion %+v: got %+v", before[0], statuses)
			}

			board := newLiveDispatch(t, project)
			board.show(issueKey, "todo")
			board.trackStatusWrites(issueKey, 2)
			var client dispatch.Client = dispatch.New(board.url, api.DaemonAPIVersion(), nil)
			var reads *interleaving
			if tc.moveAfter {
				reads = &interleaving{Client: client, act: func() {
					board.show(issueKey, "needs_review")
					board.retainCue(issueKey, "issue.updated", map[string]any{"status": "needs_review"})
				}}
				client = reads
			}
			runner := &outbox{pool: pool, records: records, dispatchProject: project, dispatch: client, log: quietLogger(), now: time.Now,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			kinds := []record.OutboxKind{record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage}
			for range 2 {
				if drained, _ := runner.drain(ctx, issueKey, kinds); !drained {
					t.Fatal("drain the issue's deferred Dispatch status and comment rows")
				}
			}
			wantWrites := []string{"in_progress"}
			if tc.moveAfter {
				if !reads.done {
					t.Fatal("the newer status assertion never read Dispatch, so the compare-and-set race did not run")
				}
				wantWrites = nil
			}
			if got := board.statusWritesOf(issueKey); !slices.Equal(got, wantWrites) || board.statusOf(issueKey) != tc.final {
				t.Fatalf("Dispatch status is %q, writes %q, want %q and %q", board.statusOf(issueKey), got, tc.final, wantWrites)
			}
			if remaining := queuedReasonRows(t, ctx, pool, issueKey); len(remaining) != 0 {
				t.Fatalf("status or comment rows remain after delivery: %+v", remaining)
			}
			var comments []string
			for _, write := range board.writes() {
				if write.Issue == issueKey && write.Status == "" {
					comments = append(comments, write.Body)
				}
			}
			if tc.reason == "" {
				if len(messages) != 0 || len(comments) != 0 {
					t.Fatalf("an ordinary row without a reason produced message rows %+v and comments %q", messages, comments)
				}
				return
			}
			if len(messages) != 1 || messages[0].body != tc.reason {
				t.Fatalf("QUEUED_REASON_MISSING: replacement retained message rows %+v and Dispatch received comments %q, want one exact reason %q", messages, comments, tc.reason)
			}
			want := fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", tc.reason, messages[0].id)
			if !slices.Equal(comments, []string{want}) {
				t.Fatalf("Dispatch received comments %q, want exactly one %q", comments, want)
			}
		})
	}
}

type queuedReasonRow struct {
	id         int64
	kind       record.OutboxKind
	statusKind record.StatusRowKind
	status     string
	observed   string
	body       string
}

func queuedReasonRows(t *testing.T, ctx context.Context, pool *store.Pool, issue string) []queuedReasonRow {
	t.Helper()
	rows, err := pool.Query(ctx, `select id, kind, coalesce(payload->>'kind', ''), coalesce(payload->>'status', ''),
		coalesce(payload->>'observedStatus', ''), coalesce(payload->>'body', payload->>'reason', '') from outbox
		where issue = $1 and kind in ('dispatch_status', 'dispatch_message')
		order by case kind when 'dispatch_status' then 0 else 1 end, id`, issue)
	if err != nil {
		t.Fatalf("list the issue's queued status and comment rows: %v", err)
	}
	defer rows.Close()
	var result []queuedReasonRow
	for rows.Next() {
		var row queuedReasonRow
		if err := rows.Scan(&row.id, &row.kind, &row.statusKind, &row.status, &row.observed, &row.body); err != nil {
			t.Fatalf("read a queued status or comment row: %v", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issue's queued status and comment rows: %v", err)
	}
	return result
}
