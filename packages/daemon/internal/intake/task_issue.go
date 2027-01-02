package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// IssueHint names an issue to read again and what asked for the read. Revision is the least revision
// that the read must show, and 0 where none is known: the seq of a task dependency wake is no
// revision of Issue. HoldsStart marks the event for which the start of a root's architect was refused.
type IssueHint struct {
	Issue         string
	Revision      int64
	Event         int64
	Kind          string
	Reload        bool
	Labelled      bool
	Lifecycle     bool
	Priority      bool
	ParentChanged bool
	HoldsStart    bool
}

type taskRootReopen struct {
	issue    string
	revision int64
}

type taskRootReopenKey struct{}

// WithTaskRootReopen attaches the authorized event after the closed issue's failed results have been kept.
func WithTaskRootReopen(ctx context.Context, issue string, revision int64) context.Context {
	return context.WithValue(ctx, taskRootReopenKey{}, taskRootReopen{issue: issue, revision: revision})
}

// TaskRootReopened reports whether this fact is the prepared event of the authorized reopen.
func TaskRootReopened(ctx context.Context, issue string, revision int64) bool {
	reopen, ok := ctx.Value(taskRootReopenKey{}).(taskRootReopen)
	return ok && revision > 0 && reopen.issue == issue && reopen.revision == revision
}

type heldCloseKey struct{}

type heldClose struct {
	issue    string
	revision int64
}

// WithHeldCloseJudged marks the agent's close of issue at revision as one applied again because Dispatch
// shows a delivery the first judgment of that close lacked.
func WithHeldCloseJudged(ctx context.Context, issue string, revision int64) context.Context {
	return context.WithValue(ctx, heldCloseKey{}, heldClose{issue: issue, revision: revision})
}

// HeldCloseJudged reports whether this fact is the agent's close of issue at revision applied again by
// WithHeldCloseJudged.
func HeldCloseJudged(ctx context.Context, issue string, revision int64) bool {
	held, ok := ctx.Value(heldCloseKey{}).(heldClose)
	return ok && revision > 0 && held.issue == issue && held.revision == revision
}

type TaskIssueLifecycle struct {
	ParentChanged bool
	RemovedLabel  bool
	Parked        bool
	Resumed       bool
	Reopened      bool
	OwnTodo       bool
	ParentParked  bool
	Actor         string
	SessionResume bool
}

// Stops reports whether this change stops work at the status and label the handler sees.
func (change TaskIssueLifecycle) Stops(status string, labeled bool) bool {
	return change.RemovedLabel && !labeled || change.Parked && TaskIssueParked(status)
}

type taskLifecyclePayload struct {
	Key               string   `json:"key"`
	Status            string   `json:"status"`
	Changed           []string `json:"changed"`
	StatusRole        string   `json:"status_role"`
	LegionLabelChange string   `json:"legion_label_change"`
	Labels            []string `json:"labels"`
	StatusRights      *bool    `json:"status_rights"`
}

func taskLifecyclePayloadOf(event dispatchEvent) (taskLifecyclePayload, error) {
	var payload taskLifecyclePayload
	err := json.Unmarshal(event.Payload, &payload)
	return payload, err
}

func (p taskLifecyclePayload) labelsTriageIssue() bool {
	return p.Status == "triage" && slices.Contains(p.Changed, "labels") && dispatch.CarriesLegionLabel(p.Labels)
}

// TaskIssueParked reports whether status is one of the parked statuses, backlog, icebox and triage:
// Dispatch's stop rule reads a move into one of them from a status outside them as a park
// (api/core issue_stop_fanout.go stopCauseOf).
func TaskIssueParked(status string) bool {
	return dispatch.Parked(status) || status == "triage"
}

func (p taskLifecyclePayload) canChangeWork() bool {
	return p.LegionLabelChange == "removed" || p.explicitStop() ||
		statusChanged("issue.updated", p.Changed) && (TaskIssueParked(p.Status) || p.Status == "todo")
}

func (p taskLifecyclePayload) explicitStop() bool {
	return explicitStop("issue.updated", p.Changed, p.Status, p.StatusRights, p.LegionLabelChange)
}

func explicitStop(eventType string, changed []string, status string, rights *bool, labelChange string) bool {
	return eventType == "issue.updated" && labelChange != "removed" && !statusChanged(eventType, changed) && status == "backlog" &&
		rights != nil && *rights
}

func (p taskLifecyclePayload) changesPriority() bool {
	return slices.ContainsFunc(p.Changed, func(field string) bool {
		return field == "priority" || field == "resolved_priority" || field == "priority_from"
	})
}

// ListedTaskStatusReplay returns a complete history with multiple status moves, or a move after
// label removal, when the worker can take a stop or a todo in it. An incomplete replay can write
// an earlier todo before finding the gap, leaving later stops unable to pass that gap. In that
// case the listing decides the todo.
func ListedTaskStatusReplay(events []json.RawMessage, issue string, after, through int64, child bool) ([]IssueHint, error) {
	var hints []IssueHint
	var moves int
	var removedLabel, movedAfterRemoval, workerDecides bool
	last, complete := after, true
	for _, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, fmt.Errorf("decode the listed status history of %s: %w", issue, err)
		}
		if event.Seq > through {
			break
		}
		if event.Seq <= after {
			continue
		}
		complete = complete && event.Seq == last+1
		last = event.Seq
		switch event.Type {
		case StopReachedEventType:
			workerDecides = true
			hints = append(hints, IssueHint{Issue: event.IssueKey, Event: event.ID, Revision: event.Seq, Kind: event.Type})
		case "issue.updated", "issue.closed":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return nil, fmt.Errorf("decode the listed status event of %s at revision %d: %w", issue, event.Seq, err)
			}
			moved := statusChanged(event.Type, payload.Changed)
			if moved {
				moves++
				movedAfterRemoval = movedAfterRemoval || removedLabel
			}
			removesLabel := payload.LegionLabelChange == "removed"
			removedLabel = removedLabel || removesLabel
			hint := taskStatusIssueHint(event, payload)
			if moved || removesLabel || hint.ParentChanged {
				hints = append(hints, hint)
			}
			if hint.Lifecycle && !workerDecides {
				change, fact, err := decodeTaskIssueLifecycle(event)
				if err != nil {
					return nil, err
				}
				// A daemon-authored todo can resume a stop only after the worker has a stop
				// to clear and the stored write identifies a person. A stop already selects replay.
				workerDecides = change.Parked || change.RemovedLabel || change.Resumed || fact.ChildSessionTodo(child)
			}
		}
	}
	if moves < 2 && !movedAfterRemoval {
		return nil, nil
	}
	for _, hint := range hints {
		if hint.Issue != issue || hint.Event <= 0 || hint.Revision <= after {
			return nil, fmt.Errorf("the listed status history of %s does not name a stored event at revision %d", issue, hint.Revision)
		}
		after = hint.Revision
	}
	if !workerDecides || !complete || last != through {
		return nil, nil
	}
	return hints, nil
}

// ListedTodoPassesParentStop checks that a linked root's final todo follows its parent's stop.
// The earlier reopen and progress establish the superseded turn. Later lifecycle changes still
// require ordered replay.
func ListedTodoPassesParentStop(events []json.RawMessage, issue, parent string, after, todo, through int64) (bool, error) {
	var reopened, stopped, progressed, foundTodo bool
	next := after + 1
	for _, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return false, err
		}
		if event.Seq <= after {
			continue
		}
		if event.Seq > through {
			break
		}
		if event.ID <= 0 || event.IssueKey != issue || event.Seq != next {
			return false, nil
		}
		next++
		switch event.Type {
		case StopReachedEventType:
			notice, err := decodeStopReached(event)
			if err != nil {
				return false, fmt.Errorf("decode the stop of %s at revision %d: %w", issue, event.Seq, err)
			}
			if event.Seq >= todo || notice.(StopReached).By != parent || !reopened || stopped {
				return false, nil
			}
			stopped = true
		case "issue.closed":
			return false, nil
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return false, err
			}
			if payload.LegionLabelChange != "" || slices.Contains(payload.Changed, "parent") || payload.explicitStop() {
				return false, nil
			}
			if !statusChanged(event.Type, payload.Changed) {
				continue
			}
			if event.Seq == todo && payload.Status == "todo" && personOf(event.Actor.Actor) != "" {
				foundTodo = true
				continue
			}
			if event.Seq >= todo {
				return false, nil
			}
			switch payload.Status {
			case "todo":
				if reopened || personOf(event.Actor.Actor) == "" || !slices.Contains(payload.Changed, "closed_at") {
					return false, nil
				}
				reopened = true
			case "in_progress":
				if !reopened {
					return false, nil
				}
				progressed = true
			default:
				return false, nil
			}
		case "comment.created":
		default:
			if event.Seq > todo {
				return false, nil
			}
		}
	}
	return next-1 == through && reopened && stopped && progressed && foundTodo, nil
}

// ChildSessionTodo reports a child's own move to todo by a session other than the daemon.
// A binding in the current workflow or a parent in the event identifies the child.
func (i DispatchIssue) ChildSessionTodo(bound bool) bool {
	return (bound || i.Parent != "") && i.ActorSession != "" && i.StatusChanged && i.Status == "todo"
}

func taskStatusIssueHint(event dispatchEvent, payload taskLifecyclePayload) IssueHint {
	hint := IssueHint{Issue: event.IssueKey, Event: event.ID, Revision: event.Seq, Kind: event.Type,
		ParentChanged: slices.Contains(payload.Changed, "parent")}
	if event.Type == "issue.updated" {
		hint.Labelled = payload.labelsTriageIssue()
		hint.Lifecycle = payload.canChangeWork()
		hint.Priority = payload.changesPriority()
	}
	return hint
}

type taskIssueEventReader func(context.Context, string, int64) (json.RawMessage, bool, error)

func (hint IssueHint) namesEvent(event dispatchEvent) bool {
	return hint.Issue == event.IssueKey && hint.Event == event.ID && hint.Revision == event.Seq && hint.Kind == event.Type
}

func readTaskIssueEvent(ctx context.Context, read taskIssueEventReader, hint IssueHint) (dispatchEvent, bool, error) {
	raw, found, err := read(ctx, hint.Issue, hint.Event)
	if err != nil || !found {
		return dispatchEvent{}, found, err
	}
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return dispatchEvent{}, false, fmt.Errorf("decode Dispatch event %d: %w", hint.Event, err)
	}
	if !hint.namesEvent(event) {
		return dispatchEvent{}, false, fmt.Errorf("Dispatch event %d does not match the notification for %s at revision %d", hint.Event, hint.Issue, hint.Revision)
	}
	return event, true, nil
}

