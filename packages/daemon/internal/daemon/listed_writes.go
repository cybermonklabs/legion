package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) listedWriteLeftOut(key string, err error, reconcile, level bool) bool {
	if w.leftOutOfListing(key, err) {
		return true
	}
	var transient *dispatch.TransientError
	var answer *dispatch.Error
	if errors.As(err, &transient) || !errors.As(err, &answer) || answer.Status < http.StatusInternalServerError {
		return false
	}
	switch {
	case reconcile && level:
		w.log.Warn("workflow: the issue reconcile leaves out of admission a level issue whose Dispatch event log read Dispatch answered with a server error; it reads the issue again",
			"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	case reconcile:
		w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error; the issue reconcile reads it again",
			"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	default:
		w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error; the retry after the boot reads it again",
			"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	}
	return true
}

func canReadFold(recorded record.Issue, status string) bool {
	return status == record.DoneStatus && !claim.IsTreeRoot(recorded.Key, recorded.Tree)
}

type foldCloseReader interface {
	FoldCloseSequence(ctx context.Context, issue string) (sequence, revision int64, err error)
}

func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue) (*intake.StatusChange, error) {
	change, _, _, err := w.listedChange(ctx, recorded, listed, nil, false)
	return change, err
}

// listingWrite is the listing's listedWrite. A stopped issue's own unapplied todo in its event log
// applies first (applyStoppedTodo). It also names the sequence of the issue's move back to todo
// that a re-admission on the listing records (intake.DispatchIssue.TodoMoveSeq), or zero where the
// event log up to the listing shows no such move.
func (w *workflowRuntime) listingWrite(ctx context.Context, recorded *record.Issue, listed intake.DispatchIssue) (*intake.StatusChange, todoProof, error) {
	return w.listingProof(ctx, recorded, listed, nil)
}

type todoProof struct {
	move          int64
	label         int64
	refused       bool
	replay        []intake.IssueHint
	orderedReplay bool
}

func (w *workflowRuntime) listingProof(ctx context.Context, recorded *record.Issue, listed intake.DispatchIssue, replay taskSnapshotRead) (*intake.StatusChange, todoProof, error) {
	if unprovenTodoChild(*recorded, listed) || firstLabelOf(*recorded, listed) && staleTodoChild(*recorded, listed) {
		todo, err := w.unprovenTodoMove(ctx, *recorded, listed)
		return nil, todo, err
	}
	if !recorded.Behind(listed.Seq) {
		return nil, todoProof{}, nil
	}
	if change := w.listedRootTodoReceipt(ctx, *recorded, listed); change != nil {
		return change, todoProof{move: change.Seq}, nil
	}
	var events []json.RawMessage
	read := false
	if recorded.StoppedBy != "" {
		after, err := w.unappliedTodoFrom(ctx, *recorded)
		if err != nil {
			return nil, todoProof{}, err
		}
		if events, err = w.listedEvents(ctx, *recorded, after); err != nil {
			return nil, todoProof{}, err
		}
		if err := w.applyStoppedTodo(ctx, recorded, events, listed.Seq); err != nil {
			return nil, todoProof{}, err
		}
		if !recorded.Behind(listed.Seq) {
			return nil, todoProof{}, nil
		}
		events = slices.DeleteFunc(events, func(raw json.RawMessage) bool {
			change, err := intake.StatusChangeOf(raw)
			return err == nil && change.Seq <= recorded.LastDispatchSeq
		})
		read = true
	}
	change, events, read, err := w.listedChange(ctx, *recorded, listed, events, read)
	if err != nil || !listingReadmits(*recorded, listed) {
		return change, todoProof{}, err
	}
	if change == nil && (!read || recorded.DispatchStatus == "todo") {
		after := recorded.LastDispatchSeq
		if recorded.DispatchStatus == "todo" {
			after = 0
		}
		if events, err = w.listedEvents(ctx, *recorded, after); err != nil {
			return nil, todoProof{}, err
		}
	}
	if replay != nil && !w.taskIssues.statusReplayedThrough(recorded.Key, listed.Seq) {
		moves, err := intake.ListedTaskStatusReplay(events, recorded.Key, recorded.LastDispatchSeq, listed.Seq, listed.Parent != "")
		if err != nil {
			return nil, todoProof{}, err
		}
		if len(moves) > 0 {
			todo, err := w.listedTodoAfterParentStop(ctx, replay, *recorded, listed, change, events)
			if err != nil || todo.move != 0 {
				return change, todo, err
			}
			passes, err := w.listedTodoPassesOwnStop(ctx, *recorded, listed, events)
			if err != nil {
				return nil, todoProof{}, err
			}
			if !passes {
				return nil, todoProof{replay: moves, orderedReplay: true}, nil
			}
		}
	}
	todo, err := w.authorizedTodoMove(ctx, *recorded, events, listed.Seq)
	return change, todo, err
}

// Replaying the stop before the final todo can spend that todo while the closed root is held.
// When the listed todo supersedes that stop, admission must apply the move and its proof together.
func (w *workflowRuntime) listedTodoAfterParentStop(ctx context.Context, read taskSnapshotRead, recorded record.Issue, listed intake.DispatchIssue, change *intake.StatusChange, events []json.RawMessage) (todoProof, error) {
	if recorded.Phase != phase.Done || recorded.Status != record.DoneStatus ||
		!claim.IsTreeRoot(recorded.Key, recorded.Tree) || !claim.KeyOfProject(recorded.Project, listed.Parent) ||
		intake.ParentKey(recorded.Parent) != listed.Parent || listed.Status != "todo" || change == nil || change.Person() == "" {
		return todoProof{}, nil
	}
	passes, err := intake.ListedTodoPassesParentStop(events, recorded.Key, listed.Parent, recorded.LastDispatchSeq, change.Seq, listed.Seq)
	if err != nil || !passes {
		return todoProof{}, err
	}
	snapshot, err := read(ctx)
	if err != nil || snapshot.Issue != listed.Key || snapshot.Project != recorded.Project ||
		snapshot.Revision != listed.Seq || !snapshot.Open || !snapshot.Labeled ||
		snapshot.Status != "todo" || snapshot.Parent != nil {
		return todoProof{}, err
	}
	return w.authorizedTodoMove(ctx, recorded, events, listed.Seq)
}

func (w *workflowRuntime) listedRootTodoReceipt(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue) *intake.StatusChange {
	if w.taskIssues == nil || w.taskIssues.client == nil || recorded.Status != record.DoneStatus || recorded.ClosedOnChecksAt != nil ||
		listed.Parent != "" || !listingReadmits(recorded, listed) || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return nil
	}
	snapshot, err := w.taskIssues.workflowSnapshot(ctx, listed.Key)
	if err != nil || snapshot.Issue != listed.Key || snapshot.Project != recorded.Project ||
		snapshot.Revision != listed.Seq || snapshot.Status != "todo" || !snapshot.Open || !snapshot.Labeled {
		return nil
	}
	snapshot = workflowReadmissionForIssue(snapshot, &recorded)
	receipt := rootTodoAfterListedClose(snapshot, recorded)
	if receipt == nil {
		return nil
	}
	todo, err := readRootTodoReceipt(ctx, w.dispatch.IssueEvent, listed.Key, *receipt)
	if err != nil {
		return nil
	}
	return &intake.StatusChange{Seq: todo.Issue.Seq, Changed: true, Actor: dispatch.Actor{Kind: "user", ID: todo.Issue.DispatchUser()}}
}

