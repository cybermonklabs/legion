package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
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

type lateTodoKey struct{}

type lateTodo struct {
	issue    string
	revision int64
}

// WithLateTodo marks a child's todo that a newer stop already holds the child against, where that
// todo, delivered before the stop, opened the child's next generation.
func WithLateTodo(ctx context.Context, issue string, revision int64) context.Context {
	return context.WithValue(ctx, lateTodoKey{}, lateTodo{issue: issue, revision: revision})
}

// IsLateTodo reports whether this fact is the todo that WithLateTodo marked.
func IsLateTodo(ctx context.Context, issue DispatchIssue) bool {
	todo, ok := ctx.Value(lateTodoKey{}).(lateTodo)
	return ok && todo.issue == issue.Key && todo.revision == issue.Seq
}

type TaskIssueLifecycle struct {
	ParentChanged bool
	RemovedLabel  bool
	Parked        bool
	Resumed       bool
	Reopened      bool
	// OwnTodo is the daemon's own status move to todo. The event alone names no person: it resumes
	// a stop only where the apply transaction's own-write attribution settles it as a write a person
	// asked for (DispatchIssue.PersonAskedOwnStatus).
	OwnTodo      bool
	ClearedClose bool
	// ParentParked is the managing parent's park of its child (R35), which is Parked too, but its
	// stop holds only what lies beneath the child: that parent may resume the child it parked, which
	// a mark on the child refuses (rerun_child, CHILD_STOPPED).
	ParentParked bool
	// Actor names who made the move (record.StopActorOf): the actor a stop keeps, and the session
	// whose own stop a session's todo may clear.
	Actor string
	// SessionResume is a session's move of the issue to todo. It clears only the stop that session
	// made on that issue itself (record.ResumeOwnStop), never a person's, the controller's or
	// another's (R35).
	SessionResume bool
}

type taskLifecyclePayload struct {
	Key               string   `json:"key"`
	Status            string   `json:"status"`
	Changed           []string `json:"changed"`
	StatusRole        string   `json:"status_role"`
	LegionLabelChange string   `json:"legion_label_change"`
	Labels            []string `json:"labels"`
}

func taskLifecyclePayloadOf(event dispatchEvent) (taskLifecyclePayload, error) {
	var payload taskLifecyclePayload
	err := json.Unmarshal(event.Payload, &payload)
	return payload, err
}

func (p taskLifecyclePayload) labelsTriageIssue() bool {
	return p.Status == "triage" && slices.Contains(p.Changed, "labels") && dispatch.CarriesLegionLabel(p.Labels)
}

func taskIssueParked(status string) bool {
	return dispatch.Parked(status) || status == "triage"
}

func (p taskLifecyclePayload) canChangeWork() bool {
	return p.LegionLabelChange == "removed" ||
		statusChanged("issue.updated", p.Changed) && (taskIssueParked(p.Status) || p.Status == "todo")
}

func (p taskLifecyclePayload) changesPriority() bool {
	return slices.ContainsFunc(p.Changed, func(field string) bool {
		return field == "priority" || field == "resolved_priority" || field == "priority_from"
	})
}

type taskIssueEventReader func(context.Context, string, int64) (json.RawMessage, bool, error)

func readTaskIssueEvent(ctx context.Context, read taskIssueEventReader, hint IssueHint) (dispatchEvent, bool, error) {
	raw, found, err := read(ctx, hint.Issue, hint.Event)
	if err != nil || !found {
		return dispatchEvent{}, found, err
	}
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return dispatchEvent{}, false, fmt.Errorf("decode Dispatch event %d: %w", hint.Event, err)
	}
	if event.ID != hint.Event || event.Seq != hint.Revision || event.Type != hint.Kind || event.IssueKey != hint.Issue {
		return dispatchEvent{}, false, fmt.Errorf("Dispatch event %d does not match the notification for %s at revision %d", hint.Event, hint.Issue, hint.Revision)
	}
	return event, true, nil
}

// ReadTaskIssueFact reads an actionable event by its stored identity before applying it.
func ReadTaskIssueFact(ctx context.Context, read taskIssueEventReader, hint IssueHint) (Fact, error) {
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("Dispatch event %d for %s at revision %d is unavailable", hint.Event, hint.Issue, hint.Revision)
	}
	return taskCloseFactOf(event)
}

// ReadTaskStopReached reads back the stop another issue's stop delivered to this one, by the stored
// identity its notification named, as the regular consumer reads every Dispatch fact back before it
// applies. Found is false where Dispatch does not store that event: the regular consumer drops such
// a notification, and so does the issue worker.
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
	event      int64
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
		return TaskCloseObservation{}, fmt.Errorf("Dispatch status event %d of %s is unavailable", source.EventID, snapshot.Issue)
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
	if !ok || closed.VerifiedCloseAt == nil || closed.Parent != parent.Issue {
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
	recorded    int64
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

// Event returns the id of the stored event of a failure that was read from the child's own log.
func (close TaskChildClose) Event() int64 { return close.event }

// ReadTaskChildFailures reads the failed results of the verified closed period that the child's record holds,
// also where that period ended before the revision `before`: the record has not taken the event that ended it.
// A failure that Dispatch withdrew before that revision is none.
func ReadTaskChildFailures(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error), local record.Issue, before int64) ([]TaskChildClose, error) {
	if local.Parent == nil || local.Tree == "" || claim.IsTreeRoot(local.Key, local.Tree) {
		return nil, nil
	}
	period := &TaskChildReopen{Hint: IssueHint{Issue: local.Key, Revision: before}, Issue: DispatchIssue{Key: local.Key, Parent: *local.Parent},
		project: local.Project, tree: local.Tree, generation: local.Generation, through: before - 1, recorded: local.LastDispatchSeq}
	err := period.readLastClosedPeriod(ctx, pages, local)
	return period.Failures, err
}