// DispatchEventNotStoredError reports a required event that Dispatch does not store. The intake
// drops a notification only when that event matches the notification and the worker had no other
// failure.
type DispatchEventNotStoredError struct {
	Issue    string
	Event    int64
	Revision int64
}

func (e *DispatchEventNotStoredError) Error() string {
	return fmt.Sprintf("Dispatch stores no event %d for %s (notified at revision %d)", e.Event, e.Issue, e.Revision)
}

// DispatchEventUnconfirmedError reports a workflow read that has yet to reach the notification's
// revision. When this is the worker's only failure and the notification is old enough, intake
// checks the event by ID and drops the notification if Dispatch does not store it.
type DispatchEventUnconfirmedError struct {
	Issue    string
	Event    int64
	Revision int64
	Err      error
}

func (e *DispatchEventUnconfirmedError) Error() string { return e.Err.Error() }

func (e *DispatchEventUnconfirmedError) Unwrap() error { return e.Err }

const unconfirmedNotificationAge = 10 * time.Second

// ReadTaskIssueFact reads an actionable event by its stored identity before applying it.
func ReadTaskIssueFact(ctx context.Context, read taskIssueEventReader, hint IssueHint) (Fact, error) {
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision}
	}
	return taskCloseFactOf(event)
}

// ReadTaskStopReached reads the stop notice by the event identity in the notification.
// It returns found=false and no error when Dispatch does not store the event.
func ReadTaskStopReached(ctx context.Context, read taskIssueEventReader, hint IssueHint) (StopReached, bool, error) {
	if hint.Kind != StopReachedEventType {
		return StopReached{}, false, fmt.Errorf("the notification of %s at revision %d is %s, not %s", hint.Issue, hint.Revision, hint.Kind, StopReachedEventType)
	}
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil || !found {
		return StopReached{}, false, err
	}
	fact, err := decodeStopReached(event)
	if err != nil {
		return StopReached{}, false, fmt.Errorf("decode the stop of %s at revision %d: %w", hint.Issue, hint.Revision, err)
	}
	return fact.(StopReached), true, nil
}

func taskCloseFactOf(event dispatchEvent) (Fact, error) {
	var unread []string
	fact, err := decodeDispatchEvent(event, &unread)
	if result, ok := fact.(DispatchResultChanged); ok {
		result.RecordedAt = event.CreatedAt
		result.Retracted = event.Type == "result.retracted"
		fact = result
	}
	return fact, err
}

// TaskChildClose proves a result belongs to the currently observed verified close of a bound child.
type TaskChildClose struct {
	result     DispatchResultChanged
	project    string
	parent     string
	tree       string
	generation uint64
	through    int64
}

// ReadTaskChildClose checks the stored event behind the workflow's current closed status.
func ReadTaskChildClose(ctx context.Context, read taskIssueEventReader, snapshot dispatch.WorkflowSnapshot, local record.Issue,
	result DispatchResultChanged,
) (*TaskChildClose, error) {
	parent := snapshot.Parent
	if snapshot.Issue != result.Key || snapshot.Open || snapshot.Status != record.DoneStatus || parent == nil ||
		parent.TaskKey == "" || parent.Issue == result.Key || !claim.KeyOfProject(snapshot.Project, parent.Issue) ||
		snapshot.People == nil || !result.RecordsOwnCheck() ||
		result.Verdict != "fail" || result.Check == "" || uuid.Validate(result.ResultID) != nil || !commitid.Valid(result.Commit) ||
		result.RecordedAt.IsZero() || result.Seq > snapshot.Revision {
		return nil, nil
	}
	status := snapshot.People.Status
	source := status.Changed
	if status.Value != record.DoneStatus || status.IssueRevision != snapshot.Revision || source == nil ||
		source.EventID <= 0 || source.Sequence <= 0 || source.Sequence >= result.Seq {
		return nil, nil
	}
	close := &TaskChildClose{result: result, project: snapshot.Project, parent: parent.Issue, tree: local.Tree,
		generation: local.Generation, through: snapshot.Revision}
	if !close.Matches(local, result) {
		return nil, nil
	}
	observed, err := ReadVerifiedTaskChildClosure(ctx, read, snapshot)
	if err != nil || observed.Event == 0 {
		return nil, err
	}
	closed := observed.Fact.(DispatchIssue)
	if result.RecordedAt.Before(*closed.VerifiedCloseAt) {
		return nil, nil
	}
	return close, nil
}

// ReadVerifiedTaskChildClosure verifies the event that established the current child status.
func ReadVerifiedTaskChildClosure(ctx context.Context, read taskIssueEventReader, snapshot dispatch.WorkflowSnapshot) (TaskCloseObservation, error) {
	observed, err := ReadTaskChildClosure(ctx, read, snapshot)
	if err != nil || observed.Event == 0 || observed.Fact.(DispatchIssue).VerifiedCloseAt == nil {
		return TaskCloseObservation{}, err
	}
	return observed, nil
}

// ReadTaskChildClosure reads the close that established the current child status, also one that nothing verified.
func ReadTaskChildClosure(ctx context.Context, read taskIssueEventReader, snapshot dispatch.WorkflowSnapshot) (TaskCloseObservation, error) {
	parent := snapshot.Parent
	if snapshot.Open || snapshot.Status != record.DoneStatus || parent == nil || parent.TaskKey == "" ||
		parent.Issue == snapshot.Issue || !claim.KeyOfProject(snapshot.Project, parent.Issue) || snapshot.People == nil {
		return TaskCloseObservation{}, nil
	}
	status := snapshot.People.Status
	source := status.Changed
	if status.Value != record.DoneStatus || status.IssueRevision != snapshot.Revision || source == nil ||
		source.EventID <= 0 || source.Sequence <= 0 || source.Sequence > snapshot.Revision {
		return TaskCloseObservation{}, nil
	}
	raw, found, err := read(ctx, snapshot.Issue, source.EventID)
	if err != nil {
		return TaskCloseObservation{}, err
	}
	if !found {
		return TaskCloseObservation{}, &DispatchEventNotStoredError{Issue: snapshot.Issue, Event: source.EventID, Revision: source.Sequence}
	}
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return TaskCloseObservation{}, fmt.Errorf("decode Dispatch status event %d: %w", source.EventID, err)
	}
	if event.ID != source.EventID || event.IssueKey != snapshot.Issue || event.Seq != source.Sequence {
		return TaskCloseObservation{}, fmt.Errorf("Dispatch status event %d does not match the current workflow of %s", source.EventID, snapshot.Issue)
	}
	if event.Type != "issue.closed" || event.Actor.Kind == "" || event.Actor.ID == "" ||
		event.Actor.Kind != source.Actor.Kind || event.Actor.ID != source.Actor.ID || !event.CreatedAt.Equal(source.At) {
		return TaskCloseObservation{}, nil
	}
	fact, err := taskCloseFactOf(event)
	if err != nil {
		return TaskCloseObservation{}, err
	}
	closed, ok := fact.(DispatchIssue)
	if !ok || closed.Parent != parent.Issue {
		return TaskCloseObservation{}, nil
	}
	return TaskCloseObservation{Event: event.ID, Fact: closed}, nil
}

// Matches checks that the proof still names this result and this local child.
func (close *TaskChildClose) Matches(issue record.Issue, result DispatchResultChanged) bool {
	return close.result == result && issue.Key == result.Key && issue.Project == close.project &&
		issue.Parent != nil && *issue.Parent == close.parent && issue.Tree != "" && !claim.IsTreeRoot(issue.Key, issue.Tree) &&
		issue.Tree == close.tree && issue.Generation == close.generation && issue.LastDispatchSeq <= close.through
}

// ReadRetraction checks for the exact result's withdrawal through the same workflow revision.
func (close *TaskChildClose) ReadRetraction(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error)) (TaskCloseObservation, error) {
	return readTaskResultRetraction(ctx, read, close.result, close.through, true)
}

// TaskChildReopen holds the current authorized todo and its preceding verified closed period.
type TaskChildReopen struct {
	Hint        IssueHint
	Issue       DispatchIssue
	Change      TaskIssueLifecycle
	Failures    []TaskChildClose
	Retractions []DispatchResultChanged
	project     string
	tree        string
	generation  uint64
	through     int64
}

type taskChildReopenKey struct{}

// WithTaskChildReopen carries the verified period into the authorized todo's transaction.
func WithTaskChildReopen(ctx context.Context, reopen *TaskChildReopen) context.Context {
	return context.WithValue(ctx, taskChildReopenKey{}, reopen)
}

// TaskChildReopenOf returns the proof only for its stored todo fact.
func TaskChildReopenOf(ctx context.Context, issue DispatchIssue) *TaskChildReopen {
	reopen, _ := ctx.Value(taskChildReopenKey{}).(*TaskChildReopen)
	if reopen == nil || reopen.Issue.Key != issue.Key || reopen.Issue.Seq != issue.Seq ||
		reopen.Issue.Parent != issue.Parent || issue.Status != "todo" {
		return nil
	}
	return reopen
}

// Matches fences the proof to the local child read before Dispatch history.
func (reopen *TaskChildReopen) Matches(issue record.Issue) bool {
	return issue.Key == reopen.Issue.Key && issue.Project == reopen.project && issue.Tree == reopen.tree &&
		issue.Generation == reopen.generation && issue.Parent != nil && *issue.Parent == reopen.Issue.Parent &&
		issue.LastDispatchSeq < reopen.Hint.Revision
}

// Result returns the exact stored failure that the close proof authorizes.
func (close TaskChildClose) Result() DispatchResultChanged { return close.result }

// ReadTaskChildReopen binds the latest authorized todo to the current selected parent task and stored close.
func ReadTaskChildReopen(ctx context.Context, read taskIssueEventReader, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	snapshot dispatch.WorkflowSnapshot, local record.Issue,
) (*TaskChildReopen, error) {
	todo, err := ReadTaskChildTodoSource(ctx, read, snapshot, local)
	if err != nil || todo == nil {
		return nil, err
	}
	return ReadMissedTaskChildReopen(ctx, pages, snapshot, local, *todo)
}

