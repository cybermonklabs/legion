package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type childTodoReadInterruption struct {
	*eventLogDispatch
	history, event           bool
	historyCalls, eventCalls atomic.Int32
}

func (d *childTodoReadInterruption) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key == writeChild && d.historyCalls.Add(1) == 1 && d.history {
		return nil, &dispatch.TransientError{Err: errors.New("test interrupted the child's first own event-log read")}
	}
	return d.eventLogDispatch.EventsAfter(ctx, key, after)
}

func (d *childTodoReadInterruption) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key == writeChild && id == 1002 && d.eventCalls.Add(1) == 1 && d.event {
		return nil, false, &dispatch.TransientError{Err: errors.New("test interrupted the first read of the child's exact own todo")}
	}
	return d.eventLogDispatch.IssueEvent(ctx, key, id)
}

func TestChildOwnTodoIsReplayedAfterAnInterruptedRead(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"control", "history", "event", "status-source-event"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			person := dispatch.Actor{Kind: "user", ID: "a-person"}
			r := newListedTodoRig(t, person, map[string]any{})
			board := &childTodoReadInterruption{
				eventLogDispatch: r.w.dispatch.(*eventLogDispatch),
				history:          arm == "history",
				event:            arm == "event" || arm == "status-source-event",
			}
			if arm == "status-source-event" {
				var todo struct {
					CreatedAt time.Time `json:"created_at"`
				}
				if err := json.Unmarshal(board.logs[writeChild][0], &todo); err != nil {
					t.Fatal(err)
				}
				r.todo.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
					Value: "todo", IssueRevision: 2,
					Changed: &dispatch.WorkflowPeopleSource{EventID: 1002, Sequence: 2, At: todo.CreatedAt, Actor: person},
				}}
				r.queue.client = missedCancellationSnapshots{snapshot: r.todo}
			}
			row := shownUnder(writeChild, "todo", writeRoot, false)
			row.Project, row.LastSeq = "CAPTURE", 2
			board.issues = map[string]dispatch.Issue{writeChild: row}
			r.w.dispatch = board
			ready := make(chan struct{})
			r.queue.ready = ready
			r.listed()
			close(ready)
			drained := func() {
				t.Helper()
				testwait.Eventually(t, "the task issue queue to finish its current work", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			drained()
			if arm != "control" {
				got := readIssue(t, r.w.pool, writeChild)
				if got.StoppedBy != writeRoot || got.Generation != 1 || got.ReadmittedSeq != 0 || got.LastDispatchSeq != 1 {
					t.Fatalf("the failed read must leave the child at the old hold: %+v", got)
				}
				firstHistory := int32(1)
				if arm == "status-source-event" {
					firstHistory = 0
				}
				if board.historyCalls.Load() != firstHistory || board.eventCalls.Load() != map[string]int32{"history": 0, "event": 1, "status-source-event": 1}[arm] {
					t.Fatalf("interruption boundary %s not reached exactly once: history=%d event=%d", arm, board.historyCalls.Load(), board.eventCalls.Load())
				}
				testwait.Eventually(t, "the interrupted read to leave a retry pending", r.queue.owesRetry)
				for turn := 0; turn < 3 && (r.queue.owesRetry() || r.w.owesIssueReconcile()); turn++ {
					r.queue.retry(t.Context())
					r.w.reconcileOwed(t.Context())
					drained()
				}
			}
			got := readIssue(t, r.w.pool, writeChild)
			if got.StoppedBy != "" || got.Generation != 2 || got.ReadmittedSeq != 2 || got.LastDispatchSeq != 2 {
				t.Fatalf("CHILD_TODO_REPLAY: %s left child at stop=%q generation=%d readmitted=%d revision=%d with history=%d event=%d", arm, got.StoppedBy, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, board.historyCalls.Load(), board.eventCalls.Load())
			}
			if board.historyCalls.Load() == 0 || board.eventCalls.Load() == 0 {
				t.Fatal("the child passed without enumerating its own log and replaying the stored todo")
			}
			if arm == "history" && (board.reads[writeChild] == 0 || board.historyCalls.Load() < 2) {
				t.Fatalf("the history retry did not re-read the child's issue row and exact history: rows=%d history=%d",
					board.reads[writeChild], board.historyCalls.Load())
			}
			if arm == "event" && board.eventCalls.Load() < 2 {
				t.Fatalf("the exact event was not retried after the interruption: reads=%d", board.eventCalls.Load())
			}
			if arm == "status-source-event" && (board.reads[writeChild] == 0 || board.eventCalls.Load() < 3) {
				t.Fatalf("the status-source retry did not re-read admission and replay the stored todo: rows=%d exact=%d",
					board.reads[writeChild], board.eventCalls.Load())
			}
			r.todoEvent()
			if duplicate := readIssue(t, r.w.pool, writeChild); duplicate.Generation != 2 || duplicate.ReadmittedSeq != 2 || duplicate.StoppedBy != "" {
				t.Fatalf("the later actual todo delivery spawned a second generation: %+v", duplicate)
			}
			t.Logf("CHILD_TODO_WITNESS arm=%s issue=%s revision=2 generation=2 rows=%d history=%d exact_replay=%d",
				arm, writeChild, board.reads[writeChild], board.historyCalls.Load(), board.eventCalls.Load())
		})
	}
}