func (w *workflowRuntime) authorizedTodoMove(ctx context.Context, recorded record.Issue, events []json.RawMessage, upTo int64) (todoProof, error) {
	moved, err := intake.NewestStatusChangeUpTo(events, upTo)
	if err != nil || moved == nil || moved.Status != "todo" {
		return todoProof{}, err
	}
	return w.todoMoveProof(ctx, recorded, events, moved.Seq, upTo)
}

func (w *workflowRuntime) todoMoveProof(ctx context.Context, recorded record.Issue, events []json.RawMessage, move, upTo int64) (todoProof, error) {
	outdates, err := w.todoOutdatesStops(recorded, events, move)
	if err != nil {
		return todoProof{}, err
	}
	if outdates {
		missed, err := w.missedStopBefore(recorded, events, move)
		if err != nil {
			return todoProof{}, err
		}
		outdates = !missed
	}
	if !outdates {
		w.log.Info("workflow: a listing re-admits no issue on a todo that cannot resume it past a stop sent before that todo; the stop applies on its own event",
			"issue", recorded.Key, "todo", move, "listed", upTo, "recorded", recorded.LastDispatchSeq)
		return todoProof{refused: true}, nil
	}
	replay, err := stopsAfterTodo(recorded, events, move, upTo)
	if err != nil || len(replay) > 0 || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return todoProof{move: move, replay: replay}, err
	}
	held, err := intake.TaskRootStartHeldBy(ctx, func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
		return eventsOfPageAfter(dispatch.EventPage{Events: events}, after)
	}, recorded.Key, move, upTo)
	if errors.Is(err, intake.ErrTaskLogUnusable) {
		return todoProof{move: move}, nil
	}
	if held != nil {
		replay = []intake.IssueHint{held.Event}
	}
	return todoProof{move: move, replay: replay}, err
}

func (w *workflowRuntime) missedStopBefore(recorded record.Issue, events []json.RawMessage, move int64) (bool, error) {
	if w.taskIssues == nil || !record.InWorkflow(recorded) || claim.IsTreeRoot(recorded.Key, recorded.Tree) || move <= recorded.LastDispatchSeq {
		return false, nil
	}
	return intake.StoppedBetween(events, recorded.LastDispatchSeq, move)
}

func stopsAfterTodo(recorded record.Issue, events []json.RawMessage, move, upTo int64) ([]intake.IssueHint, error) {
	var todo *intake.IssueHint
	var replay []intake.IssueHint
	for i, raw := range events {
		var head dispatch.Event
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, fmt.Errorf("read event %d of %d of %s for the stops after its todo at %d: %w", i+1, len(events), recorded.Key, move, err)
		}
		if head.Seq > upTo {
			break
		}
		switch {
		case head.Seq == move && move > recorded.LastDispatchSeq:
			todo = &intake.IssueHint{Issue: recorded.Key, Kind: head.Type, Event: head.ID, Revision: head.Seq, Lifecycle: true}
		case head.Type == intake.StopReachedEventType && head.Seq > max(move, recorded.LastDispatchSeq):
			replay = append(replay, intake.IssueHint{Issue: recorded.Key, Kind: head.Type, Event: head.ID, Revision: head.Seq})
		}
	}
	if len(replay) == 0 {
		return nil, nil
	}
	if move > recorded.LastDispatchSeq {
		if todo == nil {
			return nil, fmt.Errorf("the event log of %s up to %d holds stops after its todo at %d but not that todo", recorded.Key, upTo, move)
		}
		replay = append([]intake.IssueHint{*todo}, replay...)
	}
	return replay, nil
}