// ReadTaskChildReopen binds the authorized todo the snapshot names to the parent the child is recorded
// under and to the stored close before it. The snapshot's own parent task proves only that Dispatch binds
// the child to a task: a child that moved since is bound under another parent than the todo's. A snapshot
// with no parent task is of a child that lost its parent after the todo, which the caller has to prove.
func ReadTaskChildReopen(ctx context.Context, read taskIssueEventReader, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	snapshot dispatch.WorkflowSnapshot, local record.Issue,
) (*TaskChildReopen, error) {
	if !snapshot.Open || snapshot.Status != "todo" || snapshot.Parent != nil && snapshot.Parent.TaskKey == "" ||
		snapshot.People == nil || local.Key != snapshot.Issue || local.Project != snapshot.Project ||
		local.Parent == nil || *local.Parent == local.Key || !claim.KeyOfProject(snapshot.Project, *local.Parent) ||
		local.Tree == "" || claim.IsTreeRoot(local.Key, local.Tree) {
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
		return nil, fmt.Errorf("Dispatch todo event %d of %s is unavailable", source.EventID, local.Key)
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
	if err != nil || !change.Reopened || change.ParentChanged || fact.Parent != *local.Parent {
		return nil, err
	}
	recovered := &TaskChildReopen{Hint: IssueHint{Issue: fact.Key, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: true},
		Issue: fact, Change: change, project: local.Project, tree: local.Tree, generation: local.Generation, through: snapshot.Revision}
	if err := recovered.readLastClosedPeriod(ctx, pages, local); err != nil || len(recovered.Failures) == 0 && len(recovered.Retractions) == 0 {
		return nil, err
	}
	return recovered, nil
}

func (reopen *TaskChildReopen) readLastClosedPeriod(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error), local record.Issue) error {
	after := local.LastDispatchSeq
	if local.Status == record.DoneStatus {
		after = max(0, after-1)
	}
	boundary, err := reopen.readClosedPeriod(ctx, pages, after)
	if err == nil && !boundary && after > 0 {
		_, err = reopen.readClosedPeriod(ctx, pages, 0)
	}
	return err
}

func (reopen *TaskChildReopen) readClosedPeriod(ctx context.Context, pages func(context.Context, string, int64) (dispatch.EventPage, error),
	after int64,
) (bool, error) {
	var closedAt *time.Time
	var boundary bool
	endPeriod := func(seq int64) (taken bool) {
		closedAt = nil
		if taken = reopen.recorded == 0 || seq <= reopen.recorded; taken {
			boundary, reopen.Failures, reopen.Retractions = true, nil, nil
		}
		return taken
	}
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
				if endPeriod(event.Seq) && event.Seq < reopen.Hint.Revision && close.Parent == reopen.Issue.Parent && event.Actor.Kind != "" && event.Actor.ID != "" {
					closedAt = close.VerifiedCloseAt
				}
			case "issue.reopened":
				endPeriod(event.Seq)
			case "issue.updated":
				payload, err := taskLifecyclePayloadOf(event)
				if err != nil {
					return err
				}
				if slices.Contains(payload.Changed, "parent") || slices.Contains(payload.Changed, "closed_at") ||
					statusChanged(event.Type, payload.Changed) && payload.Status != record.DoneStatus {
					endPeriod(event.Seq)
				}
			}
		case "result.recorded", "result.retracted":
			if closedAt == nil && (event.Type != "result.retracted" || len(reopen.Failures) == 0) {
				return nil
			}
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			result := fact.(DispatchResultChanged)
			if !result.RecordsOwnCheck() || result.Check == "" || uuid.Validate(result.ResultID) != nil ||
				!commitid.Valid(result.Commit) || closedAt != nil && result.RecordedAt.Before(*closedAt) {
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
				reopen.Failures = append(reopen.Failures, TaskChildClose{event: event.ID, result: result, project: reopen.project,
					parent: reopen.Issue.Parent, tree: reopen.tree, generation: reopen.generation, through: reopen.through})
			}
		}
		return nil
	})
	return boundary, err
}