// ReadTaskChildTodoSource checks the stored event behind a bound child's current Todo.
func ReadTaskChildTodoSource(ctx context.Context, read taskIssueEventReader, snapshot dispatch.WorkflowSnapshot, local record.Issue) (*TaskStopEvent, error) {
	if !snapshot.Open || snapshot.Status != "todo" || snapshot.People == nil || !boundTaskChild(snapshot, local) {
		return nil, nil
	}
	status := snapshot.People.Status
	source := status.Changed
	if status.Value != "todo" || status.IssueRevision != snapshot.Revision || source == nil || source.EventID <= 0 ||
		source.Sequence <= local.LastDispatchSeq || source.Sequence > snapshot.Revision {
		return nil, nil
	}
	raw, found, err := read(ctx, local.Key, source.EventID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &DispatchEventNotStoredError{Issue: local.Key, Event: source.EventID, Revision: source.Sequence}
	}
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return nil, err
	}
	if event.ID != source.EventID || event.IssueKey != local.Key || event.Seq != source.Sequence ||
		event.Actor.Kind != source.Actor.Kind || event.Actor.ID != source.Actor.ID || !event.CreatedAt.Equal(source.At) {
		return nil, fmt.Errorf("Dispatch todo event %d does not match the current workflow of %s", source.EventID, local.Key)
	}
	if event.Type != "issue.updated" {
		return nil, nil
	}
	change, fact, err := decodeTaskIssueLifecycle(event)
	if err != nil {
		return nil, err
	}
	return &TaskStopEvent{Hint: IssueHint{Issue: fact.Key, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: true},
		Issue: fact, Change: change}, nil
}

func boundTaskChild(snapshot dispatch.WorkflowSnapshot, local record.Issue) bool {
	parent := snapshot.Parent
	return parent != nil && parent.TaskKey != "" &&
		parent.Issue != local.Key && claim.KeyOfProject(snapshot.Project, parent.Issue) &&
		local.Key == snapshot.Issue && local.Project == snapshot.Project && local.Parent != nil && *local.Parent == parent.Issue &&
		local.Tree != "" && !claim.IsTreeRoot(local.Key, local.Tree)
}

// ReadMissedTaskChildReopen recovers the closed period of a stored Todo while its parent still owns
// the child. The current status can have moved on since Todo.
func ReadMissedTaskChildReopen(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	snapshot dispatch.WorkflowSnapshot, local record.Issue, todo TaskStopEvent,
) (*TaskChildReopen, error) {
	if !snapshot.Open || !todo.Change.Reopened || todo.Change.ParentChanged || !boundTaskChild(snapshot, local) ||
		todo.Issue.Parent != snapshot.Parent.Issue || todo.Hint.Revision <= local.LastDispatchSeq || todo.Hint.Revision > snapshot.Revision {
		return nil, nil
	}
	recovered := &TaskChildReopen{Hint: todo.Hint, Issue: todo.Issue, Change: todo.Change,
		project: local.Project, tree: local.Tree, generation: local.Generation, through: snapshot.Revision}
	after := local.LastDispatchSeq
	if local.Status == record.DoneStatus {
		after = max(0, after-1)
	}
	boundary, err := recovered.readClosedPeriod(ctx, pages, after)
	if err == nil && !boundary && after > 0 {
		_, err = recovered.readClosedPeriod(ctx, pages, 0)
	}
	if err != nil || len(recovered.Failures) == 0 && len(recovered.Retractions) == 0 {
		return nil, err
	}
	return recovered, nil
}

func (reopen *TaskChildReopen) readClosedPeriod(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	after int64,
) (bool, error) {
	var closedAt *time.Time
	var boundary bool
	err := walkTaskIssueRange(ctx, pages, reopen.Issue.Key, after, reopen.through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed", "issue.updated", "issue.reopened":
			if event.Seq == reopen.Hint.Revision {
				if event.ID != reopen.Hint.Event || event.Type != reopen.Hint.Kind {
					return fmt.Errorf("Dispatch history of %s does not contain its stored reopen", reopen.Issue.Key)
				}
				return nil
			}
			switch event.Type {
			case "issue.closed":
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return err
				}
				close := fact.(DispatchIssue)
				boundary, closedAt = true, nil
				reopen.Failures, reopen.Retractions = nil, nil
				if event.Seq < reopen.Hint.Revision && close.Parent == reopen.Issue.Parent && event.Actor.Kind != "" && event.Actor.ID != "" {
					closedAt = close.VerifiedCloseAt
				}
			case "issue.reopened":
				boundary, closedAt = true, nil
				reopen.Failures, reopen.Retractions = nil, nil
			case "issue.updated":
				payload, err := taskLifecyclePayloadOf(event)
				if err != nil {
					return err
				}
				statusMoved := statusChanged(event.Type, payload.Changed)
				beforeReopen := event.Seq < reopen.Hint.Revision
				if slices.Contains(payload.Changed, "parent") || slices.Contains(payload.Changed, "closed_at") ||
					statusMoved && (beforeReopen && payload.Status != record.DoneStatus || !beforeReopen && payload.Status == "todo") {
					boundary, closedAt = true, nil
					reopen.Failures, reopen.Retractions = nil, nil
				}
			}
		case "result.recorded", "result.retracted":
			if closedAt == nil {
				return nil
			}
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			result := fact.(DispatchResultChanged)
			if !result.RecordsOwnCheck() || result.Check == "" || uuid.Validate(result.ResultID) != nil ||
				!commitid.Valid(result.Commit) || result.RecordedAt.Before(*closedAt) {
				return nil
			}
			if result.Retracted {
				if slices.ContainsFunc(reopen.Failures, func(failure TaskChildClose) bool { return retractsCheckResult(result, failure.result) }) {
					reopen.Retractions = append(reopen.Retractions, result)
					reopen.Failures = slices.DeleteFunc(reopen.Failures, func(failure TaskChildClose) bool {
						return retractsCheckResult(result, failure.result)
					})
				}
			} else if result.Verdict == "fail" && event.Seq < reopen.Hint.Revision {
				reopen.Failures = append(reopen.Failures, TaskChildClose{result: result, project: reopen.project,
					parent: reopen.Issue.Parent, tree: reopen.tree, generation: reopen.generation, through: reopen.through})
			}
		}
		return nil
	})
	return boundary, err
}

// TaskChildFold describes the one admission, if any, owed after a verified close.
type TaskChildFold struct {
	Reopen           TaskChildReopen
	Close            TaskCloseObservation
	Stops            []TaskMissedEvent
	EarlierStops     []TaskMissedEvent
	CheckEvents      []int64
	Terminal         bool
	OwnershipChanged bool
}

// TaskReadmissionFact returns the optional close and readmission evidence at the workflow revision.
func TaskReadmissionFact(snapshot dispatch.WorkflowSnapshot) *report.TaskReadmission {
	if snapshot.Lifecycle == nil {
		return nil
	}
	return snapshot.Lifecycle.Readmission
}

// ReadTaskReadmissionReceipts verifies the exact events named by the snapshot.
func ReadTaskReadmissionReceipts(ctx context.Context, read taskIssueEventReader, snapshot dispatch.WorkflowSnapshot) (TaskCloseObservation, TaskReopenRecovery, error) {
	fact := TaskReadmissionFact(snapshot)
	if fact == nil || fact.Close == nil {
		return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("missing verified close receipt for %s", snapshot.Issue)
	}
	hintOf := func(receipt report.TaskLifecycleEventRef, kind string) IssueHint {
		return IssueHint{Issue: snapshot.Issue, Event: receipt.ID, Revision: receipt.Seq, Kind: kind, Lifecycle: kind == "issue.updated" || kind == "issue.closed"}
	}
	readReceipt := func(receipt report.TaskLifecycleEventRef, kind string) (TaskCloseObservation, error) {
		if receipt.Seq <= 0 || receipt.Seq > snapshot.Revision || receipt.ID <= 0 {
			return TaskCloseObservation{}, fmt.Errorf("invalid %s receipt for %s at revision %d", kind, snapshot.Issue, receipt.Seq)
		}
		actual, err := ReadTaskIssueFact(ctx, read, hintOf(receipt, kind))
		return TaskCloseObservation{Event: receipt.ID, Fact: actual}, err
	}
	close, err := readReceipt(*fact.Close, "issue.closed")
	if err != nil {
		return TaskCloseObservation{}, TaskReopenRecovery{}, err
	}
	closeIssue, ok := close.Fact.(DispatchIssue)
	if !ok || closeIssue.VerifiedCloseAt == nil {
		return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("Dispatch event %d does not prove a verified close of %s", close.Event, snapshot.Issue)
	}
	recovered := TaskReopenRecovery{CloseRevision: closeIssue.Seq, ClosedAt: *closeIssue.VerifiedCloseAt}
	if fact.Todo == nil || fact.CloseClear == nil {
		return close, recovered, nil
	}
	recovered.Reopen = hintOf(*fact.CloseClear, "issue.updated")
	recovered.Hint = hintOf(*fact.Todo, "issue.updated")
	if closeIssue.Seq >= recovered.Reopen.Revision || recovered.Reopen.Revision > recovered.Hint.Revision ||
		recovered.Hint.Revision > snapshot.Revision || recovered.Reopen.Event <= 0 || recovered.Hint.Event <= 0 {
		return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("invalid verified close and Todo boundary for %s", snapshot.Issue)
	}
	clear, found, err := readTaskIssueEvent(ctx, read, recovered.Reopen)
	if err != nil {
		return TaskCloseObservation{}, TaskReopenRecovery{}, err
	}
	if !found {
		return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("Dispatch event %d does not prove the clearing of the close of %s", recovered.Reopen.Event, snapshot.Issue)
	}
	payload, err := taskLifecyclePayloadOf(clear)
	if err != nil {
		return TaskCloseObservation{}, TaskReopenRecovery{}, err
	}
	if !slices.Contains(payload.Changed, "closed_at") || !slices.Contains(payload.Changed, "status") ||
		!(personOf(clear.Actor.Actor) != "" || payload.StatusRole == "controller") ||
		(payload.Status != "todo" && !(fact.CloseWasRoot && TaskIssueParked(payload.Status))) {
		return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("Dispatch event %d does not authorize clearing the close of %s", recovered.Reopen.Event, snapshot.Issue)
	}
	if recovered.Reopen.Event == recovered.Hint.Event {
		recovered.Change, recovered.Issue, err = decodeTaskIssueLifecycle(clear)
	} else {
		recovered.Change, recovered.Issue, err = ReadTaskIssueChange(ctx, read, recovered.Hint)
	}
	if err != nil {
		return TaskCloseObservation{}, TaskReopenRecovery{}, err
	}
	if !recovered.Change.Resumed || recovered.Change.ParentChanged || recovered.Issue.Parent != closeIssue.Parent || recovered.Issue.Status != "todo" {
		return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("Dispatch event %d does not prove the authorized Todo of %s", recovered.Hint.Event, snapshot.Issue)
	}
	if closeIssue.Parent != "" && fact.ParentChangeSeq > closeIssue.Seq {
		return close, recovered, nil
	}
	for _, receipt := range fact.Failures {
		failed, err := readReceipt(receipt, "result.recorded")
		if err != nil {
			return TaskCloseObservation{}, TaskReopenRecovery{}, err
		}
		result, ok := failed.Fact.(DispatchResultChanged)
		if !ok || result.ResultID == "" || result.Check == "" || result.RecordedAt.IsZero() || result.Verdict != "fail" ||
			receipt.Seq <= closeIssue.Seq || receipt.Seq >= recovered.Reopen.Revision {
			return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("Dispatch event %d does not prove a failure in the closed period of %s", receipt.ID, snapshot.Issue)
		}
		recovered.Failures = append(recovered.Failures, failed)
	}
	for _, receipt := range fact.Retractions {
		retracted, err := readReceipt(receipt, "result.retracted")
		if err != nil {
			return TaskCloseObservation{}, TaskReopenRecovery{}, err
		}
		result, ok := retracted.Fact.(DispatchResultChanged)
		if !ok || result.ResultID == "" || result.Check == "" || result.RecordedAt.IsZero() || !result.Retracted || receipt.Seq <= closeIssue.Seq {
			return TaskCloseObservation{}, TaskReopenRecovery{}, fmt.Errorf("Dispatch event %d does not prove a retraction after the close of %s", receipt.ID, snapshot.Issue)
		}
		recovered.Retractions = append(recovered.Retractions, retracted)
	}
	return close, recovered, nil
}