// todoOutdatesStops answers whether a re-admission at the issue's move back to todo at seq may
// outdate each stop notice (issue.stopped) in its event log after the record and below that move.
// The listing records that move as the re-admission's sequence (TodoMoveSeq, then ReadmittedSeq),
// and settleStopReached refuses a notice below it on the sequence alone. So the move must carry the
// authority the workflow asks of a todo that resumes a stopped issue (workflow.StoppedTodoEvent: a
// person's move, or the controller's move of a child), read from the stored event. The record has
// taken no stop (listingReadmits). A raw log entry names no asker, so the daemon's own todo a person
// asked for answers no here: the listing re-admits nothing and reads the issue again, and the stop
// and the todo each apply on their own events.
func (w *workflowRuntime) todoOutdatesStops(recorded record.Issue, events []json.RawMessage, seq int64) (bool, error) {
	var stoppedBy string
	var move *intake.DispatchIssue
	for i, raw := range events {
		var head dispatch.Event
		if err := json.Unmarshal(raw, &head); err != nil {
			return false, fmt.Errorf("read event %d of %d of %s for the stops before its todo at %d: %w", i+1, len(events), recorded.Key, seq, err)
		}
		if head.Seq <= recorded.LastDispatchSeq || head.Seq > seq {
			continue
		}
		if head.Seq == seq {
			entries, err := decodeEventLog(w.dispatchProject, recorded.Key, events[i:i+1])
			if err != nil {
				return false, err
			}
			move = entries[0].issue
			continue
		}
		if head.Type != intake.StopReachedEventType || stoppedBy != "" {
			continue
		}
		fact, _, err := intake.DecodeDispatchEvent(w.dispatchProject, recorded.Key, raw)
		if err != nil {
			return false, fmt.Errorf("decode the stop notice at %d of %s before its todo at %d: %w", head.Seq, recorded.Key, seq, err)
		}
		if stop, ok := fact.(intake.StopReached); ok && stop.By != "" {
			stoppedBy = stop.By
		}
	}
	if stoppedBy == "" {
		return true, nil
	}
	if move == nil {
		return false, nil
	}
	stopped := recorded
	stopped.StoppedBy = stoppedBy
	return workflow.StoppedTodoEvent(stopped, *move), nil
}

// unprovenTodoChild says a listing at todo shows a child the record holds at todo with no proven move
// (record.Issue.TodoMoveSeq 0), which a proven move would re-admit: a child left at done while its
// tree was not live, or one the listing newly shows handed to Legion.
func unprovenTodoChild(recorded record.Issue, listed intake.DispatchIssue) bool {
	return recorded.TodoMoveSeq == 0 && todoChildMayReadmit(recorded, listed)
}

func staleTodoChild(recorded record.Issue, listed intake.DispatchIssue) bool {
	return recorded.TodoMoveSeq > 0 && recorded.Behind(listed.Seq) && todoChildMayReadmit(recorded, listed)
}

func todoChildMayReadmit(recorded record.Issue, listed intake.DispatchIssue) bool {
	if listed.Status != "todo" || recorded.DispatchStatus != "todo" || recorded.Status != "todo" ||
		recorded.StoppedBy != "" || claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return false
	}
	return recorded.Phase == phase.Done || listed.HandedOver && !recorded.HandedOver
}

func (w *workflowRuntime) unprovenTodoMove(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue) (todoProof, error) {
	firstLabel := firstLabelOf(recorded, listed)
	if recorded.StrandedTodo() && !firstLabel {
		root, err := w.recordOf(ctx, recorded.Tree)
		if err != nil || root == nil || root.Readmittable() {
			return todoProof{}, err
		}
	}
	after := recorded.LastDispatchSeq
	if recorded.TodoMoveSeq == 0 || firstLabel {
		after = 0
	}
	events, err := w.listedEvents(ctx, recorded, after)
	if err != nil {
		return todoProof{}, err
	}
	var todo todoProof
	switch {
	case recorded.TodoMoveSeq > 0:
		todo, err = w.storedTodoMove(ctx, recorded, listed, events)
	case firstLabel:
		var move int64
		if move, err = intake.TodoPeriodOpenedUpTo(events, listed.Seq); err == nil && move > 0 {
			todo, err = w.todoMoveProof(ctx, recorded, events, move, listed.Seq)
		}
	default:
		todo, err = w.authorizedTodoMove(ctx, recorded, events, listed.Seq)
	}
	if err != nil || todo.move == 0 || !firstLabel {
		return todo, err
	}
	label, err := intake.LegionLabelAddedAfter(events, todo.move, listed.Seq)
	if err != nil || label == 0 {
		return todo, err
	}
	stopped, err := intake.StopNoticeBetween(events, todo.move, label)
	if stopped {
		todo.label = label
	}
	return todo, err
}

func firstLabelOf(recorded record.Issue, listed intake.DispatchIssue) bool {
	return listed.HandedOver && !recorded.HandedOver && !claim.IsTreeRoot(recorded.Key, recorded.Tree)
}

func (w *workflowRuntime) storedTodoMove(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue, events []json.RawMessage) (todoProof, error) {
	changed, err := intake.NewestStatusChange(events, listed.Seq)
	if err != nil {
		return todoProof{}, err
	}
	if changed == nil || changed.Seq <= recorded.LastDispatchSeq {
		replay, err := stopsAfterTodo(recorded, events, recorded.TodoMoveSeq, listed.Seq)
		return todoProof{move: recorded.TodoMoveSeq, replay: replay}, err
	}
	todo, err := w.authorizedTodoMove(ctx, recorded, events, listed.Seq)
	todo.refused = todo.refused || todo.move == 0
	return todo, err
}