// ReadTaskIssueLifecycle takes the transition from the event Dispatch committed.
func ReadTaskIssueLifecycle(ctx context.Context, read taskIssueEventReader, hint IssueHint) (TaskIssueLifecycle, DispatchIssue, error) {
	if (hint.Kind != "issue.updated" && hint.Kind != "issue.closed") || (!hint.Lifecycle && !hint.ParentChanged) {
		return TaskIssueLifecycle{}, DispatchIssue{}, nil
	}
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil {
		return TaskIssueLifecycle{}, DispatchIssue{}, err
	}
	if !found {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("Dispatch event %d for %s at revision %d is unavailable", hint.Event, hint.Issue, hint.Revision)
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
	change := TaskIssueLifecycle{ParentChanged: slices.Contains(payload.Changed, "parent"), ClearedClose: slices.Contains(payload.Changed, "closed_at")}
	actor := dispatch.Actor(event.Actor)
	if payload.LegionLabelChange == "removed" {
		change.RemovedLabel = true
		// Dispatch lets only a person or the project's controller remove the label.
		change.Actor = record.StopActorOf(actor.Kind, actor.ID, personOf(actor) == "")
		return change, issue, nil
	}
	if !statusChanged(event.Type, payload.Changed) {
		return change, issue, nil
	}
	controller := payload.StatusRole == "controller"
	personOrController := personOf(actor) != "" || controller
	change.Actor = record.StopActorOf(actor.Kind, actor.ID, controller)
	// Dispatch names the managing parent only on the park of the child's active work that it verified
	// for that parent's proven session (DispatchIssue.ManagingParentPark), a move to backlog.
	change.ParentParked = issue.ManagingParentPark && payload.Status == "backlog"
	// Dispatch decides who may park an issue, so each park it accepted stops work, a session's too
	// (R36). The actor it keeps decides who may clear the stop.
	change.Parked = taskIssueParked(payload.Status)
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
// it: a lifecycle event (Lifecycle), an issue.stopped notice (Notice), a close (Close) or the
// withdrawal of a result of one of the issue's own checks (Retraction).
type TaskMissedEvent struct {
	Lifecycle  *TaskStopEvent
	Notice     *TaskStopNotice
	Close      *TaskMissedClose
	Retraction *TaskMissedRetraction
}

// At answers the id and the sequence of the stored event in the issue's own log.
func (e TaskMissedEvent) At() (id, seq int64) {
	switch {
	case e.Notice != nil:
		return e.Notice.Event, e.Notice.Fact.Seq
	case e.Close != nil:
		return e.Close.Event, e.Close.Fact.Seq
	case e.Retraction != nil:
		return e.Retraction.Event, e.Retraction.Fact.Seq
	}
	return e.Lifecycle.Hint.Event, e.Lifecycle.Hint.Revision
}

// TaskMissedClose is one stored issue.closed event.
type TaskMissedClose struct {
	Event int64
	Fact  DispatchIssue
}

// EndsWork says Dispatch verified the close, folded the issue into another or took a reasoned
// cancellation: each ends the issue's work, also where Dispatch binds the issue to a parent task.
func (c TaskMissedClose) EndsWork() bool {
	return c.Fact.VerifiedCloseAt != nil || c.Fact.FoldedCloseSeq != 0 || c.Fact.CancelledCloseSeq != 0
}

// TaskMissedRetraction is one stored result.retracted event of the issue's own check.
type TaskMissedRetraction struct {
	Event int64
	Fact  DispatchResultChanged
}

// ReadTaskMissedStops reads the issue's stored events after `after` through `through` and answers,
// in sequence order, each status move, each label removal, each close, each withdrawal of a result
// of its own checks and each issue.stopped notice. It drops none: the issue worker takes each at its
// own event (R36), so a stop it missed still ends the run that stop reached, and a later move
// resumes only what it resumes. A stored move to todo proves no run, so it outdates no notice: only
// a readmission the daemon proved does (settleStopReached).
//
// It also answers the parent that the last issue event of the interval names: nil where the interval
// holds no such event, and an empty key where that event names no parent.
func ReadTaskMissedStops(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (missed []TaskMissedEvent, parent *string, err error) {
	err = walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case StopReachedEventType:
			fact, err := decodeStopReached(event)
			if err != nil {
				return fmt.Errorf("decode the stop of %s at revision %d: %w", issue, event.Seq, err)
			}
			missed = append(missed, TaskMissedEvent{Notice: &TaskStopNotice{Event: event.ID, Fact: fact.(StopReached)}})
		case "issue.closed":
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return fmt.Errorf("decode the close of %s at revision %d: %w", issue, event.Seq, err)
			}
			closed := fact.(DispatchIssue)
			parent = &closed.Parent
			missed = append(missed, TaskMissedEvent{Close: &TaskMissedClose{Event: event.ID, Fact: closed}})
		case "result.retracted":
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return fmt.Errorf("decode the withdrawal of a result of %s at revision %d: %w", issue, event.Seq, err)
			}
			if result := fact.(DispatchResultChanged); result.RecordsOwnCheck() {
				missed = append(missed, TaskMissedEvent{Retraction: &TaskMissedRetraction{Event: event.ID, Fact: result}})
			}
		case "issue.updated":
			change, fact, err := decodeTaskIssueLifecycle(event)
			if err != nil {
				return err
			}
			parent = &fact.Parent
			if change.RemovedLabel || fact.StatusChanged {
				missed = append(missed, TaskMissedEvent{Lifecycle: &TaskStopEvent{Change: change, Issue: fact,
					Hint: IssueHint{Issue: issue, Kind: event.Type, Event: event.ID, Revision: event.Seq, Lifecycle: true}}})
			}
		}
		return nil
	})
	return missed, parent, err
}

