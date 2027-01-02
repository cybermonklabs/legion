package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

type childTodoStopOrderBoard struct {
	*childTodoReadInterruption
	t        *testing.T
	snapshot dispatch.WorkflowSnapshot
}

type childTodoStopOrderSnapshots struct {
	dispatch.TaskIssueClient
	board *childTodoStopOrderBoard
}

func (s childTodoStopOrderSnapshots) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	b := s.board
	if key != writeChild {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected workflow snapshot for %s", key)
	}
	b.t.Logf("READ snapshot=%d status=%s status_source=%d parent=%s", b.snapshot.Revision, b.snapshot.Status,
		b.snapshot.People.Status.Changed.Sequence, b.snapshot.Parent.Issue)
	return b.snapshot, nil
}

func (b *childTodoStopOrderBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := storedEventsPage(key, after, b.logs[key])
	b.t.Logf("READ history issue=%s after=%d last=%d snapshot=%d rows=%d error=%v",
		key, after, page.Last, b.snapshot.Revision, len(page.Events), err)
	return page, err
}

func (b *childTodoStopOrderBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	raw, found, err := b.childTodoReadInterruption.IssueEvent(ctx, key, id)
	b.t.Logf("READ exact issue=%s id=%d found=%t error=%v", key, id, found, err)
	return raw, found, err
}

func (b *childTodoStopOrderBoard) show(t *testing.T, revision, source int64, status string, actor dispatch.Actor) {
	t.Helper()
	var event struct {
		CreatedAt time.Time `json:"created_at"`
	}
	raw, found, err := storedEvent(b.logs[writeChild], writeChild, 1000+source)
	if err != nil || !found {
		t.Fatalf("fixture is missing the %s event at %d: found=%t error=%v", status, source, found, err)
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if event.CreatedAt.IsZero() {
		t.Fatalf("status event at %d has no commit time", source)
	}
	b.snapshot.Revision, b.snapshot.Status = revision, status
	b.snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
		Value: status, IssueRevision: revision,
		Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + source, Sequence: source, At: event.CreatedAt, Actor: actor},
	}}
	row := shownUnder(writeChild, status, writeRoot, b.snapshot.Labeled)
	row.Project, row.LastSeq = "CAPTURE", revision
	b.issues[writeChild] = row
}

type childTodoStopBoundary struct {
	ID, Cursor, Stop, Generation, Readmitted int64
	HeldBy                                   string
	Notices                                  int
}

func recordChildTodoStopBoundaries(t *testing.T, pool *store.Pool, child string) {
	t.Helper()
	for _, statement := range []string{
		`create table child_todo_boundaries (
			id bigint generated always as identity, xid bigint primary key, cursor_seq bigint, stop_seq bigint,
			generation bigint, readmitted_seq bigint, held_by text)`,
		`create function capture_child_todo_boundary() returns trigger language plpgsql as $$
			begin
				insert into child_todo_boundaries (xid, cursor_seq, stop_seq, generation, readmitted_seq, held_by)
				select txid_current(), last_dispatch_seq, stop_seq, generation, readmitted_seq, stopped_by
				from issues where key = new.key
				on conflict (xid) do nothing;
				return null;
			end $$`,
		fmt.Sprintf(`create constraint trigger child_todo_boundary after insert or update on issues
			deferrable initially deferred for each row when (new.key = '%s')
			execute function capture_child_todo_boundary()`, child),
		`create table child_todo_notices (xid bigint not null)`,
		`create function capture_child_todo_notice() returns trigger language plpgsql as $$
			begin
				insert into child_todo_notices (xid) values (txid_current());
				return null;
			end $$`,
		fmt.Sprintf(`create trigger child_todo_notice after insert on outbox for each row
			when (new.issue = '%s' and new.kind = 'notice' and new.payload->>'kind' = 'child-status'
				and new.payload->>'role' = 'architect' and new.payload->>'reason' = '%s is todo; it runs again under %s')
			execute function capture_child_todo_notice()`, writeChild, writeChild, writeRoot),
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("install committed child boundary monitor: %v", err)
		}
	}
}

