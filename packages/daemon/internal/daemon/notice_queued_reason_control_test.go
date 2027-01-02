package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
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
		oldRow    bool
	}{
		{name: "the reason survives", reason: reason, final: "in_progress"},
		{name: "an ordinary row without a reason", final: "in_progress"},
		{name: "a person overtakes the replacement read", reason: reason, final: "needs_review", moveAfter: true},
		{name: "the row holds its reason inside, as an older build queued it", reason: reason, final: "in_progress", oldRow: true},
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
			byFact := tc.reason != "" && !tc.oldRow
			if !byFact {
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

			if byFact {
				result, err := intake.ApplyFact(ctx, pool, "dispatch", "todo-while-verifying", intake.DispatchIssue{
					Key: issueKey, ResolvedRepo: repo, Seq: 2, Type: "issue.updated", Status: "todo", Title: issueKey, Rank: "U",
					PersonActor: "operator", HandedOver: true, StatusChanged: true, StatusMoveSeq: 2,
					TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2},
				}, engine)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply the person's todo while a task verifies: %+v, %v", result, err)
				}
			} else {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issueKey, record.OrdinaryStatusWrite("retro", "todo", tc.reason), time.Now().UTC()))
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
			if tc.oldRow && messages[0].id != before[0].id {
				t.Fatalf("the reason moved from row %d to row %d, so a post that a run of the old row made is not found", before[0].id, messages[0].id)
			}
			want := fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", tc.reason, messages[0].id)
			if !slices.Equal(comments, []string{want}) {
				t.Fatalf("Dispatch received comments %q, want exactly one %q", comments, want)
			}
		})
	}
	for _, tc := range []struct {
		name                    string
		status, observed, shown string
		besideClose, closes     bool
		end                     func(t *testing.T, o oldRow)
	}{
		{
			name:   "a newer status replaces it while a run holds it, and that run posts the reason and ends first",
			status: "retro", observed: "in_progress", shown: "in_progress",
			end: func(t *testing.T, o oldRow) { o.runWhile(t, func() { o.supersede(t, reason) }) },
		},
		{
			name:   "a newer status replaces it while a run holds it, and that run fails before it posts",
			status: "retro", observed: "in_progress", shown: "in_progress",
			end: func(t *testing.T, o oldRow) {
				o.runWhile(t, func() {
					o.supersede(t, reason)
					o.board.getErr = errors.New("Dispatch is unreachable")
				})
				o.board.getErr = nil
			},
		},
		{
			name:   "a newer status replaces it while a run holds it, and the comment is sent first",
			status: "retro", observed: "in_progress", shown: "in_progress",
			end: func(t *testing.T, o oldRow) {
				o.runWhile(t, func() {
					o.supersede(t, reason)
					runOutboxAt(t, o.second, o.second.now().Add(time.Second))
					if len(o.board.posts) != 1 {
						t.Fatalf("comments before the first run posts = %+v, want the one of the reason's own row", o.board.posts)
					}
				})
			},
		},
		{
			name:   "its issue leaves the workflow or is asked to close, and the older close request goes too",
			status: "retro", observed: "in_progress", shown: "in_progress", besideClose: true,
			end: func(t *testing.T, o oldRow) {
				o.drop(t, func(ctx context.Context, tx pgx.Tx) error {
					return o.first.records.DropStatusWrites(ctx, tx, closeRequestIssue)
				})
			},
		},
		{
			name:   "Dispatch shows the daemon's own close, and the close request stays",
			status: "retro", observed: "in_progress", shown: "in_progress", besideClose: true, closes: true,
			end: func(t *testing.T, o oldRow) {
				o.drop(t, func(ctx context.Context, tx pgx.Tx) error {
					return o.first.records.DropStatusWritesBesideClose(ctx, tx, closeRequestIssue)
				})
			},
		},
		{
			name:   "a person moved the issue before it ran",
			status: "retro", observed: "in_progress", shown: "backlog",
			end: func(t *testing.T, o oldRow) { o.runUnwritten(t) },
		},
		{
			name:   "the daemon records the close Dispatch shows",
			status: "in_progress", observed: record.DoneStatus, shown: record.DoneStatus,
			end: func(t *testing.T, o oldRow) {
				if tag, err := o.first.pool.Exec(t.Context(), `update issues set closed_on_checks_at = now() where key = $1`, closeRequestIssue); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("record the close of %s on its checks: %d rows, %v; want one", closeRequestIssue, tag.RowsAffected(), err)
				}
				o.runUnwritten(t)
			},
		},
	} {
		t.Run("an older build's row ends: "+tc.name, func(t *testing.T) {
			t.Parallel()
			closes := &dispatchCloses{}
			o := oldRow{first: closeOutbox(t, closes)}
			o.board = &reasonBoard{outboxDispatch: closes.board, now: o.first.now}
			o.board.issue.Status, o.board.statusApplied = tc.shown, true
			o.first.dispatch = o.board
			o.second = &outbox{pool: o.first.pool, records: o.first.records, dispatchProject: project, dispatch: o.board,
				requestClose: o.first.requestClose, closeState: o.first.closeState, log: quietLogger(), now: o.first.now,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: o.first.coreNow}
			closeRow := queuedReasonRows(t, t.Context(), o.first.pool, closeRequestIssue)[0].id
			if !tc.besideClose {
				o.drop(t, func(ctx context.Context, tx pgx.Tx) error {
					return o.first.records.DropOutboxRows(ctx, tx, []int64{closeRow})
				})
			}
			enqueueOutbox(t, o.first.pool, o.first.records, mustOutboxRow(t, closeRequestIssue,
				record.OrdinaryStatusWrite(tc.status, tc.observed, reason), o.first.now()))
			queued := queuedReasonRows(t, t.Context(), o.first.pool, closeRequestIssue)
			o.id = queued[len(queued)-1].id

			tc.end(t, o)
			for _, after := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute} {
				runOutboxAt(t, o.second, o.first.now().Add(after))
			}

			post := func(row int64, text string) string {
				return fmt.Sprintf("legion-LEGION-outbox-%d: %s\n\n<!-- legion-outbox:%d -->", row, text, row)
			}
			want := []string{post(o.id, reason)}
			if tc.closes {
				want = append(want, post(closeRow, closeReason))
			}
			var got []string
			for _, sent := range o.board.posts {
				got = append(got, sent.key+": "+sent.body)
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("comments = %q, want %q", got, want)
			}
			if left := queuedReasonRows(t, t.Context(), o.first.pool, closeRequestIssue); len(left) != 0 {
				t.Fatalf("status or comment rows remain after delivery: %+v", left)
			}
		})
	}
}