// TaskIndependentRootEvent keeps an independent root's exact stored event and lifecycle decision.
type TaskIndependentRootEvent struct {
	Hint   IssueHint
	Fact   Fact
	Change TaskIssueLifecycle
}

// ReadTaskIndependentRootHistory reads a bounded interval without treating raw parents as child bindings.
// On a missing revision it returns the readable events as well, so safety custody can still be taken.
func ReadTaskIndependentRootHistory(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error),
	issue string, after, through int64,
) ([]TaskIndependentRootEvent, error) {
	var events []TaskIndependentRootEvent
	var incomplete error
	for after < through {
		start := after
		page, err := read(ctx, issue, after)
		if err != nil {
			return events, err
		}
		for _, raw := range page.Events {
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return events, &dispatch.EventLogError{Event: len(events) + 1, Err: err}
			}
			if event.Seq > through {
				break
			}
			if event.ID <= 0 || event.IssueKey != issue || event.Seq <= after {
				return events, &dispatch.EventLogError{Event: len(events) + 1, Seq: event.Seq,
					Err: fmt.Errorf("Dispatch returned an invalid event of %s after revision %d", issue, after)}
			}
			if event.Seq != after+1 && incomplete == nil {
				incomplete = &dispatch.EventLogError{Event: len(events) + 1, Seq: after + 1,
					Err: fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)}
			}
			after = event.Seq
			entry := TaskIndependentRootEvent{Hint: IssueHint{Issue: issue, Kind: event.Type, Event: event.ID, Revision: event.Seq}}
			if event.Type == "issue.updated" {
				change, fact, err := decodeTaskIssueLifecycle(event)
				if err != nil {
					return events, &dispatch.EventLogError{Event: len(events) + 1, Seq: event.Seq, Err: err}
				}
				entry.Change, entry.Fact, entry.Hint.ParentChanged = change, fact, change.ParentChanged
				entry.Hint.Lifecycle = change.Parked || change.RemovedLabel || change.Resumed || change.OwnTodo || change.SessionResume
			} else if IsIssueEvent(event.Type) || event.Type == "result.recorded" || event.Type == "result.retracted" {
				entry.Fact, err = taskCloseFactOf(event)
				if err != nil {
					return events, &dispatch.EventLogError{Event: len(events) + 1, Seq: event.Seq, Err: err}
				}
			} else if event.Type == StopReachedEventType {
				entry.Fact, err = decodeStopReached(event)
				if err != nil {
					return events, &dispatch.EventLogError{Event: len(events) + 1, Seq: event.Seq, Err: err}
				}
			}
			events = append(events, entry)
		}
		if after < through && (!page.More || page.Last != after || after == start) {
			return events, &dispatch.EventLogError{Event: len(events) + 1, Seq: after + 1,
				Err: fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)}
		}
	}
	return events, incomplete
}

// TaskIndependentRootProof pins the local identity and original todo across a closed-period read.
type TaskIndependentRootProof struct {
	Issue      string
	Project    string
	Tree       string
	Generation uint64
	Cursor     int64
	StoppedBy  string
	StopSeq    int64
	StopActor  string
	Todo       int64
	Parent     string
	ClosedAt   time.Time
	Close      TaskCloseObservation
	Recovery   TaskReopenRecovery
}

// Identifies reports whether the proof is of the root's own recorded run.
func (proof *TaskIndependentRootProof) Identifies(issue record.Issue) bool {
	return proof != nil && proof.Issue == issue.Key && proof.Project == issue.Project && proof.Tree == issue.Tree &&
		claim.IsTreeRoot(issue.Key, issue.Tree) && proof.Generation == issue.Generation
}

// ClosedAs reports whether the root's recorded verified close is the one the proof reopens.
func (proof *TaskIndependentRootProof) ClosedAs(issue record.Issue) bool {
	return issue.ClosedOnChecksAt != nil && proof.ClosedAt.Equal(*issue.ClosedOnChecksAt)
}

// Matches checks the exact local identity before any lifecycle or evidence write.
func (proof *TaskIndependentRootProof) Matches(issue record.Issue, actor string) bool {
	return proof.Identifies(issue) && proof.Cursor == issue.LastDispatchSeq &&
		proof.StoppedBy == issue.StoppedBy && proof.StopSeq == issue.StopSeq && proof.StopActor == actor
}

type taskIndependentRootProofKey struct{}

// WithTaskIndependentRootProof carries the pinned proof through the lifecycle transaction.
func WithTaskIndependentRootProof(ctx context.Context, proof *TaskIndependentRootProof) context.Context {
	return context.WithValue(ctx, taskIndependentRootProofKey{}, proof)
}

// TaskIndependentRootProofOf returns only the proof for this original authorized todo.
func TaskIndependentRootProofOf(ctx context.Context, issue string, revision int64) *TaskIndependentRootProof {
	proof, _ := ctx.Value(taskIndependentRootProofKey{}).(*TaskIndependentRootProof)
	if proof == nil || proof.Issue != issue || proof.Todo != revision || proof.Todo <= 0 {
		return nil
	}
	return proof
}