// ErrTaskChildSnapshotNeedsHistory indicates that the receipts cannot decide the child fold.
var ErrTaskChildSnapshotNeedsHistory = errors.New("the child close and Todo need the ordered history")

// ReadTaskChildSnapshotFold uses the current close and the receipts it leaves for a bound child.
func ReadTaskChildSnapshotFold(ctx context.Context, read taskIssueEventReader, snapshot dispatch.WorkflowSnapshot, local record.Issue) (*TaskChildFold, error) {
	readmission := TaskReadmissionFact(snapshot)
	if !boundTaskChild(snapshot, local) || !local.Behind(snapshot.Revision) || readmission.Close == nil ||
		readmission.CloseWasRoot || readmission.Close.Seq <= local.ReadmittedSeq ||
		readmission.Close.Seq < local.LastDispatchSeq && local.ClosedOnChecksAt == nil {
		return nil, nil
	}
	parentChanged := readmission.ParentChangeSeq > readmission.Close.Seq
	if snapshot.Lifecycle.CloseSeq > readmission.Close.Seq ||
		parentChanged && (readmission.Todo == nil || readmission.Todo.Seq <= readmission.ParentChangeSeq) {
		return nil, ErrTaskChildSnapshotNeedsHistory
	}
	close, recovered, err := ReadTaskReadmissionReceipts(ctx, read, snapshot)
	if err != nil {
		return nil, err
	}
	closed := close.Fact.(DispatchIssue)
	if closed.Parent != snapshot.Parent.Issue ||
		local.ClosedOnChecksAt != nil && !local.ClosedOnChecksAt.Equal(recovered.ClosedAt) || local.LastDispatchSeq > closed.Seq && local.Status != record.DoneStatus {
		return nil, ErrTaskChildSnapshotNeedsHistory
	}
	if !snapshot.Open || recovered.Hint.Event == 0 {
		return &TaskChildFold{Close: close, Terminal: true}, nil
	}
	if recovered.Hint.Revision <= local.LastDispatchSeq {
		return nil, ErrTaskChildSnapshotNeedsHistory
	}
	reopen := TaskChildReopen{Hint: recovered.Hint, Issue: recovered.Issue, Change: recovered.Change,
		project: local.Project, tree: local.Tree, generation: local.Generation, through: snapshot.Revision}
	closeHint := IssueHint{Issue: local.Key, Event: close.Event, Revision: closed.Seq, Kind: "issue.closed", Lifecycle: true}
	fold := &TaskChildFold{Close: close, EarlierStops: []TaskMissedEvent{{Lifecycle: &TaskStopEvent{Hint: closeHint, Issue: closed}}}}
	if last := snapshot.Lifecycle.Last; last != nil && last.Seq > recovered.Hint.Revision && last.By == local.Key {
		if last.Cause == "backlog" && last.Status == snapshot.Status && TaskIssueParked(snapshot.Status) {
			return &TaskChildFold{Close: close, Terminal: true}, nil
		}
		return nil, ErrTaskChildSnapshotNeedsHistory
	}
	for _, stop := range readmission.ReachedStops {
		if stop.Seq <= recovered.Hint.Revision || stop.Seq > snapshot.Revision {
			return nil, fmt.Errorf("invalid stop receipt for %s at revision %d", local.Key, stop.Seq)
		}
		hint := IssueHint{Issue: local.Key, Event: stop.ID, Revision: stop.Seq, Kind: StopReachedEventType}
		notice, found, err := ReadTaskStopReached(ctx, read, hint)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("Dispatch event %d does not prove the stop that reached %s", stop.ID, local.Key)
		}
		fold.Stops = append(fold.Stops, TaskMissedEvent{Notice: &TaskStopNotice{Event: stop.ID, Fact: notice}})
	}
	for _, effects := range [][]TaskCloseObservation{recovered.Failures, recovered.Retractions} {
		for _, observation := range effects {
			result := observation.Fact.(DispatchResultChanged)
			if !result.RecordsOwnCheck() || !commitid.Valid(result.Commit) || uuid.Validate(result.ResultID) != nil || result.RecordedAt.Before(recovered.ClosedAt) {
				continue
			}
			if result.Retracted {
				reopen.Retractions = append(reopen.Retractions, result)
			} else {
				reopen.Failures = append(reopen.Failures, TaskChildClose{result: result, project: local.Project,
					parent: closed.Parent, tree: local.Tree, generation: local.Generation, through: snapshot.Revision})
			}
			fold.CheckEvents = append(fold.CheckEvents, observation.Event)
		}
	}
	if !parentChanged {
		for _, withdrawn := range readmission.WithdrawnFailures {
			fold.CheckEvents = append(fold.CheckEvents, withdrawn.ID)
		}
	}
	fold.Reopen = reopen
	return fold, nil
}

func ReadTaskChildFold(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	snapshot dispatch.WorkflowSnapshot, local record.Issue,
) (*TaskChildFold, error) {
	if !boundTaskChild(snapshot, local) || !local.Behind(snapshot.Revision) {
		return nil, nil
	}
	after := local.LastDispatchSeq
	if local.Status == record.DoneStatus {
		after = max(0, after-1)
	}
	fold, err := readTaskChildFold(ctx, pages, snapshot, local, max(after, local.ReadmittedSeq))
	if err == nil && fold == nil && after > local.ReadmittedSeq && local.ClosedOnChecksAt != nil {
		fold, err = readTaskChildFold(ctx, pages, snapshot, local, local.ReadmittedSeq)
	}
	if err != nil || fold == nil || fold.Reopen.Hint.Revision <= local.LastDispatchSeq {
		return nil, err
	}
	return fold, nil
}

func readTaskChildFold(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	snapshot dispatch.WorkflowSnapshot, local record.Issue, after int64,
) (*TaskChildFold, error) {
	var fold *TaskChildFold
	var closedAt *time.Time
	var status string
	err := walkTaskIssueRange(ctx, pages, local.Key, after, snapshot.Revision, func(event dispatchEvent) error {
		hint := IssueHint{Issue: local.Key, Kind: event.Type, Event: event.ID, Revision: event.Seq, Lifecycle: true}
		switch event.Type {
		case "issue.closed":
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			closed := fact.(DispatchIssue)
			status = closed.Status
			if closed.VerifiedCloseAt != nil && closed.Parent == snapshot.Parent.Issue && event.Actor.Kind != "" && event.Actor.ID != "" {
				var earlier []TaskMissedEvent
				if fold != nil {
					earlier = append(fold.EarlierStops, fold.Stops...)
				}
				earlier = append(earlier, TaskMissedEvent{Lifecycle: &TaskStopEvent{Hint: hint, Issue: closed}})
				fold = &TaskChildFold{
					Close:        TaskCloseObservation{Event: event.ID, Fact: fact},
					Reopen:       TaskChildReopen{project: local.Project, tree: local.Tree, generation: local.Generation, through: snapshot.Revision},
					EarlierStops: earlier,
				}
				closedAt = closed.VerifiedCloseAt
			}
			if fold != nil {
				fold.Terminal = true
				if closed.VerifiedCloseAt == nil && fold.Reopen.Hint.Event != 0 {
					fold.Stops = append(fold.Stops, TaskMissedEvent{Lifecycle: &TaskStopEvent{Hint: hint, Issue: closed}})
				}
			}
		case "issue.updated":
			if fold == nil {
				return nil
			}
			change, issue, err := decodeTaskIssueLifecycle(event)
			if err != nil {
				return err
			}
			if change.ParentChanged || issue.Parent != "" && issue.Parent != snapshot.Parent.Issue {
				fold.OwnershipChanged = true
				fold.EarlierStops, fold.Stops = nil, nil
				fold.CheckEvents = nil
				fold.Reopen.Failures, fold.Reopen.Retractions = nil, nil
				closedAt = nil
			}
			wasParked := TaskIssueParked(status)
			if issue.Status != "" {
				status = issue.Status
				fold.Terminal = status == record.DoneStatus || TaskIssueParked(status)
			}
			if change.Resumed && issue.Parent == snapshot.Parent.Issue && (change.Reopened || fold.Reopen.Hint.Event != 0 || fold.OwnershipChanged) {
				fold.EarlierStops = append(fold.EarlierStops, fold.Stops...)
				fold.Reopen.Hint, fold.Reopen.Issue, fold.Reopen.Change = hint, issue, change
				fold.Stops = nil
				fold.OwnershipChanged = false
			}
			if fold.OwnershipChanged || fold.Reopen.Hint.Event == 0 {
				return nil
			}
			if change.Stops(issue.Status, issue.HandedOver) && (!change.Parked || !wasParked || issue.ExplicitStop) {
				fold.Stops = append(fold.Stops, TaskMissedEvent{Lifecycle: &TaskStopEvent{Hint: hint, Change: change, Issue: issue}})
			}
		case StopReachedEventType:
			if fold == nil {
				return nil
			}
			fact, err := decodeStopReached(event)
			if err != nil {
				return err
			}
			if fold.Reopen.Hint.Event != 0 {
				fold.Stops = append(fold.Stops, TaskMissedEvent{Notice: &TaskStopNotice{Event: event.ID, Fact: fact.(StopReached)}})
			}
		case "result.recorded", "result.retracted":
			if fold == nil || closedAt == nil {
				return nil
			}
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			if fold.Reopen.addFoldedCheck(fact.(DispatchResultChanged), *closedAt, snapshot.Parent.Issue) {
				fold.CheckEvents = append(fold.CheckEvents, event.ID)
			}
		}
		return nil
	})
	return fold, err
}