type oldRow struct {
	first, second *outbox
	board         *reasonBoard
	id            int64
}

func (o oldRow) supersede(t *testing.T, reason string) {
	t.Helper()
	newer := mustOutboxRow(t, closeRequestIssue, record.OrdinaryStatusWrite("todo", "in_progress", ""), o.first.now())
	o.drop(t, func(ctx context.Context, tx pgx.Tx) error {
		if err := o.first.records.DropStatusWritesOfKinds(ctx, tx, closeRequestIssue, record.OrdinaryStatusRow); err != nil {
			return err
		}
		return o.first.records.Enqueue(ctx, tx, newer)
	})
	want := queuedReasonRow{id: o.id, kind: record.OutboxKindDispatchMessage, body: reason}
	if rows := queuedReasonRows(t, t.Context(), o.first.pool, closeRequestIssue); len(rows) != 2 || rows[1] != want {
		t.Fatalf("rows after a newer status = %+v, want that status and the reason %+v", rows, want)
	}
}

func (o oldRow) drop(t *testing.T, drop func(context.Context, pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(t.Context(), o.first.pool, drop); err != nil {
		t.Fatalf("drop the queued status rows: %v", err)
	}
}

func (o oldRow) runWhile(t *testing.T, meanwhile func()) {
	t.Helper()
	reads := 0
	o.board.issueRead = func() {
		if reads++; reads == 1 {
			meanwhile()
		}
	}
	held := lapsedClose{second: o.first, row: o.id, at: o.first.now()}.claim(t)
	err := o.first.execute(t.Context(), held)
	o.first.settle(t.Context(), held, err)
	if reads == 0 {
		t.Fatalf("the run of row %d never read Dispatch, so it did not hold the row", o.id)
	}
}

func (o oldRow) runUnwritten(t *testing.T) {
	t.Helper()
	o.runWhile(t, func() {})
	if len(o.board.statuses) != 0 || len(o.board.posts) != 0 {
		t.Fatalf("the run wrote the statuses %q and the comments %+v, want its row to end before either", o.board.statuses, o.board.posts)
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