// ReadTaskIndependentRootRecovery selects the original eligible todo and its exact verified closed period.
func ReadTaskIndependentRootRecovery(local record.Issue, actor string, through int64, events []TaskIndependentRootEvent) (*TaskIndependentRootProof, error) {
	proof := &TaskIndependentRootProof{Issue: local.Key, Project: local.Project, Tree: local.Tree, Generation: local.Generation,
		Cursor: local.LastDispatchSeq, StoppedBy: local.StoppedBy, StopSeq: local.StopSeq, StopActor: actor}
	if !claim.IsTreeRoot(local.Key, local.Tree) || through <= local.LastDispatchSeq {
		return nil, fmt.Errorf("no independent-root recovery interval for %s", local.Key)
	}
	for _, event := range events {
		switch fact := event.Fact.(type) {
		case DispatchIssue:
			if fact.Type == "issue.closed" {
				if fact.VerifiedCloseAt == nil || proof.Close.Event != 0 {
					return nil, fmt.Errorf("a later or unverified close of %s prevents exact recovery at revision %d", local.Key, fact.Seq)
				}
				proof.Close = TaskCloseObservation{Event: event.Hint.Event, Fact: fact}
				proof.ClosedAt = *fact.VerifiedCloseAt
				proof.Recovery.CloseRevision, proof.Recovery.ClosedAt = fact.Seq, *fact.VerifiedCloseAt
				continue
			}
			if proof.Close.Event == 0 || !fact.StatusChanged && !event.Change.RemovedLabel {
				continue
			}
			change := event.Change
			if change.Parked || change.RemovedLabel || fact.StatusChanged && fact.Status != "todo" {
				proof.Todo, proof.Recovery.Hint = 0, IssueHint{}
			}
			if proof.Recovery.Reopen.Event == 0 && (change.Reopened ||
				change.Parked && change.ClearedClose) {
				proof.Recovery.Reopen = event.Hint
			}
			if proof.Recovery.Reopen.Event != 0 && proof.Todo == 0 && fact.HandedOver && fact.Status == "todo" &&
				(fact.DispatchUser() != "" || change.OwnTodo) {
				proof.Todo, proof.Parent = fact.Seq, fact.Parent
				proof.Recovery.Hint, proof.Recovery.Issue, proof.Recovery.Change = event.Hint, fact, change
			}
		case DispatchResultChanged:
			if proof.Close.Event == 0 || !fact.Retracted && fact.Verdict != "fail" {
				continue
			}
			if fact.ResultID == "" || fact.Check == "" || fact.RecordedAt.IsZero() || fact.RecordedAt.Before(proof.ClosedAt) {
				return nil, fmt.Errorf("Dispatch result of %s at revision %d has no complete closed-period receipt", local.Key, fact.Seq)
			}
			if fact.Retracted {
				proof.Recovery.Retractions = append(proof.Recovery.Retractions, TaskCloseObservation{Event: event.Hint.Event, Fact: fact})
			} else if fact.Verdict == "fail" && proof.Recovery.Reopen.Event == 0 {
				proof.Recovery.Failures = append(proof.Recovery.Failures, TaskCloseObservation{Event: event.Hint.Event, Fact: fact})
			}
		case StopReached:
			if fact.Seq >= proof.Todo {
				proof.Todo, proof.Recovery.Hint = 0, IssueHint{}
			}
		}
	}
	if proof.Close.Event == 0 || proof.Recovery.Reopen.Event == 0 || proof.Todo == 0 ||
		local.StopSeq > 0 && proof.Todo <= local.StopSeq {
		return nil, fmt.Errorf("the verified closed period of %s through revision %d has no eligible original todo", local.Key, through)
	}
	return proof, nil
}