func (reopen *TaskChildReopen) addFoldedCheck(result DispatchResultChanged, closedAt time.Time, parent string) bool {
	if !result.RecordsOwnCheck() || result.Check == "" || uuid.Validate(result.ResultID) != nil ||
		!commitid.Valid(result.Commit) || result.RecordedAt.Before(closedAt) {
		return false
	}
	if result.Retracted {
		reopen.Retractions = append(reopen.Retractions, result)
		reopen.Failures = slices.DeleteFunc(reopen.Failures, func(failure TaskChildClose) bool {
			return retractsCheckResult(result, failure.result)
		})
		return true
	} else if result.Verdict == "fail" && reopen.Hint.Event == 0 {
		reopen.Failures = append(reopen.Failures, TaskChildClose{result: result, project: reopen.project,
			parent: parent, tree: reopen.tree, generation: reopen.generation, through: reopen.through})
		return true
	}
	return false
}

// ReadTaskIssueLifecycle takes the transition from the event Dispatch committed.
func ReadTaskIssueLifecycle(ctx context.Context, read taskIssueEventReader, hint IssueHint) (TaskIssueLifecycle, DispatchIssue, error) {
	if !hint.Lifecycle && !hint.ParentChanged {
		return TaskIssueLifecycle{}, DispatchIssue{}, nil
	}
	return ReadTaskIssueChange(ctx, read, hint)
}

// ReadTaskIssueChange reads what ReadTaskIssueLifecycle reads from any issue.updated or issue.closed
// event, a title edit included: the transition and the issue fact Dispatch committed with it.
func ReadTaskIssueChange(ctx context.Context, read taskIssueEventReader, hint IssueHint) (TaskIssueLifecycle, DispatchIssue, error) {
	if hint.Kind != "issue.updated" && hint.Kind != "issue.closed" {
		return TaskIssueLifecycle{}, DispatchIssue{}, nil
	}
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil {
		return TaskIssueLifecycle{}, DispatchIssue{}, err
	}
	if !found {
		return TaskIssueLifecycle{}, DispatchIssue{}, &DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision}
	}
	return decodeTaskIssueLifecycle(event)
}

func decodeTaskIssueLifecycle(event dispatchEvent) (TaskIssueLifecycle, DispatchIssue, error) {
	payload, err := taskLifecyclePayloadOf(event)
	if err != nil {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("decode the issue of Dispatch lifecycle event %d: %w", event.ID, err)
	}
	if payload.Key != event.IssueKey {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("Dispatch lifecycle event %d does not name %s at revision %d", event.ID, event.IssueKey, event.Seq)
	}
	var unread []string
	fact, err := decodeDispatchEvent(event, &unread)
	if err != nil {
		return TaskIssueLifecycle{}, DispatchIssue{}, err
	}
	issue, ok := fact.(DispatchIssue)
	if !ok {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("Dispatch lifecycle event %d carries no issue fact", event.ID)
	}
	change := TaskIssueLifecycle{ParentChanged: slices.Contains(payload.Changed, "parent")}
	actor := event.Actor.Actor
	if payload.LegionLabelChange == "removed" {
		change.RemovedLabel = true
		change.Actor = record.StopActorOf(actor.Kind, actor.ID, personOf(actor) == "")
		return change, issue, nil
	}
	if !statusChanged(event.Type, payload.Changed) {
		if issue.ExplicitStop {
			change.Parked, change.Actor = true, record.StopActorDispatch
			if controller := payload.StatusRole == "controller"; controller || personOf(actor) != "" {
				change.Actor = record.StopActorOf(actor.Kind, actor.ID, controller)
			}
		}
		return change, issue, nil
	}
	controller := payload.StatusRole == "controller"
	personOrController := personOf(actor) != "" || controller
	change.Actor = record.StopActorOf(actor.Kind, actor.ID, controller)
	change.ParentParked = issue.ManagingParentPark && payload.Status == "backlog"
	change.Parked = TaskIssueParked(payload.Status)
	change.Resumed = personOrController && payload.Status == "todo"
	change.SessionResume = !personOrController && payload.Status == "todo" && record.SessionStop(change.Actor)
	change.Reopened = change.Resumed && slices.Contains(payload.Changed, "closed_at")
	change.OwnTodo = event.daemonActor() && payload.Status == "todo"
	return change, issue, nil
}

// TaskStopEvent is one stored lifecycle event of an issue: a park or the removal of the legion label,
// which can stop it, or a move to todo that resumes it, with the event's identity and its issue fact.
type TaskStopEvent struct {
	Hint   IssueHint
	Change TaskIssueLifecycle
	Issue  DispatchIssue
}

// TaskStopNotice is one stored issue.stopped event of an issue: another issue's stop reaching it, at
// the issue's own sequence (StopReached.Seq).
type TaskStopNotice struct {
	Event int64
	Fact  StopReached
}

// TaskMissedEvent is one stored event that the issue worker takes at its own event where it missed
// it: a lifecycle event (Lifecycle) or an issue.stopped notice (Notice).
type TaskMissedEvent struct {
	Lifecycle *TaskStopEvent
	Notice    *TaskStopNotice
}

// ReadTaskMissedStops reads the issue's stored events after `after` through `through` and answers, in
// sequence order, each park, each label removal, each move to todo that can resume the issue (a
// person's or the controller's, TaskIssueLifecycle.Resumed, the daemon's own, OwnTodo, or another
// session's, SessionResume) and each issue.stopped notice. It drops none: the issue worker takes
// each at its own event (R36), so a stop it missed still ends the run that stop reached, and a later
// move resumes only what it resumes. A stored move to todo proves no run, so it outdates no notice:
// only a readmission the daemon proved does (settleStopReached).
// It also reports whether the history confirms the parent change named by parentNotice.
func ReadTaskMissedStops(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, parentNotice IssueHint) ([]TaskMissedEvent, bool, error) {
	var missed []TaskMissedEvent
	var parentChanged bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case StopReachedEventType:
			fact, err := decodeStopReached(event)
			if err != nil {
				return fmt.Errorf("decode the stop of %s at revision %d: %w", issue, event.Seq, err)
			}
			missed = append(missed, TaskMissedEvent{Notice: &TaskStopNotice{Event: event.ID, Fact: fact.(StopReached)}})
		case "issue.updated":
			change, fact, err := decodeTaskIssueLifecycle(event)
			if err != nil {
				return err
			}
			parentChanged = parentChanged || change.ParentChanged && parentNotice.ParentChanged && parentNotice.namesEvent(event)
			if change.Resumed || change.OwnTodo || change.SessionResume || change.Parked || change.RemovedLabel {
				missed = append(missed, TaskMissedEvent{Lifecycle: &TaskStopEvent{Change: change, Issue: fact,
					Hint: IssueHint{Issue: issue, Kind: event.Type, Event: event.ID, Revision: event.Seq, Lifecycle: true}}})
			}
		}
		return nil
	})
	return missed, parentChanged, err
}

// TaskReopenRecovery holds the stored authorized event and the failures in its preceding verified closed period.
// A person's todo authorizes the reopen whatever came before it. The controller's does only where a person or the
// controller moved the root out of done, and nobody moved it forward since.
// Earlier is the closed period before it, where the history holds a later verified close, Close.
// Ended is a later close that nothing verified: the root stands at that one from there on, and any todo after it
// reopens the root as after every such close.
type TaskReopenRecovery struct {
	Earlier       *TaskReopenRecovery
	Close         TaskCloseObservation
	Ended         TaskCloseObservation
	Hint          IssueHint
	Issue         DispatchIssue
	Change        TaskIssueLifecycle
	Reopen        IssueHint
	Failures      []TaskCloseObservation
	Retractions   []TaskCloseObservation
	CloseRevision int64
	ClosedAt      time.Time
}

type taskClosedPeriodKey struct{}

type taskClosedPeriod struct {
	issue         string
	closedAt      time.Time
	closeRevision int64
	reopen        int64
}

// WithTaskClosedPeriod proves the recovered interval to the local defect writer.
func WithTaskClosedPeriod(ctx context.Context, recovered TaskReopenRecovery) context.Context {
	return context.WithValue(ctx, taskClosedPeriodKey{}, taskClosedPeriod{
		issue: recovered.Reopen.Issue, closedAt: recovered.ClosedAt, closeRevision: recovered.CloseRevision, reopen: recovered.Reopen.Revision,
	})
}

// TaskFailureInClosedPeriod binds recovery to the local root's exact verified close and the result's sequence.
func TaskFailureInClosedPeriod(ctx context.Context, fact DispatchResultChanged, closedAt time.Time) bool {
	proof, ok := ctx.Value(taskClosedPeriodKey{}).(taskClosedPeriod)
	return ok && proof.issue == fact.Key && proof.closedAt.Equal(closedAt) && proof.closeRevision > 0 &&
		proof.closeRevision < fact.Seq && fact.Seq < proof.reopen
}

var errVerifiedTaskCloseUnavailable = errors.New("the recorded verified close is unavailable in the issue history")

// ErrTaskReopenNotAdmitted means the history after the verified close holds its authorized reopen but
// no person's todo after it that admits the root yet: the recovery waits for that todo.
var ErrTaskReopenNotAdmitted = errors.New("has no authorized admission after reopen")

// ReadTaskReopenRecovery reads a complete issue history from the recorded close through the roster revision.
// With ErrTaskReopenNotAdmitted it also answers the closed period, which holds although nothing reopens it.
func ReadTaskReopenRecovery(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, cursor, through int64, closedAt time.Time) (TaskReopenRecovery, error) {
	recovered, err := ReadTaskReopenProgress(ctx, read, issue, cursor, through, closedAt)
	if err != nil {
		return TaskReopenRecovery{}, err
	}
	if recovered.Reopen.Event == 0 && recovered.Ended.Event == 0 {
		return TaskReopenRecovery{}, fmt.Errorf("Dispatch history of %s through revision %d has no authorized reopen", issue, through)
	}
	if recovered.Hint.Event == 0 && recovered.Ended.Event == 0 {
		return recovered, fmt.Errorf("Dispatch history of %s through revision %d %w", issue, through, ErrTaskReopenNotAdmitted)
	}
	return recovered, nil
}