func (w *workflowRuntime) untakenEvents(ctx context.Context, events []intake.IssueHint) ([]intake.IssueHint, error) {
	if len(events) == 0 {
		return nil, nil
	}
	ids := make([]string, len(events))
	for i, event := range events {
		ids[i] = intake.DispatchEventID(event.Event)
	}
	taken, err := store.ReadOnly(ctx, w.pool, "read the events of a held child the issue worker took", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select event_id from processed_events where source = 'dispatch' and event_id = any($1)`, ids)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(events, func(event intake.IssueHint) bool {
		return slices.Contains(taken, intake.DispatchEventID(event.Event))
	}), nil
}

type listedReplay struct {
	events  []intake.IssueHint
	listed  intake.IssueHint
	ordered bool
}

func (w *workflowRuntime) replayListedEvents(ctx context.Context, events []intake.IssueHint, listed intake.IssueHint, ordered bool) {
	if w.taskIssues == nil {
		return
	}
	w.log.Info("workflow: a listing leaves the issue's history to the issue worker, which applies each event at its own sequence",
		"issue", listed.Issue, "listed", listed.Revision, "events", len(events))
	if ordered {
		w.taskIssues.startListedStatusReplay(ctx, listedReplay{events: events, listed: listed, ordered: true})
		return
	}
	w.offerListedEvents(ctx, events, listed, func(rest []intake.IssueHint) { w.taskIssues.deferReplay(rest, listed) })
}

func (w *workflowRuntime) offerListedEvents(ctx context.Context, events []intake.IssueHint, listed intake.IssueHint, retry func([]intake.IssueHint)) {
	queue := w.taskIssues
	var offer func(int)
	offer = func(i int) {
		applied := func(err error) {
			switch {
			case err != nil:
				if w.life == nil || w.life.Err() == nil {
					w.log.Warn("could not replay an event a listing left to the issue worker",
						"issue", events[i].Issue, "event", events[i].Event, "seq", events[i].Revision, "error", err)
					retry(events[i:])
				}
			case i+1 < len(events):
				offer(i + 1)
			}
		}
		if !queue.offer(ctx, events[i], applied) && ctx.Err() == nil {
			w.log.Warn("could not schedule the replay of an event a listing left to the issue worker; it is offered again as that event",
				"issue", events[i].Issue, "event", events[i].Event, "seq", events[i].Revision)
			retry(events[i:])
		}
	}
	offer(0)
}

func (w *workflowRuntime) listingPassesOwnStop(ctx context.Context, recorded record.Issue, upTo int64) ([]intake.IssueHint, error) {
	if recorded.StoppedBy != "" || recorded.Parent == nil || recorded.ReadmittedSeq <= 0 || recorded.ReadmittedSeq >= upTo {
		return nil, nil
	}
	log, err := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.ReadmittedSeq)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after its readmission at %d for a stop notice the listing would pass: %w", recorded.Key, recorded.ReadmittedSeq, err)
	}
	entries, err := decodeEventLog(w.dispatchProject, recorded.Key, log)
	if err != nil {
		return nil, err
	}
	var events []intake.IssueHint
	for i, entry := range entries {
		if entry.seq > upTo {
			break
		}
		if entry.seq <= recorded.ReadmittedSeq {
			continue
		}
		notice, err := ownStopNotice(log[i])
		if err != nil {
			return nil, err
		}
		if notice {
			events = append(events, intake.IssueHint{Issue: recorded.Key, Kind: intake.StopReachedEventType, Event: entry.id, Revision: entry.seq})
		}
	}
	return w.untakenEvents(ctx, events)
}

type eventPageRead = func(context.Context, string, int64) (dispatch.EventPage, error)

func (w *workflowRuntime) rootLogReadOnce(recorded *record.Issue) eventPageRead {
	if recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return w.dispatch.EventsPage
	}
	from := rootLogUnread(*recorded)
	var first *dispatch.EventPage
	return func(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
		if after >= from {
			if first == nil {
				page, err := w.dispatch.EventsPage(ctx, key, from)
				if err != nil {
					return dispatch.EventPage{}, err
				}
				first = &page
			}
			if !first.More || after < first.Last {
				return eventsOfPageAfter(*first, after)
			}
		}
		return w.dispatch.EventsPage(ctx, key, after)
	}
}

func rootLogUnread(recorded record.Issue) int64 {
	if recorded.Parent != nil && recorded.ReadmittedSeq > 0 {
		return min(recorded.LastDispatchSeq, recorded.ReadmittedSeq)
	}
	return recorded.LastDispatchSeq
}

func eventsOfPageAfter(page dispatch.EventPage, after int64) (dispatch.EventPage, error) {
	for i, raw := range page.Events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, fmt.Errorf("read the sequence of an event after %d: %w", after, err)
		}
		if event.Seq > after {
			return dispatch.EventPage{Events: page.Events[i:], Last: page.Last, More: page.More}, nil
		}
	}
	return dispatch.EventPage{Last: max(page.Last, after), More: page.More}, nil
}

// takenPastGap returns those of a root's missed events that the issue worker can take where the log lacks an event before
// them. After a stop from above it leaves out a todo of the daemon that does not pass the gap, and reports false where
// such a todo comes last: the listing then decides as if no stop came.
func (w *workflowRuntime) takenPastGap(ctx context.Context, read eventPageRead, root record.Issue, missed []intake.TaskMissedEvent) ([]intake.TaskMissedEvent, bool, error) {
	var events []intake.TaskMissedEvent
	fromAbove, ownTodo := false, false
	for _, event := range missed {
		life, passes := event.Lifecycle, false
		if life != nil {
			var err error
			if passes, err = w.todoPassesGap(ctx, read, root, rootLogUnread(root), life.Change, life.Issue); err != nil {
				return nil, false, err
			}
		}
		switch {
		case life == nil:
			fromAbove, ownTodo = true, false
		case life.Change.Parked, life.Change.RemovedLabel, passes:
			fromAbove, ownTodo = false, false
		case fromAbove:
			ownTodo = ownTodo || life.Change.OwnTodo
			continue
		}
		events = append(events, event)
	}
	return events, !ownTodo, nil
}

func (w *workflowRuntime) listingPassesStopOfRoot(ctx context.Context, read eventPageRead, recorded record.Issue, listed intake.DispatchIssue) ([]intake.IssueHint, error) {
	linked := recorded.Parent != nil && recorded.ReadmittedSeq > 0
	atTodo := listed.Status == "todo" && recorded.Phase != phase.Done
	if recorded.StoppedBy != "" || !linked && !atTodo {
		return nil, nil
	}
	missed, _, unread := intake.ReadTaskMissedStops(ctx, read, recorded.Key, rootLogUnread(recorded), listed.Seq, intake.IssueHint{})
	if unread != nil {
		unread = fmt.Errorf("read the event log of the root %s after %d for a stop the listing would pass: %w", recorded.Key, rootLogUnread(recorded), unread)
		if !atTodo || !linkedRootPastLog(&recorded, unread) {
			return nil, unread
		}
		var err error
		if missed, _, err = missedBehindGap(ctx, read, recorded.Key, rootLogUnread(recorded), listed.Seq, intake.IssueHint{}); err != nil {
			return nil, err
		}
		var takes bool
		if missed, takes, err = w.takenPastGap(ctx, read, recorded, missed); err != nil {
			return nil, err
		}
		if !takes {
			return nil, unread
		}
	}
	if atTodo {
		reaches, err := w.ownStopReachesBeneath(ctx, recorded, listed, missed)
		if err != nil {
			return nil, err
		}
		if reaches {
			return nil, unread
		}
	}
	var events []intake.IssueHint
	for _, event := range missed {
		if notice := event.Notice; notice != nil {
			if notice.Fact.Seq > recorded.ReadmittedSeq {
				events = append(events, intake.IssueHint{Issue: recorded.Key, Kind: intake.StopReachedEventType, Event: notice.Event, Revision: notice.Fact.Seq})
			}
			continue
		}
		life := event.Lifecycle
		if life.Change.SessionResume && !listed.TaskBound {
			continue
		}
		if atTodo && life.Hint.Revision > recorded.LastDispatchSeq && (life.Change.Parked || life.Change.RemovedLabel || len(events) > 0) {
			events = append(events, life.Hint)
		}
	}
	passed, err := w.untakenEvents(ctx, events)
	if err == nil && len(passed) == 0 {
		return nil, unread
	}
	return passed, err
}

func (w *workflowRuntime) ownStopReachesBeneath(ctx context.Context, root record.Issue, listed intake.DispatchIssue, missed []intake.TaskMissedEvent) (bool, error) {
	own := false
	for _, event := range missed {
		if notice := event.Notice; notice != nil {
			if notice.Fact.Seq > root.ReadmittedSeq {
				return false, nil
			}
			continue
		}
		life := event.Lifecycle
		if life.Hint.Revision > root.LastDispatchSeq && (life.Change.Parked || life.Change.RemovedLabel) && (!life.Change.SessionResume || listed.TaskBound) {
			own = true
		}
	}
	if !own {
		return false, nil
	}
	beneath, err := store.ReadOnly(ctx, w.pool, "read the issues recorded beneath a root whose listed todo follows a stop", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return recordedBeneath(ctx, tx, w.dispatchProject, root.Key)
	})
	return len(beneath) > 0, err
}

func (w *workflowRuntime) listedTodoPassesOwnStop(ctx context.Context, root record.Issue, listed intake.DispatchIssue, events []json.RawMessage) (bool, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return false, nil
	}
	missed, _, err := intake.ReadTaskMissedStops(ctx, func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
		return eventsOfPageAfter(dispatch.EventPage{Events: events}, after)
	}, root.Key, root.LastDispatchSeq, listed.Seq, intake.IssueHint{})
	if err != nil {
		return false, err
	}
	return w.ownStopReachesBeneath(ctx, root, listed, missed)
}

func (w *workflowRuntime) missedStopReachesBeneath(ctx context.Context, read eventPageRead, root record.Issue, listed intake.DispatchIssue) (bool, error) {
	if listed.Parent == "" {
		return false, nil
	}
	missed, _, err := intake.ReadTaskMissedStops(ctx, read, root.Key, root.LastDispatchSeq, listed.Seq, intake.IssueHint{})
	if err != nil {
		return false, err
	}
	return w.ownStopReachesBeneath(ctx, root, listed, missed)
}

func listingReadmits(recorded record.Issue, listed intake.DispatchIssue) bool {
	if listed.Status != "todo" || recorded.StoppedBy != "" || !recorded.Behind(listed.Seq) {
		return false
	}
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		// A native verifying root that admission re-admits on its listing (the eligibility
		// admission reads, with the history read the task admission attached) re-admits too, so its
		// listing must prove the move as well. So must the listing of a root parked at its check,
		// whose run a person's todo resumes. A running root outside verification re-admits on
		// no listing, so its listing is not held for a move it does not need.
		return listed.HandedOver && (recorded.Readmittable() || record.VerificationParked(recorded) ||
			admit.NativeOrdinaryRootAdmission(recorded, listed))
	}
	return recorded.Status != "todo" && !workflow.RunsNextChange(recorded)
}

func (w *workflowRuntime) listedChange(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue, events []json.RawMessage, read bool) (*intake.StatusChange, []json.RawMessage, bool, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, events, read, nil
	}
	fold := canReadFold(recorded, listed.Status)
	if !record.InWorkflow(recorded) && workflow.ParkCarried(recorded, listed) && !record.VerificationParked(recorded) {
		if !read {
			var err error
			if events, err = w.listedEvents(ctx, recorded, recorded.LastDispatchSeq); err != nil {
				return nil, nil, false, err
			}
			read = true
		}
		park, _, err := intake.NewestParkUpTo(events, recorded.DispatchStatus, listed.Seq)
		if err != nil || park != nil {
			return park, events, read, err
		}
	}
	if !record.InWorkflow(recorded) && !fold {
		closing, err := w.closeRequestPending(ctx, recorded)
		if err != nil {
			return nil, nil, false, err
		}
		// A child whose close the record took (ClosedOnChecksAt), or whose close request still
		// waits for Dispatch, can list at the status the record already holds after a person's
		// round trip away from that status and back: only its endpoint is in the listing, and its
		// away leg is in Dispatch's history alone. Comparing the two statuses cannot see that
		// move, so such a child reads its event log anyway: the actor of the newest change there
		// is the only thing that separates a person's round trip from the daemon's own echo.
		if listed.Status == recorded.Status && recorded.ClosedOnChecksAt == nil && !closing {
			return nil, events, read, nil
		}
		if !record.ClosedByItsRecord(recorded) && !record.VerificationParked(recorded) && !closing {
			return nil, events, read, nil
		}
	}
	if fold && recorded.Phase == phase.Done &&
		recorded.Status == record.DoneStatus && !record.OnNextChange(recorded) {
		// Dispatch can reopen and fold a locally settled child between listings.
		if reader, ok := w.dispatch.(foldCloseReader); ok {
			seq, revision, err := reader.FoldCloseSequence(ctx, recorded.Key)
			if err != nil && !dispatch.Missing(err) {
				return nil, nil, false, fmt.Errorf("read the close receipt of %s from Dispatch: %w", recorded.Key, err)
			}
			if err == nil && revision >= listed.Seq {
				if seq <= recorded.LastDispatchSeq || seq > listed.Seq {
					return nil, events, read, nil
				}
				return &intake.StatusChange{Seq: seq, Changed: true, FoldedCloseSeq: seq}, events, read, nil
			}
		}
	}
	if !read {
		var err error
		if events, err = w.listedEvents(ctx, recorded, recorded.LastDispatchSeq); err != nil {
			return nil, nil, false, err
		}
		read = true
	}
	if !intake.TaskIssueParked(listed.Status) || !record.InWorkflow(recorded) {
		change, err := intake.NewestStatusChange(events, listed.Seq)
		return change, events, read, err
	}
	park, _, err := intake.NewestParkUpTo(events, recorded.DispatchStatus, listed.Seq)
	if err != nil || park != nil || !intake.TaskIssueParked(recorded.DispatchStatus) {
		return park, events, read, err
	}
	log, err := w.listedEvents(ctx, recorded, 0)
	if err != nil {
		return nil, nil, false, err
	}
	park, _, err = intake.NewestParkUpTo(log, "", listed.Seq)
	return park, events, read, err
}

func (w *workflowRuntime) applyStoppedTodo(ctx context.Context, recorded *record.Issue, events []json.RawMessage, upTo int64) error {
	for i, raw := range events {
		var head dispatch.Event
		if json.Unmarshal(raw, &head) == nil && head.Seq > upTo {
			events = events[:i]
			break
		}
	}
	entries, err := decodeEventLog(w.dispatchProject, recorded.Key, events)
	if err != nil {
		return err
	}
	for i, entry := range entries {
		if entry.issue == nil {
			continue
		}
		own, err := w.sessionOwnTodo(ctx, *recorded, *entry.issue, entry.seq)
		if err != nil {
			return err
		}
		if own != "" && parkLeftBehind(entries[i+1:]) {
			// The listing applies only the newest status after this todo, so a replayed todo would lose
			// a park between them that a later move leaves behind, and the child would work though the
			// delivered events hold it at that park. The listing ends the session's stop and takes those
			// parks in their movers' names instead, without starting work.
			if err := w.holdLeftParks(ctx, recorded, own, entry.seq, events[i+1:], entries[i+1:]); err != nil {
				return err
			}
			continue
		}
		if own == "" && !workflow.StoppedTodoEvent(*recorded, *entry.issue) {
			continue
		}
		prepared, err := w.prepareIssueOn(ctx, *entry.issue, recorded, true)
		if err != nil {
			return fmt.Errorf("prepare the todo %d of the stopped %s: %w", entry.seq, recorded.Key, err)
		}
		handlers := w.handlers
		if own != "" {
			// A session's todo clears only that session's own stop of the child, and only one older
			// than the todo: the same custody write as the issue worker's for the delivered event
			// (applyTaskLifecycle), in the same transaction and before the handlers.
			key, seq := recorded.Key, entry.seq
			handlers = append([]intake.Handler{taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
				if err := store.LockAdmission(ctx, tx); err != nil {
					return err
				}
				_, err := w.records.ResumeOwnStop(ctx, tx, key, own, seq)
				return err
			})}, w.handlers...)
		}
		var later *intake.RetryLater
		if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(entry.id), prepared, handlers...); errors.As(err, &later) {
			w.log.Info("workflow: the todo of a stopped listed issue waits for its own status write to settle; its event applies when it arrives",
				"issue", recorded.Key, "seq", entry.seq, "error", err)
			return nil
		} else if err != nil {
			return fmt.Errorf("apply the todo %d of the stopped %s: %w", entry.seq, recorded.Key, err)
		}
		fresh, err := w.recordOf(ctx, recorded.Key)
		if err != nil {
			return err
		}
		if fresh != nil {
			*recorded = *fresh
		}
		w.log.Info("workflow: the listing applied the todo of a stopped issue from its Dispatch event log",
			"issue", recorded.Key, "seq", entry.seq, "event", entry.id, "stopped_by", recorded.StoppedBy)
		return nil
	}
	return nil
}

// sessionOwnTodo names the session whose move of the child recorded to todo, at seq, clears that
// session's own stop of the child: the child holds itself in the session's name, at a stop older
// than the move (record.ResumeOwnStop, which the issue worker's custody write runs for the delivered
// event). A listing that missed that todo replays it, so the session's stop does not outlive it and
// stand in the way of a later park and its own todo. It is empty for any other fact.
func (w *workflowRuntime) sessionOwnTodo(ctx context.Context, recorded record.Issue, fact intake.DispatchIssue, seq int64) (string, error) {
	actor := sessionTodoActor(recorded, fact, seq)
	if actor == "" {
		return "", nil
	}
	held, err := w.ownStopActor(ctx, recorded.Key)
	if err != nil || held != actor {
		return "", err
	}
	return actor, nil
}

// sessionTodoActor is the stop actor of a session whose own move of the issue recorded to todo, at
// seq, may clear that session's own stop of it: a child of a tree, or a root that a task binds, since
// the issue worker resumes only an issue bound to a task of its parent's plan
// (sessionResumesOwnStop), held by itself at a stop older than the move. It is empty for any other
// fact, a person's or the controller's move included.
func sessionTodoActor(recorded record.Issue, fact intake.DispatchIssue, seq int64) string {
	bound := recorded.Parent != nil
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		bound = fact.TaskBound
	}
	if !bound || recorded.StoppedBy != recorded.Key || recorded.StopSeq >= seq {
		return ""
	}
	return sessionTodoMover(fact)
}

// sessionTodoMover is the stop actor of the session that moved fact to todo; it is empty for any
// other fact, a person's, the controller's or the daemon's move included.
func sessionTodoMover(fact intake.DispatchIssue) string {
	if fact.Status != "todo" || !fact.StatusChanged || fact.Observed || fact.DaemonActor ||
		fact.ActorSession == "" || fact.PersonActor != "" || fact.ControllerStatusMove || fact.StatusRole == claim.RoleController {
		return ""
	}
	return record.StopActorOf("session", fact.ActorSession, false)
}

// ownStopActor reads who made the stop that holds key, where key's own stop holds it.
func (w *workflowRuntime) ownStopActor(ctx context.Context, key string) (string, error) {
	return store.ReadOnly(ctx, w.pool, "read the stop a listed session's todo may clear", func(ctx context.Context, tx pgx.Tx) (string, error) {
		by, actor, err := w.records.IssueStop(ctx, tx, key)
		if by != key {
			actor = ""
		}
		return actor, err
	})
}

// parkLeftBehind reports whether entries, the issue's events after a move to todo up to its listing,
// hold a park that a later status move leaves: the listing would apply only that later status.
func parkLeftBehind(entries []eventLogEntry) bool {
	parked, newest := false, ""
	for _, entry := range entries {
		if entry.issue == nil || !entry.issue.StatusChanged {
			continue
		}
		newest = entry.issue.Status
		parked = parked || intake.TaskIssueParked(newest)
	}
	return parked && !intake.TaskIssueParked(newest)
}

// holdLeftParks takes the parks after a session's own todo of recorded at todo onto its stop, as the
// delivered events give them: the todo ends that session's own stop (record.ResumeOwnStop), and each
// park after it stops the child in its mover's name by the custody write the issue worker makes for
// it (applyTaskLifecycle). It stops at a todo that clears the stop those parks leave, and at a
// person's or the controller's todo: the listing applies that todo at its own event. The writes share
// one transaction, so the child is never unheld and starts no work between them.
func (w *workflowRuntime) holdLeftParks(ctx context.Context, recorded *record.Issue, own string, todo int64, events []json.RawMessage, entries []eventLogEntry) error {
	type park struct {
		actor string
		seq   int64
	}
	var parks []park
	held := "" // the actor of the stop the events leave after the session's todo
scan:
	for j, entry := range entries {
		switch {
		case entry.issue == nil || !entry.issue.StatusChanged:
			continue
		case entry.issue.Status == "todo":
			if mover := sessionTodoMover(*entry.issue); mover == "" || mover == held {
				break scan
			}
			continue
		case !intake.TaskIssueParked(entry.issue.Status):
			continue
		}
		var head struct {
			Type string `json:"type"`
		}
		raw := events[j]
		if err := json.Unmarshal(raw, &head); err != nil {
			return fmt.Errorf("read the park %d of %s: %w", entry.seq, recorded.Key, err)
		}
		change, _, err := intake.ReadTaskIssueLifecycle(ctx, func(context.Context, string, int64) (json.RawMessage, bool, error) { return raw, true, nil },
			intake.IssueHint{Issue: recorded.Key, Kind: head.Type, Event: entry.id, Revision: entry.seq, Lifecycle: true})
		if err != nil {
			return fmt.Errorf("decode the park %d of %s: %w", entry.seq, recorded.Key, err)
		}
		if !change.Parked {
			continue
		}
		parks = append(parks, park{actor: change.Actor, seq: entry.seq})
		// As record.MarkStoppedBy: a stop by anyone else takes a session's name off the stop.
		switch {
		case held == "":
			held = change.Actor
		case record.SessionStop(held) && held != change.Actor && record.SessionStop(change.Actor):
			held = record.StopActorDispatch
		case record.SessionStop(held) && held != change.Actor:
			held = change.Actor
		}
	}
	if len(parks) == 0 {
		return nil
	}
	key := recorded.Key
	if err := store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := w.records.ResumeOwnStop(ctx, tx, key, own, todo); err != nil {
			return err
		}
		for _, p := range parks {
			if _, err := w.records.MarkStoppedBy(ctx, tx, []string{key}, key, p.actor); err != nil {
				return err
			}
			if _, err := w.records.HoldStopSeq(ctx, tx, key, key, p.seq); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("hold %s at the parks after a session's todo: %w", key, err)
	}
	fresh, err := w.recordOf(ctx, key)
	if err != nil {
		return err
	}
	if fresh != nil {
		*recorded = *fresh
	}
	w.log.Info("workflow: the listing took the parks after a session's todo of a stopped issue onto its stop, as the delivered events hold it",
		"issue", key, "todo", todo, "stop_seq", recorded.StopSeq, "stop_actor_was", own)
	return nil
}

func (w *workflowRuntime) listedEvents(ctx context.Context, recorded record.Issue, after int64) ([]json.RawMessage, error) {
	events, err := w.dispatch.EventsAfter(ctx, recorded.Key, after)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after %d from Dispatch for the write of the status its listing shows: %w",
			recorded.Key, after, err)
	}
	return events, nil
}

func (w *workflowRuntime) unappliedTodoFrom(ctx context.Context, recorded record.Issue) (int64, error) {
	if recorded.DispatchStatus != "todo" || recorded.LastDispatchSeq <= 0 {
		return recorded.LastDispatchSeq, nil
	}
	var applied int64
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		applied, err = w.records.DispatchIssueApplied(ctx, tx, recorded.Key)
		return err
	}); err != nil {
		return 0, fmt.Errorf("read the last Dispatch event of %s its handlers applied: %w", recorded.Key, err)
	}
	if applied < recorded.LastDispatchSeq {
		return recorded.LastDispatchSeq - 1, nil
	}
	return recorded.LastDispatchSeq, nil
}

// closeRequestPending states a record that finished its work while Dispatch has not closed it yet:
// it stands at phase done with neither done committed nor Dispatch's verified close taken, and its
// close request of this generation still waits in the outbox. That retained request stands in for
// the mark of a taken close, which no writer stamps before Dispatch's close arrives.
func (w *workflowRuntime) closeRequestPending(ctx context.Context, recorded record.Issue) (bool, error) {
	if recorded.Phase != phase.Done || recorded.Status == record.DoneStatus || recorded.ClosedOnChecksAt != nil {
		return false, nil
	}
	return store.ReadOnly(ctx, w.pool, "read the queued close request of "+recorded.Key, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return w.records.CloseRequestQueued(ctx, tx, recorded.Key, recorded.Generation)
	})
}

type listedWriteOwed struct {
	seq        int64
	inWorkflow bool
}

func (w *workflowRuntime) oweListedWrites(owed map[string]listedWriteOwed) {
	w.listedWritesMu.Lock()
	defer w.listedWritesMu.Unlock()
	w.listedWritesOwed = owed
	w.flowReasonVersion.Add(1)
}

func (w *workflowRuntime) owesListedWrites() bool {
	w.listedWritesMu.Lock()
	defer w.listedWritesMu.Unlock()
	return len(w.listedWritesOwed) != 0
}

func (w *workflowRuntime) retryListedWritesOnce(ctx context.Context) {
	w.listedWritesMu.Lock()
	owed := w.listedWritesOwed
	w.listedWritesMu.Unlock()
	if len(owed) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(owed))
	issues, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	var leftOut map[string]listedWriteOwed
	if err == nil {
		attempt, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		defer cancel()
		_, leftOut, err = w.reconcileListing(attempt, issues, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
			left, in := owed[summary.Key]
			return in && retryTakesLeftOut(left, records[summary.Key])
		}, false, nil)
	}
	if err != nil {
		w.log.Warn("workflow: the retry after the boot read none of the issues a listing left out of admission; it reads them again",
			"issues", keys, "error", err)
		return
	}
	w.oweListedWrites(leftOut)
	w.log.Info("workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again",
		"issues", keys, "leftOut", slices.Sorted(maps.Keys(leftOut)))
}

// retryTakesLeftOut states the issue the retry after the boot takes through admission again: the
// record is behind the sequence the listing showed, and either the listing owed it no reading of
// the workflow, or the record is in the workflow, or the record has finished with the issue.
// record.ClosedByItsRecord carries that last reading, the one record.ChildOpen reads, because a
// recorded status of done no longer says on its own that the daemon finished: a close on the
// issue's checks leaves the status the issue ended in until Dispatch's close arrives.
func retryTakesLeftOut(owed listedWriteOwed, recorded *record.Issue) bool {
	return recorded != nil && recorded.Behind(owed.seq) &&
		(!owed.inWorkflow || record.InWorkflow(*recorded) || record.ClosedByItsRecord(*recorded))
}