func readChildTodoStopBoundaries(t *testing.T, pool *store.Pool, after int64) []childTodoStopBoundary {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, cursor_seq, stop_seq, generation, readmitted_seq, held_by,
		(select count(*) from child_todo_notices n where n.xid = b.xid)
		from child_todo_boundaries b where id > $1 order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	boundaries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[childTodoStopBoundary])
	if err != nil {
		t.Fatal(err)
	}
	return boundaries
}

func childTodoNoticeCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from child_todo_notices`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func checkRetiredChildTodoNoticeObserver(t *testing.T, pool *store.Pool) {
	t.Helper()
	enqueue := func(reason string) {
		t.Helper()
		row, err := record.NewOutboxRow(writeChild, record.Notice{
			Kind: "child-status", Role: claim.RoleArchitect, Reason: reason,
		}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			return records.Enqueue(ctx, tx, row)
		})
	}
	before := childTodoNoticeCount(t, pool)
	enqueue(fmt.Sprintf("%s moved to Backlog under %s", writeChild, writeRoot))
	if got := childTodoNoticeCount(t, pool) - before; got != 0 {
		t.Fatalf("other child-status notice counted as the retired reentry notice: got %d new rows, want 0", got)
	}
	enqueue(fmt.Sprintf("%s is todo; it runs again under %s", writeChild, writeRoot))
	if got := childTodoNoticeCount(t, pool) - before; got != 1 {
		t.Fatalf("observer missed the retired reentry notice in the outbox: got %d new rows, want 1", got)
	}
}

func newInterruptedChildTodoRig(t *testing.T, person dispatch.Actor) (listedTodoRig, *childTodoStopOrderBoard) {
	t.Helper()
	r := newListedTodoRig(t, person, map[string]any{})
	base := r.w.dispatch.(*eventLogDispatch)
	base.issues = map[string]dispatch.Issue{}
	b := &childTodoStopOrderBoard{
		childTodoReadInterruption: &childTodoReadInterruption{eventLogDispatch: base, event: true},
		t:                         t, snapshot: r.todo,
	}
	r.w.dispatch = b
	r.queue.client = childTodoStopOrderSnapshots{TaskIssueClient: r.queue.client, board: b}
	recordChildTodoStopBoundaries(t, r.w.pool, writeChild)
	return r, b
}

func childTodoResumesAt(changes []childTodoStopBoundary, seq, generation int64) int {
	count := 0
	for _, c := range changes {
		if c.HeldBy == "" && c.Readmitted == seq && c.Generation == generation {
			count++
		}
	}
	return count
}

func TestDelayedChildTodoCannotResumeAfterCommittedAncestorStop(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"monitor_control", "delayed_todo"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			person := dispatch.Actor{Kind: "user", ID: "a-person"}
			r, b := newInterruptedChildTodoRig(t, person)

			var lastID int64
			checkpoint := func(label string) []childTodoStopBoundary {
				t.Helper()
				changes := readChildTodoStopBoundaries(t, r.w.pool, lastID)
				got := readIssue(t, r.w.pool, writeChild)
				if got == nil || got.Parent == nil || *got.Parent != writeRoot || got.Tree != writeRoot {
					t.Fatalf("%s: child ancestry changed: %+v", label, got)
				}
				t.Logf("BOUNDARY %s mirror=%d hold=%q stop=%d generation=%d readmitted=%d notices=%d transactions=%+v",
					label, got.LastDispatchSeq, got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq, childTodoNoticeCount(t, r.w.pool), changes)
				if len(changes) != 0 {
					lastID = changes[len(changes)-1].ID
				}
				return changes
			}
			deliver := func(hint intake.IssueHint) error {
				t.Helper()
				t.Logf("DELIVER kind=%s revision=%d event=%d", hint.Kind, hint.Revision, hint.Event)
				return r.queue.reconcile(t.Context(), hint)
			}
			checkedDelivery := func(hint intake.IssueHint) {
				t.Helper()
				if err := deliver(hint); err != nil {
					t.Fatalf("deliver %s at %d: %v", hint.Kind, hint.Revision, err)
				}
			}
			todo2 := nativeLifecycleHint(writeChild, 2)
			stop3 := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1003, Revision: 3}
			backlog4 := nativeLifecycleHint(writeChild, 4)
			todo5 := nativeLifecycleHint(writeChild, 5)
			initial := readIssue(t, r.w.pool, writeChild)
			if initial == nil || initial.LastDispatchSeq != 1 || initial.StopSeq != 1 ||
				initial.StoppedBy != writeRoot || initial.Generation != 1 || initial.ReadmittedSeq != 0 {
				t.Fatalf("fixture must start with child held at sequence 1: %+v", initial)
			}
			checkpoint("held at child revision 1")
			b.show(t, 2, 2, "todo", person)
			t.Log("COMMIT person Todo 2 in Dispatch fixture")
			var transient *dispatch.TransientError
			if err := deliver(todo2); !errors.As(err, &transient) || b.eventCalls.Load() != 1 {
				t.Fatalf("first delivery must fail at the exact read of Todo 2: reads=%d error=%v", b.eventCalls.Load(), err)
			}
			if changes := checkpoint("first Todo 2 exact read failed"); len(changes) != 0 || childTodoNoticeCount(t, r.w.pool) != 0 {
				t.Fatalf("failed exact read changed the child or queued work: %+v", changes)
			}

			stopEvent := issueEvent(writeChild, 3, intake.StopReachedEventType, person,
				map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
			b.logs[writeChild] = append(b.logs[writeChild], stopEvent)
			parent := shownUnder(writeRoot, "backlog", "", true)
			parent.Project, parent.LastSeq = "CAPTURE", 8
			b.issues[writeRoot] = parent
			b.show(t, 3, 2, "todo", person)
			t.Log("COMMIT ancestor Backlog 8 and its child stop notice 3 in Dispatch fixture; withhold live notice 3")
			checkpoint("stop committed in Dispatch before replay")

			if arm == "monitor_control" {
				t.Log("INJECT stale snapshot and history at revision 2 for the redelivery while stop 3 remains committed")
				committed := b.logs[writeChild]
				b.logs[writeChild] = committed[:len(committed)-1]
				before := parent
				before.Status, before.LastSeq = "in_progress", 7
				b.issues[writeRoot] = before
				b.show(t, 2, 2, "todo", person)
				checkedDelivery(todo2)
				b.logs[writeChild], b.issues[writeRoot] = committed, parent
				b.show(t, 3, 2, "todo", person)
			} else {
				checkedDelivery(todo2)
			}
			if arm == "monitor_control" && b.eventCalls.Load() != 2 {
				t.Fatalf("monitor control did not re-read the exact Todo: total exact reads=%d", b.eventCalls.Load())
			}
			window := checkpoint("after Todo 2 redelivery, before live stop notice 3")
			if notices := childTodoNoticeCount(t, r.w.pool); notices != 0 {
				t.Errorf("Todo 2 queued %d retired reentry notices", notices)
			}
			if arm == "monitor_control" {
				if childTodoResumesAt(window, 2, 2) != 1 {
					t.Fatalf("control must observe exactly one committed resume of Todo 2: transactions=%+v", window)
				}
			} else {
				applied, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{intake.DispatchEventID(stop3.Event)})
				if err != nil || !applied[intake.DispatchEventID(stop3.Event)] {
					t.Errorf("the retry must apply Stop 3 from history before its live delivery: applied=%v error=%v", applied, err)
				}
				if slices.ContainsFunc(window, func(c childTodoStopBoundary) bool {
					return c.HeldBy != writeRoot || c.Generation != 1 || c.Readmitted != 0
				}) {
					t.Errorf("OLD_TODO_RESUMED_AFTER_STOP: Todo 2 crossed a committed boundary after Stop 3: transactions=%+v", window)
				}
			}

			checkedDelivery(stop3)
			checkpoint("after live stop notice 3")
			held := readIssue(t, r.w.pool, writeChild)
			if held.StoppedBy != writeRoot || held.StopSeq != 3 {
				t.Fatalf("stop 3 must apply to its current descendant: stopped_by=%q stop_seq=%d", held.StoppedBy, held.StopSeq)
			}
			b.logs[writeChild] = append(b.logs[writeChild], nativeStatusMove(writeChild, 4, person, "backlog",
				map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}}))
			b.show(t, 4, 4, "backlog", person)
			checkedDelivery(backlog4)
			backlog := checkpoint("after person moves child to Backlog 4")
			if slices.ContainsFunc(backlog, func(c childTodoStopBoundary) bool {
				return c.HeldBy != writeRoot || c.Stop != 3 || c.Generation != int64(held.Generation) || c.Readmitted != held.ReadmittedSeq
			}) {
				t.Errorf("Backlog 4 changed the held generation: %+v", backlog)
			}
			b.logs[writeChild] = append(b.logs[writeChild], nativeStatusMove(writeChild, 5, person, "todo",
				map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}}))
			parent.Status, parent.LastSeq = "in_progress", 9
			b.issues[writeRoot] = parent
			b.show(t, 5, 5, "todo", person)
			checkedDelivery(todo5)
			after := checkpoint("after lawful Todo 5")
			if len(after) != 1 || childTodoResumesAt(after, 5, int64(held.Generation)+1) != 1 {
				t.Errorf("Todo 5 must commit one resume from generation %d: transactions=%+v", held.Generation, after)
			}
			afterReentry := childTodoNoticeCount(t, r.w.pool)
			if afterReentry != 0 {
				t.Errorf("Todo 5 queued %d retired reentry notices", afterReentry)
			}
			checkedDelivery(todo5)
			if duplicate := checkpoint("after duplicate Todo 5"); len(duplicate) != 0 || childTodoNoticeCount(t, r.w.pool) != afterReentry {
				t.Errorf("duplicate Todo 5 changed the child or queued work: %+v", duplicate)
			}
			final := readIssue(t, r.w.pool, writeChild)
			if final.StoppedBy != "" || final.StopSeq != 0 || final.Generation != held.Generation+1 ||
				final.ReadmittedSeq != 5 || final.LastDispatchSeq != 5 {
				t.Errorf("lawful Todo 5 did not leave one resumed generation: %+v", final)
			}
			if arm == "monitor_control" {
				checkRetiredChildTodoNoticeObserver(t, r.w.pool)
			}
		})
	}
}

func TestDelayedChildTodoRespectsLaterChildChanges(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	for _, tc := range []struct {
		name                  string
		later                 []json.RawMessage
		status                string
		revision, statusAt    int64
		labelRetained, resume bool
	}{
		{
			name: "backlog_then_in_progress",
			later: []json.RawMessage{
				nativeStatusMove(writeChild, 3, person, "backlog", map[string]any{"parent": writeRoot}),
				nativeStatusMove(writeChild, 4, person, "in_progress", map[string]any{"parent": writeRoot}),
			},
			status: "in_progress", revision: 4, statusAt: 4, labelRetained: true,
		},
		{
			name: "legion_label_removal",
			later: []json.RawMessage{
				nativeStatusMove(writeChild, 3, person, "todo", map[string]any{
					"parent": writeRoot, "labels": []string{}, "changed": []string{"labels"}, "legion_label_change": "removed",
				}),
			},
			status: "todo", revision: 3, statusAt: 2,
		},
		{
			name: "title_edit",
			later: []json.RawMessage{
				nativeStatusMove(writeChild, 3, person, "todo", map[string]any{
					"parent": writeRoot, "title": "New child title", "changed": []string{"title"},
				}),
			},
			status: "todo", revision: 3, statusAt: 2, labelRetained: true, resume: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, b := newInterruptedChildTodoRig(t, person)
			b.logs[writeChild][0] = nativeStatusMove(writeChild, 2, person, "todo",
				map[string]any{"parent": writeRoot, "labels": []string{dispatch.LegionLabel}})
			b.snapshot.Labeled = true
			b.show(t, 2, 2, "todo", person)
			todo := nativeLifecycleHint(writeChild, 2)
			var transient *dispatch.TransientError
			if err := r.queue.reconcile(t.Context(), todo); !errors.As(err, &transient) || b.eventCalls.Load() != 1 {
				t.Fatalf("first delivery must fail at the exact read of Todo 2: reads=%d error=%v", b.eventCalls.Load(), err)
			}
			if changes := readChildTodoStopBoundaries(t, r.w.pool, 0); len(changes) != 0 || childTodoNoticeCount(t, r.w.pool) != 0 {
				t.Fatalf("interrupted Todo changed the child or queued a notice: %+v", changes)
			}

			b.logs[writeChild] = append(b.logs[writeChild], tc.later...)
			b.snapshot.Labeled = tc.labelRetained
			b.show(t, tc.revision, tc.statusAt, tc.status, person)
			if err := r.queue.reconcile(t.Context(), todo); err != nil {
				t.Fatalf("retry Todo 2 after %s: %v", tc.name, err)
			}
			if b.eventCalls.Load() < 2 {
				t.Fatal("retry did not read the exact Todo event")
			}
			got := readIssue(t, r.w.pool, writeChild)
			if got == nil || got.Parent == nil || *got.Parent != writeRoot || got.Tree != writeRoot {
				t.Fatalf("retry changed child ancestry: %+v", got)
			}
			changes := readChildTodoStopBoundaries(t, r.w.pool, 0)
			if notices := childTodoNoticeCount(t, r.w.pool); notices != 0 {
				t.Errorf("retry after %s queued %d retired reentry notices", tc.name, notices)
			}
			if tc.resume {
				if childTodoResumesAt(changes, 2, 2) != 1 ||
					got.StoppedBy != "" || got.Generation != 2 || got.ReadmittedSeq != 2 {
					t.Fatalf("the title edit must leave the older Todo eligible for one resume: issue=%+v transactions=%+v", got, changes)
				}
				return
			}

			stopEvent := intake.DispatchEventID(1003)
			applied, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{stopEvent})
			if err != nil || !applied[stopEvent] {
				t.Errorf("retry must recover the child's stop at its own event: applied=%v error=%v", applied, err)
			}
			if slices.ContainsFunc(changes, func(c childTodoStopBoundary) bool {
				return c.HeldBy != writeRoot || c.Generation != 1 || c.Readmitted != 0
			}) || got.StoppedBy != writeRoot || got.Generation != 1 || got.ReadmittedSeq != 0 {
				t.Errorf("OLD_TODO_RESUMED_AFTER_CHILD_STOP: issue=%+v transactions=%+v", got, changes)
			}
		})
	}
}

func TestRecoveredChildReopenCannotResumeAfterCommittedAncestorStop(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	r := newListedTodoRig(t, person, map[string]any{})
	base := r.w.dispatch.(*eventLogDispatch)
	base.issues = map[string]dispatch.Issue{}
	board := &childTodoStopOrderBoard{
		childTodoReadInterruption: &childTodoReadInterruption{eventLogDispatch: base},
		t:                         t, snapshot: r.todo,
	}
	r.w.dispatch = board
	r.queue.client = childTodoStopOrderSnapshots{TaskIssueClient: r.queue.client, board: board}
	const resultID = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	board.logs[writeChild] = []json.RawMessage{
		issueEvent(writeChild, 2, "issue.closed", dispatch.Actor{Kind: "session", ID: "legion-daemon:CAPTURE"},
			map[string]any{"key": writeChild, "parent": writeRoot, "status": "done", "closed_at": closedAt,
				"close": map[string]any{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}}),
		issueEvent(writeChild, 3, "result.recorded", person,
			map[string]any{"check_issue": writeChild, "issue": writeChild, "verdict": "fail", "result_id": resultID,
				"check_block_id": "check", "commit_sha": "0123456789abcdef0123456789abcdef01234567"}),
		nativeStatusMove(writeChild, 4, person, "todo",
			map[string]any{"parent": writeRoot, "changed": []string{"status", "closed_at"}, "labels": []string{}}),
		issueEvent(writeChild, 5, intake.StopReachedEventType, person,
			map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"}),
	}
	board.show(t, 5, 4, "todo", person)
	recordChildTodoStopBoundaries(t, r.w.pool, writeChild)
	local := readIssue(t, r.w.pool, writeChild)
	if local == nil || local.StoppedBy != writeRoot || local.StopSeq != 1 || local.Generation != 1 {
		t.Fatalf("the fixture must start with an older hold: %+v", local)
	}
	reopen, err := intake.ReadTaskChildReopen(t.Context(), board.IssueEvent, board.EventsPage, board.snapshot, *local)
	if err != nil || reopen == nil || reopen.Hint.Revision != 4 || len(reopen.Failures) != 1 ||
		reopen.Failures[0].Result().ResultID != resultID {
		t.Fatalf("the snapshot and history must prove a real retained-result reopen: proof=%+v error=%v", reopen, err)
	}
	settled, err := r.w.recoverListedTaskChildTodo(t.Context(), r.w.taskSnapshotOnce(writeChild), intake.DispatchIssue{Key: writeChild, Parent: writeRoot, Seq: 5})
	if err != nil || settled {
		t.Errorf("listing recovered a Todo superseded by an ancestor Stop: settled=%t error=%v", settled, err)
	}
	commits := readChildTodoStopBoundaries(t, r.w.pool, 0)
	if len(commits) != 0 {
		t.Errorf("STALE_CHILD_REOPEN: the listing committed a state change from the superseded reopen: %+v", commits)
	}
	if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Reload: true}); err != nil {
		t.Fatal(err)
	}
	got := readIssue(t, r.w.pool, writeChild)
	if got == nil || got.StoppedBy != writeRoot || got.StopSeq != 5 || got.Generation != 1 || got.ReadmittedSeq != 0 {
		t.Errorf("the current workflow read must take Stop 5 without readmitting the child: %+v", got)
	}
}

func TestMissedBoundChildTodoWithoutAStopHold(t *testing.T) {
	ctx := t.Context()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	const result = "6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const check = "check"
	failedAt := time.Date(2026, 10, 23, 17, 0, 3, 0, time.UTC)
	closed := issueEvent(writeChild, 2, "issue.closed", dispatch.Actor{Kind: "session", ID: "legion-daemon:CAPTURE"},
		map[string]any{"key": writeChild, "parent": writeRoot, "status": "done", "closed_at": failedAt.Add(-time.Second),
			"close": map[string]any{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}})
	failure := issueEvent(writeChild, 3, "result.recorded", person,
		map[string]any{"check_issue": writeChild, "issue": writeChild, "verdict": "fail", "result_id": result,
			"check_block_id": check, "commit_sha": commit})
	todo := nativeStatusMove(writeChild, 4, person, "todo",
		map[string]any{"parent": writeRoot, "changed": []string{"status", "closed_at"}, "labels": []string{}})
	w, _, _ := writeBoard(t, "todo", 4, []json.RawMessage{closed, failure, todo}, nil)
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{
		Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Parent: &parent, Title: writeChild,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
	})
	snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo", Revision: 4,
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}
	queue, err := newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: snapshot},
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.ready, queue.lifecycleHandlers = ctx, make(chan struct{}), admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, ctx
	base := w.dispatch.(*eventLogDispatch)
	base.issues = map[string]dispatch.Issue{}
	board := &childTodoStopOrderBoard{
		childTodoReadInterruption: &childTodoReadInterruption{eventLogDispatch: base},
		t:                         t, snapshot: snapshot,
	}
	history := &unheldChildTodoHistory{childTodoStopOrderBoard: board}
	w.dispatch = history
	queue.client = childTodoStopOrderSnapshots{TaskIssueClient: queue.client, board: board}
	recordChildTodoStopBoundaries(t, w.pool, writeChild)
	before := readIssue(t, w.pool, writeChild)
	if before == nil || before.Parent == nil || *before.Parent != writeRoot || before.StoppedBy != "" || before.StopSeq != 0 ||
		before.Generation != 1 || before.LastDispatchSeq != 1 || childTodoNoticeCount(t, w.pool) != 0 {
		t.Fatalf("fixture did not start with a bound, unheld generation-1 child: %+v", before)
	}
	board.show(t, 4, 4, "todo", person)
	var transient *dispatch.TransientError
	if err := queue.reconcile(ctx, nativeLifecycleHint(writeChild, 4)); !errors.As(err, &transient) || history.exactReads != 1 {
		t.Fatalf("first exact read of Todo 4 did not fail once: reads=%d error=%v", history.exactReads, err)
	}
	before = readIssue(t, w.pool, writeChild)
	if before == nil || before.LastDispatchSeq != 1 || before.Generation != 1 || before.StoppedBy != "" ||
		len(readChildTodoStopBoundaries(t, w.pool, 0)) != 0 || childTodoNoticeCount(t, w.pool) != 0 {
		t.Fatalf("first exact-read failure changed the child before catch-up: %+v", before)
	}
	board.logs[writeChild] = append(board.logs[writeChild], nativeStatusMove(writeChild, 5, person, "in_progress",
		map[string]any{"parent": writeRoot, "labels": []string{}}))
	board.show(t, 5, 5, "in_progress", person)
	if err := queue.reconcile(ctx, nativeLifecycleHint(writeChild, 5)); err != nil {
		t.Fatalf("deliver only In Progress 5 with full earlier history: %v", err)
	}
	if !history.sawStoredTodo {
		t.Fatal("catch-up did not read Todo 4 from the child's stored-event history")
	}
	assertReentered := func() {
		t.Helper()
		got := readIssue(t, w.pool, writeChild)
		todoID := intake.DispatchEventID(1004)
		applied, err := intake.Applied(ctx, w.pool, "dispatch", []string{todoID})
		if err != nil {
			t.Fatal(err)
		}
		boundaries := readChildTodoStopBoundaries(t, w.pool, 0)
		notices := childTodoNoticeCount(t, w.pool)
		defects, err := store.ReadOnly(ctx, w.pool, "read the unheld child's carried failure", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
			return w.records.OpenDefects(ctx, tx, writeChild)
		})
		if err != nil {
			t.Fatal(err)
		}
		if !applied[todoID] || got == nil || got.Generation != 2 || got.ReadmittedSeq != 4 || got.StoppedBy != "" || notices != 0 ||
			childTodoResumesAt(boundaries, 4, 2) != 1 ||
			len(defects) != 1 || defects[0].Kind != record.DefectKindCheck || defects[0].Result != result || defects[0].Check != check ||
			defects[0].Head != commit || !defects[0].ReportedAt.Equal(failedAt) || defects[0].Generation != 1 || defects[0].CarriedBy != 2 {
			t.Fatalf("missed bound child Todo: applied=%v issue=%+v boundaries=%+v reentry notices=%d defects=%+v", applied, got, boundaries, notices, defects)
		}
	}
	assertReentered()
	for _, seq := range []int64{4, 5} {
		if err := queue.reconcile(ctx, nativeLifecycleHint(writeChild, seq)); err != nil {
			t.Fatalf("redeliver event %d: %v", seq, err)
		}
	}
	assertReentered()
}

type unheldChildTodoHistory struct {
	*childTodoStopOrderBoard
	exactReads    int
	sawStoredTodo bool
}

func (b *unheldChildTodoHistory) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.childTodoStopOrderBoard.EventsPage(ctx, key, after)
	if err == nil && key == writeChild && b.snapshot.Revision == 5 && !b.sawStoredTodo {
		_, b.sawStoredTodo, err = storedEvent(page.Events, key, 1004)
	}
	return page, err
}

func (b *unheldChildTodoHistory) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key == writeChild && id == 1004 {
		b.exactReads++
		if b.exactReads == 1 {
			return nil, false, &dispatch.TransientError{Err: errors.New("test interrupted the first read of Todo 4")}
		}
	}
	return b.childTodoStopOrderBoard.IssueEvent(ctx, key, id)
}