// ReadTaskReopenProgress reads through the close-clearing event even if the root is still parked or closed.
func ReadTaskReopenProgress(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, cursor, through int64, closedAt time.Time) (TaskReopenRecovery, error) {
	if cursor <= 0 || through <= cursor || closedAt.IsZero() {
		return TaskReopenRecovery{}, fmt.Errorf("no readable verified close and reopen interval for %s at revisions %d–%d", issue, cursor, through)
	}
	recovered, err := readTaskReopenRecovery(ctx, read, issue, cursor-1, through, closedAt)
	if cursor > 1 && errors.Is(err, errVerifiedTaskCloseUnavailable) {
		return readTaskReopenRecovery(ctx, read, issue, 0, through, closedAt)
	}
	return recovered, err
}

func readTaskReopenRecovery(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, closedAt time.Time) (TaskReopenRecovery, error) {
	var recovered TaskReopenRecovery
	movedForward := false
	for after < through {
		start := after
		page, err := read(ctx, issue, after)
		if err != nil {
			return TaskReopenRecovery{}, err
		}
		for _, raw := range page.Events {
			if after == through {
				break
			}
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return TaskReopenRecovery{}, err
			}
			if event.Seq > through {
				break
			}
			if event.ID <= 0 || event.IssueKey != issue || event.Seq <= after {
				return TaskReopenRecovery{}, fmt.Errorf("Dispatch returned an invalid event while reading %s after revision %d", issue, after)
			}
			if recovered.CloseRevision > 0 && event.Seq != after+1 {
				return TaskReopenRecovery{}, fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)
			}
			after = event.Seq
			if recovered.CloseRevision == 0 {
				if event.Type == "issue.closed" {
					fact, err := taskCloseFactOf(event)
					if err != nil {
						return TaskReopenRecovery{}, err
					}
					close := fact.(DispatchIssue)
					if close.VerifiedCloseAt != nil && close.VerifiedCloseAt.Equal(closedAt) {
						recovered.CloseRevision, recovered.ClosedAt = event.Seq, *close.VerifiedCloseAt
					}
				}
				continue
			}
			switch {
			case event.Type == "issue.closed":
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return TaskReopenRecovery{}, err
				}
				recovered.Hint, recovered.Issue, recovered.Change = IssueHint{}, DispatchIssue{}, TaskIssueLifecycle{}
				later := fact.(DispatchIssue)
				if later.VerifiedCloseAt == nil && recovered.Ended.Event == 0 {
					recovered.Ended = TaskCloseObservation{Event: event.ID, Fact: later}
				}
				if later.VerifiedCloseAt != nil {
					movedForward = false
					earlier := recovered
					recovered = TaskReopenRecovery{Earlier: &earlier, Close: TaskCloseObservation{Event: event.ID, Fact: later},
						CloseRevision: event.Seq, ClosedAt: *later.VerifiedCloseAt}
				}
			case recovered.Ended.Event != 0:
			case event.Type == "issue.updated":
				change, fact, err := decodeTaskIssueLifecycle(event)
				if err != nil {
					return TaskReopenRecovery{}, err
				}
				if change.Parked || change.RemovedLabel {
					recovered.Hint, recovered.Issue, recovered.Change = IssueHint{}, DispatchIssue{}, TaskIssueLifecycle{}
				}
				if !fact.StatusChanged {
					continue
				}
				hint := IssueHint{Issue: issue, Revision: event.Seq, Event: event.ID, Kind: event.Type, Lifecycle: true}
				byPerson := personOf(event.Actor.Actor) != ""
				movedForward = movedForward || !change.Parked && !change.RemovedLabel && !change.Resumed && !change.OwnTodo
				if recovered.Reopen.Event == 0 {
					payload, err := taskLifecyclePayloadOf(event)
					if err != nil {
						return TaskReopenRecovery{}, err
					}
					if !slices.Contains(payload.Changed, "closed_at") {
						return TaskReopenRecovery{}, fmt.Errorf("status at revision %d of %s does not clear its verified close", event.Seq, issue)
					}
					recovered.Reopen = hint
					movedForward = movedForward || !byPerson && payload.StatusRole != "controller"
				}
				if change.Resumed && fact.HandedOver && (byPerson || !movedForward) {
					recovered.Hint, recovered.Issue, recovered.Change = hint, fact, change
					movedForward = false
				}
			case event.Type == "result.retracted":
				observed, err := taskRetractionOf(event)
				if err != nil {
					return TaskReopenRecovery{}, err
				}
				recovered.Failures = removeRetractedTaskFailure(recovered.Failures, observed.Fact.(DispatchResultChanged))
				recovered.Retractions = append(recovered.Retractions, observed)
			case event.Type == "result.recorded" && recovered.Reopen.Event == 0:
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return TaskReopenRecovery{}, err
				}
				result := fact.(DispatchResultChanged)
				if result.Verdict == "fail" {
					if result.ResultID == "" || result.Check == "" || result.RecordedAt.IsZero() {
						return TaskReopenRecovery{}, fmt.Errorf("Dispatch failed result of %s at revision %d has no complete receipt", issue, event.Seq)
					}
					recovered.Failures = append(recovered.Failures, TaskCloseObservation{Event: event.ID, Fact: result})
				}
			}
		}
		if after < through && (!page.More || page.Last != after || after == start) {
			if recovered.CloseRevision == 0 {
				break
			}
			return TaskReopenRecovery{}, fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)
		}
	}
	if recovered.CloseRevision == 0 {
		return TaskReopenRecovery{}, fmt.Errorf("%s: %w", issue, errVerifiedTaskCloseUnavailable)
	}
	return recovered, nil
}

func taskRetractionOf(event dispatchEvent) (TaskCloseObservation, error) {
	fact, err := taskCloseFactOf(event)
	if err != nil {
		return TaskCloseObservation{}, err
	}
	result := fact.(DispatchResultChanged)
	if result.ResultID == "" || result.Check == "" || result.RecordedAt.IsZero() {
		return TaskCloseObservation{}, fmt.Errorf("Dispatch retraction of %s at revision %d has no complete receipt", event.IssueKey, event.Seq)
	}
	return TaskCloseObservation{Event: event.ID, Fact: result}, nil
}

func retractsCheckResult(retraction, failure DispatchResultChanged) bool {
	return retraction.Retracted && retraction.Key == failure.Key && retraction.ResultID == failure.ResultID &&
		retraction.Check == failure.Check && (retraction.Commit == "" || retraction.Commit == failure.Commit)
}

func removeRetractedTaskFailure(facts []TaskCloseObservation, retraction DispatchResultChanged) []TaskCloseObservation {
	return slices.DeleteFunc(facts, func(observed TaskCloseObservation) bool {
		failure, ok := observed.Fact.(DispatchResultChanged)
		return ok && failure.Verdict == "fail" && retractsCheckResult(retraction, failure)
	})
}

// ReadTaskResultRetraction checks the stored revisions after the result through the snapshot that prompted the read.
func ReadTaskResultRetraction(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), result DispatchResultChanged, through int64) (TaskCloseObservation, error) {
	return readTaskResultRetraction(ctx, read, result, through, false)
}

func readTaskResultRetraction(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), result DispatchResultChanged,
	through int64, ownCheckOnly bool,
) (TaskCloseObservation, error) {
	after := result.Seq
	for after < through {
		start := after
		page, err := read(ctx, result.Key, after)
		if err != nil {
			return TaskCloseObservation{}, err
		}
		for _, raw := range page.Events {
			if after == through {
				return TaskCloseObservation{}, nil
			}
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return TaskCloseObservation{}, err
			}
			if event.ID <= 0 || event.IssueKey != result.Key || event.Seq != after+1 {
				return TaskCloseObservation{}, fmt.Errorf("Dispatch history of %s is unavailable at revision %d", result.Key, after+1)
			}
			after = event.Seq
			if event.Type == "result.retracted" {
				observed, err := taskRetractionOf(event)
				if err != nil {
					return TaskCloseObservation{}, err
				}
				retraction := observed.Fact.(DispatchResultChanged)
				if retractsCheckResult(retraction, result) && (!ownCheckOnly || retraction.RecordsOwnCheck()) {
					return observed, nil
				}
			}
		}
		if after < through && (!page.More || page.Last != after || after == start) {
			return TaskCloseObservation{}, fmt.Errorf("Dispatch history of %s is unavailable at revision %d", result.Key, after+1)
		}
	}
	return TaskCloseObservation{}, nil
}

// StandingTaskClose returns the close at which the root of log still stands at revision through: any todo
// reopens an ordinary close, and only a person's or the controller's reopens a close with proof. Nothing
// before that close counts, so log may lack an earlier event.
func StandingTaskClose(log []json.RawMessage, through int64) (TaskCloseObservation, error) {
	var standing TaskCloseObservation
	proven := false
	for _, raw := range log {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return TaskCloseObservation{}, err
		}
		if event.Seq > through {
			break
		}
		if event.Type != "issue.closed" && event.Type != "issue.updated" {
			continue
		}
		change, issue, err := decodeTaskIssueLifecycle(event)
		if err != nil {
			return TaskCloseObservation{}, err
		}
		switch {
		case event.Type == "issue.closed":
			standing, proven = TaskCloseObservation{Event: event.ID, Fact: issue}, issue.VerifiedCloseAt != nil
		case change.Resumed || !proven && issue.StatusChanged && issue.Status == "todo":
			standing = TaskCloseObservation{}
		}
	}
	return standing, nil
}

// ReadUnobservedTaskClose checks every revision between local verification and the current todo fact.
func ReadUnobservedTaskClose(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (TaskCloseObservation, error) {
	var verified TaskCloseObservation
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		if event.Type == "issue.updated" {
			_, err := taskLifecyclePayloadOf(event)
			return err
		}
		if event.Type != "issue.closed" || verified.Event != 0 {
			return nil
		}
		fact, err := taskCloseFactOf(event)
		if err != nil {
			return err
		}
		if closed := fact.(DispatchIssue); closed.VerifiedCloseAt != nil {
			verified = TaskCloseObservation{Event: event.ID, Fact: closed}
		}
		return nil
	})
	if err != nil {
		return TaskCloseObservation{}, err
	}
	return verified, nil
}