// TaskReopenRecovery holds the stored authorized event and the failures in its preceding verified closed period.
type TaskReopenRecovery struct {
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

// ErrTaskRootMembershipChanged means the closed root's stored membership changed before recovery.
var ErrTaskRootMembershipChanged = errors.New("root membership changed after its verified close")

// ReadTaskReopenRecovery reads a complete issue history from the recorded close through the roster revision.
func ReadTaskReopenRecovery(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, cursor, through int64, closedAt time.Time) (TaskReopenRecovery, error) {
	recovered, err := ReadTaskReopenProgress(ctx, read, issue, cursor, through, closedAt)
	if err != nil {
		return TaskReopenRecovery{}, err
	}
	if recovered.Hint.Event == 0 {
		return TaskReopenRecovery{}, fmt.Errorf("Dispatch history of %s through revision %d has no authorized admission after reopen", issue, through)
	}
	return recovered, nil
}

// ReadTaskReopenProgress reads through the close-clearing event even if the root is still parked.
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
				return TaskReopenRecovery{}, fmt.Errorf("a later close of %s at revision %d supersedes its recorded close", issue, event.Seq)
			case event.Type == "issue.updated":
				change, fact, err := decodeTaskIssueLifecycle(event)
				if err != nil {
					return TaskReopenRecovery{}, err
				}
				if change.ParentChanged || fact.Parent != "" {
					return TaskReopenRecovery{}, fmt.Errorf("Dispatch history of %s at revision %d: %w", issue, event.Seq, ErrTaskRootMembershipChanged)
				}
				if change.Parked || change.RemovedLabel {
					recovered.Hint, recovered.Issue, recovered.Change = IssueHint{}, DispatchIssue{}, TaskIssueLifecycle{}
				}
				if !fact.StatusChanged {
					continue
				}
				hint := IssueHint{Issue: issue, Revision: event.Seq, Event: event.ID, Kind: event.Type, Lifecycle: true}
				if recovered.Reopen.Event == 0 {
					payload, err := taskLifecyclePayloadOf(event)
					if err != nil {
						return TaskReopenRecovery{}, err
					}
					authorized := personOf(dispatch.Actor(event.Actor)) != "" || payload.StatusRole == "controller"
					clearsClose := change.Reopened || authorized && taskIssueParked(payload.Status) && slices.Contains(payload.Changed, "closed_at")
					if !clearsClose {
						return TaskReopenRecovery{}, fmt.Errorf("status at revision %d of %s does not authorize reopening its verified close", event.Seq, issue)
					}
					recovered.Reopen = hint
				}
				if change.Resumed && fact.HandedOver {
					recovered.Hint, recovered.Issue, recovered.Change = hint, fact, change
				} else if !change.Parked && !change.RemovedLabel {
					return TaskReopenRecovery{}, fmt.Errorf("status at revision %d of %s does not continue its authorized reopen", event.Seq, issue)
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
	if recovered.Reopen.Event == 0 {
		return TaskReopenRecovery{}, fmt.Errorf("Dispatch history of %s through revision %d has no authorized reopen", issue, through)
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
		retraction.Check == failure.Check && retraction.Commit == failure.Commit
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

// ReadUnobservedTaskClose checks every revision between local verification and the current todo fact.
func ReadUnobservedTaskClose(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (TaskCloseObservation, error) {
	var verified TaskCloseObservation
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			if slices.Contains(payload.Changed, "parent") {
				return ErrTaskRootMembershipChanged
			}
		case "issue.closed":
			if verified.Event != 0 {
				return fmt.Errorf("a second close of %s at revision %d supersedes an unobserved verified close", issue, event.Seq)
			}
			fact, err := taskCloseFactOf(event)
			if err != nil {
				return err
			}
			closed := fact.(DispatchIssue)
			if closed.VerifiedCloseAt != nil && closed.Parent == "" {
				verified = TaskCloseObservation{Event: event.ID, Fact: closed}
			}
		}
		return nil
	})
	if err != nil {
		return TaskCloseObservation{}, err
	}
	return verified, nil
}

// HasUnobservedVerifiedClose checks verified closes with or without a parent and reads past parent edits.
func HasUnobservedVerifiedClose(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	var verified bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		if event.Type != "issue.closed" {
			return nil
		}
		fact, err := taskCloseFactOf(event)
		if err != nil {
			return err
		}
		verified = verified || fact.(DispatchIssue).VerifiedCloseAt != nil
		return nil
	})
	return verified, err
}

// TaskAdmissionSuperseded reports whether a later stored change displaced the admission event.
func TaskAdmissionSuperseded(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	return taskAdmissionSuperseded(ctx, read, issue, after, through, false)
}

// TaskRootStartSuperseded judges the start of an independent root's readmission: the daemon's own
// promotion and a raw-parent edit leave it standing, and a stop that reached the root displaces it.
func TaskRootStartSuperseded(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64) (bool, error) {
	return taskAdmissionSuperseded(ctx, read, issue, after, through, true)
}

func taskAdmissionSuperseded(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, rootStart bool) (bool, error) {
	var superseded bool
	err := walkTaskIssueRange(ctx, read, issue, after, through, func(event dispatchEvent) error {
		switch event.Type {
		case "issue.closed":
			superseded = true
		case StopReachedEventType:
			superseded = superseded || rootStart
		case "issue.updated":
			payload, err := taskLifecyclePayloadOf(event)
			if err != nil {
				return err
			}
			promoted := rootStart && payload.Status == "in_progress" && event.daemonActor()
			superseded = superseded || (statusChanged(event.Type, payload.Changed) && !promoted) ||
				!rootStart && slices.Contains(payload.Changed, "parent") || payload.LegionLabelChange != ""
		}
		return nil
	})
	return superseded, err
}

func walkTaskIssueRange(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, observe func(dispatchEvent) error) error {
	for after < through {
		start := after
		page, err := read(ctx, issue, after)
		if err != nil {
			return err
		}
		for _, raw := range page.Events {
			if after == through {
				return nil
			}
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return err
			}
			if event.ID <= 0 || event.IssueKey != issue || event.Seq != after+1 {
				return fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)
			}
			after = event.Seq
			if err := observe(event); err != nil {
				return err
			}
		}
		if after < through && (!page.More || page.Last != after || after == start) {
			return fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)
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
	for after < through {
		start := after
		page, err := read(ctx, issue, after)
		if err != nil {
			return nil, err
		}
		for _, raw := range page.Events {
			if after == through {
				break
			}
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return nil, err
			}
			if event.ID <= 0 || event.IssueKey != issue {
				return nil, fmt.Errorf("Dispatch returned event %d of %s while reading the closed period of %s", event.ID, event.IssueKey, issue)
			}
			if event.Seq != after+1 {
				return nil, fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)
			}
			after = event.Seq
			switch event.Type {
			case "issue.closed", "issue.updated":
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return nil, err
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
					continue
				}
				observed, err := taskRetractionOf(event)
				if err != nil {
					return nil, err
				}
				facts = removeRetractedTaskFailure(facts, observed.Fact.(DispatchResultChanged))
				facts = append(facts, observed)
			case "result.recorded":
				if !closed {
					continue
				}
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return nil, err
				}
				if fact.(DispatchResultChanged).Verdict == "fail" {
					facts = append(facts, TaskCloseObservation{Event: event.ID, Fact: fact})
				}
			}
		}
		if after < through && (!page.More || page.Last != after || after == start) {
			return nil, fmt.Errorf("Dispatch history of %s is unavailable at revision %d", issue, after+1)
		}
	}
	return facts, nil
}