// ReadLastTaskClose reads the last close of an issue in the range, or nil where the range holds none.
func ReadLastTaskClose(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (*DispatchIssue, error) {
	var last *DispatchIssue
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		if event.Type != "issue.closed" {
			return nil
		}
		fact, err := taskCloseFactOf(event)
		if err != nil {
			return err
		}
		closed := fact.(DispatchIssue)
		last = &closed
		return nil
	})
	return last, err
}

// TaskAdmissionSuperseded reports whether a later stored change displaced the admission event.
func TaskAdmissionSuperseded(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	var superseded bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed":
			superseded = true
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			superseded = superseded || payload.LegionLabelChange != "" || statusChanged(event.Type, payload.Changed) || slices.Contains(payload.Changed, "parent")
		}
		return nil
	})
	return superseded, err
}

// TaskRootTodoSuperseded reports whether a later stored change displaced the todo of a root of its own tree,
// which an edit of the root's parent link and a move forward leave standing. So does a close without
// proof that any later todo reopened, as in TaskRootStartHeldBy.
func TaskRootTodoSuperseded(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	var superseded, closed, verified bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed":
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			closed, verified = true, verified || fact.(DispatchIssue).VerifiedCloseAt != nil
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			moved := statusChanged(event.Type, payload.Changed)
			superseded = superseded || payload.LegionLabelChange != "" || moved && TaskIssueParked(payload.Status)
			closed = closed && (verified || !moved || payload.Status != "todo")
		}
		return nil
	})
	return superseded || closed, err
}

// TaskParentSuperseded reports whether a stored event after a parent change, through the revision
// read, changed the parent again, added or removed the legion label, or closed the issue: each of
// those applies on its own notification. A later status move does not supersede the parent change,
// since on the native route a status move that neither parks nor resumes the issue applies no fact.
func TaskParentSuperseded(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	var superseded bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed":
			superseded = true
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			superseded = superseded || slices.Contains(payload.Changed, "parent") || payload.LegionLabelChange != ""
		}
		return nil
	})
	return superseded, err
}

// TaskRootStartHold is a stored change that holds the start of a root's architect: its name for a
// person, and its event.
type TaskRootStartHold struct {
	By    string
	Event IssueHint
}

// TaskRootStartHeldBy names the first stored change after the readmission of a root of its own tree
// that holds the start of its architect, or nothing: a close, a stop that reached the root, a move to
// a parked status or triage, or the removal of its legion label. A person's later todo ends the hold.
// So does a todo that the daemon wrote, and any other todo where only a close holds, but neither ends
// the hold of a verified close, which the daemon reopens only at the event of that todo. Every other
// change leaves the readmission standing, whoever made it.
func TaskRootStartHeldBy(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (*TaskRootStartHold, error) {
	return taskStartHold(ctx, read, issue, after, through, func(event dispatchEvent, payload taskLifecyclePayload, seen startHoldSeen) bool {
		return movedToTodo(event, payload) && (personOf(event.Actor.Actor) != "" || !seen.verified && (!seen.stopped || event.daemonActor()))
	})
}

// FirstTodoRead is what FirstTodoHeldBy finds in an issue's log. A sequence is zero where no such change
// came after a stop.
type FirstTodoRead struct {
	HeldBy            string
	TodoSeq, LabelSeq int64
}

// FirstTodoHeldBy names the first stored change that holds the first start of an issue the daemon has no
// record of, or nothing. The same changes hold it as hold a root, and every later todo or first legion
// label ends the hold, whoever made it: the daemon keeps no stop of that issue that only a person ends.
// A label that comes back after its removal ends no hold. It also answers the newest move to todo and the
// newest such label that came after a stop.
func FirstTodoHeldBy(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, through int64) (FirstTodoRead, error) {
	var first FirstTodoRead
	below := false
	held, err := taskStartHold(ctx, read, issue, 0, through, func(event dispatchEvent, payload taskLifecyclePayload, seen startHoldSeen) bool {
		below = below || seen.stopped
		todo, label := movedToTodo(event, payload), payload.LegionLabelChange == "added" && !seen.unlabeled
		if below && todo {
			first.TodoSeq = event.Seq
		}
		if below && label {
			first.LabelSeq = event.Seq
		}
		return todo || label
	})
	if held != nil {
		first.HeldBy = held.By
	}
	return first, err
}

// TaskRootEndedBy names the first stored change in the range that ends the run of a root of its own tree, or
// nothing. The same changes end a run as hold a start, and a later todo begins another run.
func TaskRootEndedBy(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (*TaskRootStartHold, error) {
	return taskStartHold(ctx, read, issue, after, through, func(dispatchEvent, taskLifecyclePayload, startHoldSeen) bool { return false })
}

func movedToTodo(event dispatchEvent, payload taskLifecyclePayload) bool {
	return statusChanged(event.Type, payload.Changed) && payload.Status == "todo"
}

type startHoldSeen struct{ stopped, verified, unlabeled bool }

func taskStartHold(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64,
	frees func(event dispatchEvent, payload taskLifecyclePayload, seen startHoldSeen) bool) (*TaskRootStartHold, error) {
	var held *TaskRootStartHold
	var seen startHoldSeen
	hold := func(event dispatchEvent, stops bool, reason string, args ...any) {
		seen.stopped = seen.stopped || stops
		if held == nil {
			held = &TaskRootStartHold{By: fmt.Sprintf(reason, args...), Event: IssueHint{Issue: issue, Kind: event.Type, Event: event.ID,
				Revision: event.Seq, Lifecycle: event.Type == "issue.updated", HoldsStart: true}}
		}
	}
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed":
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			seen.verified = fact.(DispatchIssue).VerifiedCloseAt != nil
			seen.unlabeled = seen.unlabeled || payload.LegionLabelChange == "removed"
			hold(event, false, "its close at revision %d", event.Seq)
		case StopReachedEventType:
			fact, err := decodeStopReached(event)
			if err != nil {
				return err
			}
			hold(event, true, "the stop by %s at revision %d", fact.(StopReached).By, event.Seq)
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			switch {
			case payload.LegionLabelChange == "removed":
				seen.unlabeled = true
				hold(event, true, "the removal of its legion label at revision %d", event.Seq)
			case statusChanged(event.Type, payload.Changed) && TaskIssueParked(payload.Status):
				hold(event, true, "its move to %s at revision %d", payload.Status, event.Seq)
			case frees(event, payload, seen):
				held, seen.stopped, seen.verified = nil, false, false
			}
		}
		return nil
	})
	return held, err
}

// TaskParentChangedAfter reports whether a stored change in the range edits the parent of an issue.
func TaskParentChangedAfter(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	var changed bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		if event.Type != "issue.updated" {
			return nil
		}
		payload, err := taskLifecyclePayloadOf(event)
		if err != nil {
			return err
		}
		changed = changed || slices.Contains(payload.Changed, "parent")
		return nil
	})
	return changed, err
}

// ErrTaskLogUnusable reports that Dispatch answered a read of an issue's event log with one that a
// later read would only repeat: a refusal, a gap, or an event the daemon cannot decode.
var ErrTaskLogUnusable = errors.New("the issue's Dispatch event log cannot be used")

func taskLogUnusable(err error) error { return fmt.Errorf("%w: %w", ErrTaskLogUnusable, err) }

// TaskLogUnanswered reports a failed read of an issue's event log that Dispatch may answer later. A Dispatch that
// forbids the log has answered: whoever reads the issue itself must go on without its log.
func TaskLogUnanswered(err error) bool {
	var refusal *dispatch.Error
	forbidden := errors.As(err, &refusal) && refusal.Status == http.StatusForbidden
	return dispatch.Unreachable(err) && !forbidden
}

func ReadNewestStatusChangeThrough(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (*StatusChangeTo, error) {
	var events []json.RawMessage
	if err := walkTaskIssueRawRange(ctx, read, issue, after, through, func(raw json.RawMessage, _ dispatchEvent) error {
		events = append(events, raw)
		return nil
	}); err != nil {
		return nil, err
	}
	return NewestStatusChangeUpTo(events, through)
}

// ReadStatusesThrough lists the statuses that the issue moved to after the revision after and up to through.
func ReadStatusesThrough(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) ([]string, error) {
	var statuses []string
	err := walkTaskIssueRawRange(ctx, read, issue, after, through, func(raw json.RawMessage, _ dispatchEvent) error {
		moved, err := NewestStatusChangeUpTo([]json.RawMessage{raw}, through)
		if moved != nil {
			statuses = append(statuses, moved.Status)
		}
		return err
	})
	return statuses, err
}

// StandingStatusReadCoversHistory reports whether the current title and open status
// account for every revision after the recorded cursor. A gap leaves the range uncovered.
func StandingStatusReadCoversHistory(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error),
	issue string, after, through int64,
) (bool, error) {
	covered := true
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		if event.Type != "issue.updated" {
			covered = false
			return nil
		}
		payload, err := taskLifecyclePayloadOf(event)
		if err != nil {
			return err
		}
		if payload.Key != issue || payload.LegionLabelChange != "" || len(payload.Changed) == 0 {
			covered = false
		}
		for _, field := range payload.Changed {
			switch field {
			case "title":
			case "status":
				if !dispatch.ByPerson(event.Actor.Actor, nil) || payload.Status == "" ||
					payload.Status == "todo" || record.OutOfWorkflow(payload.Status) {
					covered = false
				}
			default:
				covered = false
			}
		}
		return nil
	})
	var gap taskIssueHistoryGap
	if errors.As(err, &gap) {
		return false, nil
	}
	return covered, err
}

func walkTaskIssueRange(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, observe func(dispatchEvent) error) error {
	return walkTaskIssueRawRange(ctx, read, issue, after, through, func(_ json.RawMessage, event dispatchEvent) error {
		return observe(event)
	})
}

type taskIssueHistoryGap struct {
	issue    string
	revision int64
}

func (g taskIssueHistoryGap) Error() string {
	return fmt.Sprintf("Dispatch history of %s is unavailable at revision %d", g.issue, g.revision)
}

func walkTaskIssueRawRange(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, observe func(json.RawMessage, dispatchEvent) error) error {
	for after < through {
		start := after
		page, err := read(ctx, issue, after)
		if err != nil {
			if TaskLogUnanswered(err) || ctx.Err() != nil {
				return err
			}
			return taskLogUnusable(err)
		}
		for _, raw := range page.Events {
			if after == through {
				return nil
			}
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return taskLogUnusable(err)
			}
			if event.ID <= 0 || event.IssueKey != issue || event.Seq <= after {
				return taskLogUnusable(fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1))
			}
			if event.Seq > after+1 {
				return taskLogUnusable(taskIssueHistoryGap{issue: issue, revision: after + 1})
			}
			after = event.Seq
			if err := observe(raw, event); err != nil {
				return taskLogUnusable(err)
			}
		}
		if after < through && (!page.More || page.Last != after || after == start) {
			return taskLogUnusable(taskIssueHistoryGap{issue: issue, revision: after + 1})
		}
	}
	return nil
}

// TaskCloseObservation is a stored close or check result in one issue's closed period.
type TaskCloseObservation struct {
	Event int64
	Fact  Fact
}

// ReadTaskClosedPeriod reads only the final verified closed period through the requested revision.
func ReadTaskClosedPeriod(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, closed bool) ([]TaskCloseObservation, error) {
	var facts []TaskCloseObservation
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed", "issue.updated":
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			status := fact.(DispatchIssue)
			if status.StatusChanged && status.Status != record.DoneStatus {
				facts, closed = nil, false
			}
			if event.Type == "issue.closed" {
				facts, closed = nil, status.VerifiedCloseAt != nil
				if closed {
					facts = append(facts, TaskCloseObservation{Event: event.ID, Fact: fact})
				}
			}
		case "result.retracted":
			if !closed {
				return nil
			}
			observed, err := taskRetractionOf(event)
			if err != nil {
				return err
			}
			facts = removeRetractedTaskFailure(facts, observed.Fact.(DispatchResultChanged))
			facts = append(facts, observed)
		case "result.recorded":
			if !closed {
				return nil
			}
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			if fact.(DispatchResultChanged).Verdict == "fail" {
				facts = append(facts, TaskCloseObservation{Event: event.ID, Fact: fact})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return facts, nil
}

func taskIssueHint(project, subject string, data []byte, outsideIssue func(string) bool) (IssueHint, bool, error) {
	subject = intakeSubject(project, subject)
	key, _, named := subjectforms.IssueEventKey(subject)
	if !named || !projectIssueKey(key, project) && (outsideIssue == nil || !outsideIssue(key)) {
		return IssueHint{}, false, nil
	}
	var envelope envoyEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return IssueHint{}, true, fmt.Errorf("read the Dispatch notification: %w", err)
	}
	if err := envelope.valid(); err != nil {
		return IssueHint{}, true, err
	}
	id, namesStored := dispatchEventNumber(envelope.EventID)
	if !namesStored || envelope.Source != "dispatch" {
		return IssueHint{}, true, fmt.Errorf("the Dispatch notification does not name an event for %s", key)
	}
	hint, err := dispatchIssueEventHint(project, subject, envelope.Topic, key, id, []byte(envelope.Payload))
	return hint, true, err
}

func dispatchIssueEventHint(project, subject, topic, key string, id int64, data []byte) (IssueHint, error) {
	var event dispatchEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return IssueHint{}, fmt.Errorf("read the issue revision of the Dispatch notification: %w", err)
	}
	if id != event.ID || event.IssueKey != key {
		return IssueHint{}, fmt.Errorf("the Dispatch notification does not name an event for %s", key)
	}
	hint := IssueHint{Issue: key, Revision: event.Seq, Event: id, Kind: event.Type}
	dependencySubject := strings.HasSuffix(subject, "."+report.TaskDependencyChangedEvent)
	if dependencySubject || event.Type == report.TaskDependencyChangedEvent {
		var dependency report.TaskDependencyWake
		if err := json.Unmarshal(data, &dependency); err != nil {
			return IssueHint{}, fmt.Errorf("read the affected issue of the Dispatch dependency notification: %w", err)
		}
		expected := "notifications.dispatch.issue." + dependency.Project + "." + dependency.IssueKey + "." + report.TaskDependencyChangedEvent
		if !projectIssueKey(key, dependency.Project) || dependency.Type != report.TaskDependencyChangedEvent ||
			event.Seq != 0 && event.Seq != 1 || subject != expected || intakeSubject(project, topic) != expected {
			return IssueHint{}, fmt.Errorf("the Dispatch dependency notification does not name the affected issue %s", key)
		}
		hint.Revision, hint.Reload = 0, true
		return hint, nil
	}
	if event.Type == "" || event.Seq <= 0 {
		return IssueHint{}, fmt.Errorf("the Dispatch notification does not name an issue revision for %s", key)
	}
	switch event.Type {
	case report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent, "check.state_changed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		hint.Reload = true
	case "issue.updated", "issue.closed":
		payload, err := taskLifecyclePayloadOf(event)
		if err != nil {
			return IssueHint{}, fmt.Errorf("read the potential lifecycle change of %s: %w", key, err)
		}
		hint = taskStatusIssueHint(event, payload)
	}
	return hint, nil
}

func (c *Consumers) handoffIssue(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun) bool {
	handoff := c.spec.HandoffIssue
	if handoff == nil {
		return false
	}
	hint, ours, err := taskIssueHint(c.spec.Project, message.Subject(), message.Data(), c.spec.OutsideIssue)
	if !ours {
		return false
	}
	if err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: refused an invalid issue notification", message, "error", err)
		if c.spec.DispatchGap != nil {
			c.spec.DispatchGap()
		}
		run.acknowledgeUnapplied(ctx, message, metadata, decodedMessage{})
		return true
	}
	complete := func(err error) {
		if ctx.Err() != nil {
			return
		}
		unstored, readErr := c.unstoredNotification(ctx, hint, metadata, err)
		if unstored {
			logMessage(c.spec.Logger, slog.LevelWarn, DispatchEventNotStoredLine, message, "event_id", DispatchEventID(hint.Event),
				"issue", hint.Issue, "seq", hint.Revision, "dispatch_answer", "[]")
			run.acknowledgeUnapplied(ctx, message, metadata, decodedMessage{Source: "dispatch", EventID: DispatchEventID(hint.Event)})
			return
		}
		if readErr != nil {
			err = errors.Join(err, readErr)
		}
		if err != nil {
			logMessage(c.spec.Logger, run.warned.level(hint.Issue, c.spec.Clock.Now()),
				"intake: the issue worker could not settle the notification and is returning it for retry", message,
				"issue", hint.Issue, "revision", hint.Revision, "event", hint.Event, "delivered", metadata.NumDelivered, "error", err)
			c.returnDispatchMessage(message, metadata)
			return
		}
		run.acknowledgeUnapplied(ctx, message, metadata, decodedMessage{Source: "dispatch", EventID: DispatchEventID(hint.Event)})
	}
	if !handoff(ctx, hint, complete) {
		c.returnDispatchMessage(message, metadata)
	}
	return true
}

func soleIssueNotificationError(err error) error {
	for err != nil {
		switch cause := err.(type) {
		case *DispatchEventNotStoredError, *DispatchEventUnconfirmedError:
			return cause
		case interface{ Unwrap() []error }:
			children := cause.Unwrap()
			if len(children) != 1 {
				return nil
			}
			err = children[0]
		default:
			err = errors.Unwrap(err)
		}
	}
	return nil
}

func (c *Consumers) unstoredNotification(ctx context.Context, hint IssueHint, metadata *jetstream.MsgMetadata, err error) (unstored bool, readErr error) {
	if hint.Event <= 0 || hint.Revision <= 0 || !projectIssueKey(hint.Issue, c.spec.Project) {
		return false, nil
	}
	names := func(issue string, event, revision int64) bool {
		return issue == hint.Issue && event == hint.Event && revision == hint.Revision
	}
	switch cause := soleIssueNotificationError(err).(type) {
	case *DispatchEventNotStoredError:
		return cause != nil && names(cause.Issue, cause.Event, cause.Revision), nil
	case *DispatchEventUnconfirmedError:
		if cause == nil || !names(cause.Issue, cause.Event, cause.Revision) ||
			c.spec.Clock.Now().Sub(metadata.Timestamp) < unconfirmedNotificationAge {
			return false, nil
		}
		_, found, readErr := c.spec.ReadDispatchEvent(ctx, hint.Issue, hint.Event)
		return readErr == nil && !found, readErr
	default:
		return false, nil
	}
}

func (c *Consumers) returnDispatchMessage(message jetstream.Msg, metadata *jetstream.MsgMetadata) {
	if err := message.NakWithDelay(issueReturnDelay(metadata.NumDelivered, c.spec)); err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: could not return a Dispatch notification to JetStream", message, "error", err)
		return
	}
	eventline.NewDurableAck(metadata.Consumer, message.Subject(), metadata, eventline.AckNak).Write()
}

func (c *Consumers) WatchTaskDispatchConnection(ctx context.Context) {
	conn := c.js.Conn()
	states := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(states)
	c.spec.DispatchGap()
	for {
		select {
		case <-ctx.Done():
			return
		case state, open := <-states:
			if !open || state == nats.CLOSED {
				return
			}
			c.spec.DispatchGap()
		}
	}
}

func (r consumerRun) acknowledgeTaskSource(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, position *streamPosition) bool {
	if r.spec.HandoffIssue == nil {
		return acknowledged(message, metadata, r, position)
	}
	hint := r.sourceIssueHint(decoded.Fact)
	if !projectIssueKey(hint.Issue, r.spec.Project) {
		return acknowledged(message, metadata, r, position)
	}
	if !r.spec.HandoffIssue(ctx, hint, func(err error) {
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.returnTaskSource(message, metadata, hint.Issue, err)
			return
		}
		acknowledged(message, metadata, r, position)
	}) {
		r.returnTaskSource(message, metadata, hint.Issue, nil)
	}
	return false
}

func (r consumerRun) sourceIssueHint(fact Fact) IssueHint {
	wake, ok := fact.(ListenerWake)
	token := claim.Token(wake.Role)
	issue, _ := token.Issue()
	project, _ := token.Project()
	if ok && wake.Kind == ListenerWakeRole && wake.Kept && strings.EqualFold(project, r.spec.Project) {
		return IssueHint{Issue: issue, Kind: ListenerWakeRole, Reload: true}
	}
	return IssueHint{}
}

func (r consumerRun) returnTaskSource(message jetstream.Msg, metadata *jetstream.MsgMetadata, issue string, cause error) {
	if cause != nil {
		logMessage(r.spec.Logger, r.warned.level(issue, r.spec.Clock.Now()), "intake: could not reconcile the issue affected by a retained event", message,
			"issue", issue, "delivered", metadata.NumDelivered, "error", cause)
	}
	if err := message.NakWithDelay(issueReturnDelay(metadata.NumDelivered, r.spec)); err != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not return the retained event to JetStream", message, "error", err)
		return
	}
	eventline.NewDurableAck(metadata.Consumer, message.Subject(), metadata, eventline.AckNak).Write()
}