func taskIssueHint(project string, message jetstream.Msg, outsideIssue func(string) bool) (IssueHint, bool, error) {
	subject := intakeSubject(project, message.Subject())
	key, _, named := subjectforms.IssueEventKey(subject)
	if !named || !projectIssueKey(key, project) && (outsideIssue == nil || !outsideIssue(key)) {
		return IssueHint{}, false, nil
	}
	var envelope envoyEnvelope
	if err := json.Unmarshal(message.Data(), &envelope); err != nil {
		return IssueHint{}, true, fmt.Errorf("read the Dispatch notification: %w", err)
	}
	if err := envelope.valid(); err != nil {
		return IssueHint{}, true, err
	}
	var event dispatchEvent
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		return IssueHint{}, true, fmt.Errorf("read the issue revision of the Dispatch notification: %w", err)
	}
	id, namesStored := dispatchEventNumber(envelope.EventID)
	if !namesStored || envelope.Source != "dispatch" || id != event.ID || event.IssueKey != key {
		return IssueHint{}, true, fmt.Errorf("the Dispatch notification does not name an event for %s", key)
	}
	hint := IssueHint{Issue: key, Revision: event.Seq, Event: id, Kind: event.Type}
	dependencySubject := strings.HasSuffix(subject, "."+report.TaskDependencyChangedEvent)
	if dependencySubject || event.Type == report.TaskDependencyChangedEvent {
		var dependency report.TaskDependencyWake
		if err := json.Unmarshal([]byte(envelope.Payload), &dependency); err != nil {
			return IssueHint{}, true, fmt.Errorf("read the affected issue of the Dispatch dependency notification: %w", err)
		}
		expected := "notifications.dispatch.issue." + dependency.Project + "." + dependency.IssueKey + "." + report.TaskDependencyChangedEvent
		if !projectIssueKey(key, dependency.Project) || dependency.Type != report.TaskDependencyChangedEvent ||
			event.Seq != 0 || subject != expected || intakeSubject(project, envelope.Topic) != expected {
			return IssueHint{}, true, fmt.Errorf("the Dispatch dependency notification does not name the affected issue %s", key)
		}
		hint.Reload = true
		return hint, true, nil
	}
	if event.Type == "" || event.Seq <= 0 {
		return IssueHint{}, true, fmt.Errorf("the Dispatch notification does not name an issue revision for %s", key)
	}
	switch event.Type {
	case report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent, "check.state_changed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		hint.Reload = true
	case "issue.updated", "issue.closed":
		payload, err := taskLifecyclePayloadOf(event)
		if err != nil {
			return IssueHint{}, true, fmt.Errorf("read the potential lifecycle change of %s: %w", key, err)
		}
		hint.ParentChanged = slices.Contains(payload.Changed, "parent")
		if event.Type == "issue.updated" {
			hint.Labelled = payload.labelsTriageIssue()
			hint.Lifecycle = payload.canChangeWork()
			hint.Priority = payload.changesPriority()
		}
	}
	return hint, true, nil
}

func (c *Consumers) handoffIssue(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, run consumerRun, progress *consumerProgress) bool {
	handoff := c.spec.HandoffIssue
	if handoff == nil {
		return false
	}
	hint, ours, err := taskIssueHint(c.spec.Project, message, c.spec.OutsideIssue)
	if !ours {
		return false
	}
	if err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: refused an invalid issue notification", message, "error", err)
		if c.spec.DispatchGap != nil {
			c.spec.DispatchGap()
		}
		if run.acknowledgeUnapplied(ctx, message, metadata, decodedMessage{}) {
			progress.settle(metadata, c.spec.Clock.Now())
		}
		return true
	}
	complete := func(err error) {
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logMessage(c.spec.Logger, slog.LevelWarn, "intake: the issue worker could not settle the notification", message,
				"issue", hint.Issue, "revision", hint.Revision, "event", hint.Event, "error", err)
			c.returnDispatchMessage(message, metadata)
			return
		}
		if run.acknowledgeUnapplied(ctx, message, metadata, decodedMessage{Source: "dispatch", EventID: DispatchEventID(hint.Event)}) {
			progress.settle(metadata, c.spec.Clock.Now())
		}
	}
	if !handoff(ctx, hint, complete) {
		c.returnDispatchMessage(message, metadata)
	}
	return true
}

func (c *Consumers) returnDispatchMessage(message jetstream.Msg, metadata *jetstream.MsgMetadata) {
	if err := message.NakWithDelay(c.spec.NakDelay); err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: could not return a Dispatch notification to JetStream", message, "error", err)
		return
	}
	eventline.NewDurableAck(logicalConsumer(metadata), message.Subject(), metadata, eventline.AckNak).Write()
}

type taskStreamGaps struct {
	mu          sync.Mutex
	first, last uint64
	wake        chan struct{}
}

func (g *taskStreamGaps) enqueue(first, last uint64) {
	g.mu.Lock()
	if g.first == 0 {
		g.first = first
	}
	g.last = last
	g.mu.Unlock()
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

func (c *Consumers) watchTaskStreamGaps(ctx context.Context, closed <-chan struct{}, gaps *taskStreamGaps) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-closed:
			return
		case <-gaps.wake:
		}
		gaps.mu.Lock()
		first, last := gaps.first, gaps.last
		gaps.first, gaps.last = 0, 0
		gaps.mu.Unlock()
		if first == 0 {
			continue
		}
		missing, err := c.taskStreamSequenceMissing(ctx, first, last)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.spec.Logger.Warn("intake: could not check for missing Dispatch stream sequences", "first", first, "last", last, "error", err)
		}
		if missing || err != nil {
			c.spec.DispatchGap()
		}
	}
}

func (c *Consumers) taskStreamSequenceMissing(ctx context.Context, first, last uint64) (bool, error) {
	stream, err := readNotificationStream(ctx, c.js)
	if err != nil {
		return false, err
	}
	state := stream.CachedInfo().State
	if state.FirstSeq > first {
		return true, nil
	}
	// A subject filter skips stored messages. Only missing stream sequences require a roster read.
	if state.NumDeleted == 0 {
		return false, nil
	}
	state, err = readDeletedSequences(ctx, stream)
	if err != nil {
		return false, err
	}
	return state.FirstSeq > first || state.NumDeleted > len(state.Deleted) ||
		slices.ContainsFunc(state.Deleted, func(sequence uint64) bool { return first <= sequence && sequence <= last }), nil
}

func (c *Consumers) checkTaskDispatchPosition(ctx context.Context) {
	if c.spec.HandoffIssue == nil || c.spec.DispatchGap == nil {
		return
	}
	stream, err := readNotificationStream(ctx, c.js)
	if err != nil {
		if ctx.Err() == nil {
			c.spec.Logger.Warn("intake: could not read the stream for the Dispatch consumers", "error", err)
		}
	} else {
		tail := stream.CachedInfo().State.LastSeq
		for i := range c.lanes {
			lane := &c.lanes[i]
			if !lane.dispatch {
				continue
			}
			name := lane.progress.name
			info, err := c.consumerInfo(ctx, name)
			if err != nil && ctx.Err() == nil {
				c.spec.Logger.Warn("intake: could not compare the Dispatch consumer with the stream", "consumer", name, "error", err)
			} else if err == nil && info.Delivered.Stream > tail {
				c.spec.Logger.Warn("intake: the Dispatch consumer position is beyond the stream", "consumer", name, "delivered", info.Delivered.Stream, "last", tail)
			}
		}
	}
	c.spec.DispatchGap()
}

func (c *Consumers) WatchTaskDispatchConnection(ctx context.Context) {
	connections := map[*nats.Conn]bool{c.js.Conn(): true}
	if names, ok := c.names.(*durableNames); ok {
		c.mu.Lock()
		lanes := slices.Clone(c.lanes)
		c.mu.Unlock()
		for _, lane := range lanes {
			if !lane.dispatch {
				continue
			}
			js, err := names.on(ctx, lane.consumer.CachedInfo().Name)
			if err != nil {
				c.spec.Logger.Warn("intake: could not observe the Dispatch consumer's connection", "consumer", lane.progress.name, "error", err)
				continue
			}
			connections[js.Conn()] = true
		}
	}
	var watchers sync.WaitGroup
	for conn := range connections {
		states := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
		watchers.Go(func() {
			defer conn.RemoveStatusListener(states)
			for {
				select {
				case <-ctx.Done():
					return
				case state, open := <-states:
					if !open || state == nats.CLOSED {
						return
					}
					c.checkTaskDispatchPosition(ctx)
				}
			}
		})
	}
	c.checkTaskDispatchPosition(ctx)
	watchers.Wait()
}

func (r consumerRun) acknowledgeTaskSource(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, failed bool) bool {
	if r.spec.HandoffIssue == nil {
		return acknowledged(message, metadata, r, failed)
	}
	hint := r.sourceIssueHint(decoded.Fact)
	if !projectIssueKey(hint.Issue, r.spec.Project) {
		return acknowledged(message, metadata, r, failed)
	}
	if !r.spec.HandoffIssue(ctx, hint, func(err error) {
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.returnTaskSource(message, metadata, err)
			return
		}
		acknowledged(message, metadata, r, failed)
	}) {
		r.returnTaskSource(message, metadata, nil)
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

func (r consumerRun) returnTaskSource(message jetstream.Msg, metadata *jetstream.MsgMetadata, cause error) {
	if cause != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not reconcile the issue affected by a retained event", message, "error", cause)
	}
	if err := message.NakWithDelay(r.spec.NakDelay); err != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not return the retained event to JetStream", message, "error", err)
		return
	}
	eventline.NewDurableAck(logicalConsumer(metadata), message.Subject(), metadata, eventline.AckNak).Write()
}
