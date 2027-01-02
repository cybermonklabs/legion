package intake

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type StatusChange struct {
	Seq                int64
	Changed            bool
	TodoAfterStop      int64
	Actor              dispatch.Actor
	DaemonActor        bool
	Requester          claim.Role
	CancelledCloseSeq  int64
	FoldedCloseSeq     int64
	StatusRole         claim.Role
	ManagingParentPark bool
	Parks              bool
}

func (c StatusChange) Person() string {
	return personOf(c.Actor)
}

func personOf(actor dispatch.Actor) string {
	if actor.Person() && actor.ID != "" {
		return actor.ID
	}
	return ""
}

func StatusChangeOf(raw json.RawMessage) (StatusChange, error) {
	event, _, err := decodeHistoryEventThrough(raw, math.MaxInt64)
	if err != nil {
		return StatusChange{}, fmt.Errorf("decode Dispatch event: %w", err)
	}
	return statusChangeOfEvent(event.dispatchEvent)
}

func statusChangeOfEvent(event dispatchEvent) (StatusChange, error) {
	change := StatusChange{Seq: event.Seq, Actor: event.Actor.Actor, DaemonActor: event.daemonActor()}
	if event.Type != "issue.updated" && event.Type != "issue.closed" {
		return change, nil
	}
	var issue struct {
		Changed       []string              `json:"changed"`
		Status        string                `json:"status"`
		Close         issueCloseDisposition `json:"close"`
		StatusRole    string                `json:"status_role"`
		TodoAfterStop int64                 `json:"todo_after_stop"`
	}
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return StatusChange{}, fmt.Errorf("decode the issue payload of Dispatch event %d: %w", event.Seq, err)
		}
	}
	change.TodoAfterStop = event.personTodoAfterStop(issue.Status, issue.TodoAfterStop)
	change.Changed = statusChanged(event.Type, issue.Changed) || change.TodoAfterStop != 0
	change.CancelledCloseSeq = event.cancelledCloseSeq(issue.Status, issue.Close)
	change.FoldedCloseSeq = event.foldedCloseSeq(issue.Status, issue.Close)
	if change.Actor.Kind == "session" && !change.DaemonActor {
		change.StatusRole = sessionStatusRole(change.Actor.ID, change.Changed, issue.StatusRole)
		change.ManagingParentPark = change.Actor.ID != "" && change.Changed && issue.StatusRole == managingParentStatusRole
	}
	change.Requester = statusRequester(event, change.Changed, issue.StatusRole)
	return change, nil
}

func sessionStatusRole(session string, moved bool, role string) claim.Role {
	if session == "" || !moved || role != string(claim.RoleController) {
		return ""
	}
	return claim.RoleController
}

// statusRequester names the controller as the author of a status change that Dispatch marked
// status_role controller, when the controller's own session wrote it.
func statusRequester(event dispatchEvent, changed bool, role string) claim.Role {
	if changed && role == string(claim.RoleController) && event.Actor.Kind == "session" &&
		event.Actor.ID != "" && !event.daemonActor() {
		return claim.RoleController
	}
	return ""
}

func statusChanged(typ string, changed []string) bool {
	return typ == "issue.closed" || typ == "issue.updated" && slices.Contains(changed, "status")
}

func NewestStatusChange(events []json.RawMessage, upTo int64) (*StatusChange, error) {
	var newest *StatusChange
	for i, raw := range events {
		event, within, err := decodeHistoryEventThrough(raw, upTo)
		if err != nil {
			return nil, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if !within {
			break
		}
		change, err := statusChangeOfEvent(event.dispatchEvent)
		if err != nil {
			return nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if change.Changed {
			newest = &change
		}
	}
	return newest, nil
}

// NewestParkUpTo is the newest status change up to upTo that moved the issue into a parked status
// (TaskIssueParked) from a status outside them, with prior as the status the issue stood at before
// the first of events, and the stored event of that change. The issue's creation among events sets
// the status it stood at to the status it was created at, as existingHoldOf reads it. It is nil
// where the issue stands outside the parked statuses by upTo, or where each change into one up to
// upTo came from another parked status: Dispatch's stop rule stops work only at a move into a parked
// status from outside them (api/core issue_stop_fanout.go stopCauseOf), so a later move between two
// of them names neither the park nor its mover. An issue created at triage and moved to backlog is
// such a move. The change it answers is marked Parks.
func NewestParkUpTo(events []json.RawMessage, prior string, upTo int64) (*StatusChange, json.RawMessage, error) {
	var park *StatusChange
	var stored json.RawMessage
	parked := TaskIssueParked(prior)
	for i, raw := range events {
		change, err := StatusChangeOf(raw)
		var moved struct {
			Type    string `json:"type"`
			Payload struct {
				Status string `json:"status"`
			} `json:"payload"`
		}
		if err == nil {
			var head struct {
				Type string `json:"type"`
			}
			if err = json.Unmarshal(raw, &head); err == nil && (change.Changed || head.Type == "issue.created") {
				err = json.Unmarshal(raw, &moved)
			}
		}
		if err != nil {
			var event struct {
				Seq int64 `json:"seq"`
			}
			_ = json.Unmarshal(raw, &event)
			if event.Seq > upTo {
				break
			}
			return nil, nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if change.Seq > upTo {
			break
		}
		if moved.Type == "issue.created" {
			parked = TaskIssueParked(moved.Payload.Status)
			continue
		}
		if !change.Changed {
			continue
		}
		now := TaskIssueParked(moved.Payload.Status)
		switch {
		case !now:
			park, stored = nil, nil
		case !parked:
			change.Parks = true
			park, stored = &change, raw
		}
		parked = now
	}
	return park, stored, nil
}

type StatusChangeTo struct {
	StatusChange
	Status string
}

func NewestStatusChangeUpTo(events []json.RawMessage, upTo int64) (*StatusChangeTo, error) {
	change, err := NewestStatusChange(events, upTo)
	if err != nil || change == nil {
		return nil, err
	}
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return nil, err
		}
		if event.Seq == change.Seq {
			return &StatusChangeTo{StatusChange: *change, Status: event.Status}, nil
		}
	}
	return nil, fmt.Errorf("Dispatch event %d changed the issue's status, and the issue events of its page hold no event of that sequence", change.Seq)
}

// TodoPeriodOpenedUpTo is the sequence of the event that opened the todo the issue stands at by upTo:
// its newest status change up to upTo where that change is to todo, or else its creation at todo.
// It is 0 where the issue does not stand at todo by upTo.
func TodoPeriodOpenedUpTo(events []json.RawMessage, upTo int64) (int64, error) {
	change, err := NewestStatusChangeUpTo(events, upTo)
	if err != nil || change != nil {
		if change != nil && change.Status == "todo" {
			return change.Seq, err
		}
		return 0, err
	}
	for event, err := range walkIssueStatusHistory(events, upTo, false) {
		if err != nil {
			return 0, err
		}
		if event.Seq > upTo {
			break
		}
		if event.Type == issueCreatedType && event.Status == "todo" {
			return event.Seq, nil
		}
	}
	return 0, nil
}

// StoppedBetween reports whether the event log parks the issue or takes its legion label after after and before before.
func StoppedBetween(events []json.RawMessage, after, before int64) (bool, error) {
	for i, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return false, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if event.Type != "issue.updated" || event.Seq <= after || event.Seq >= before {
			continue
		}
		change, _, err := decodeTaskIssueLifecycle(event)
		if err != nil {
			return false, &dispatch.EventLogError{Event: i + 1, Err: err}
		}
		if change.Parked || change.RemovedLabel {
			return true, nil
		}
	}
	return false, nil
}

// StopNoticeBetween reports whether the event log holds a stop notice (issue.stopped) after after and
// up to upTo.
func StopNoticeBetween(events []json.RawMessage, after, upTo int64) (bool, error) {
	for i, raw := range events {
		event, within, err := decodeHistoryEventThrough(raw, upTo)
		if err != nil {
			return false, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if !within {
			break
		}
		if event.Type == StopReachedEventType && event.Seq > after {
			return true, nil
		}
	}
	return false, nil
}

// StatusReachedBetween is the sequence of the first issue event after after and up to upTo that shows
// the issue at status, or 0 where none does. It reads each event's sequence before it decodes the
// event: it decodes no event at or before after, and it ends at the first event past upTo, so a
// malformed event past upTo fails no scan.
func StatusReachedBetween(events []json.RawMessage, after, upTo int64, status string) (int64, error) {
	for event, err := range walkIssueEventsWhere(events, &eventBounds{after: after, upTo: upTo}) {
		if err != nil {
			return 0, err
		}
		if event.Status == status {
			return event.Seq, nil
		}
	}
	return 0, nil
}

func (a DispatchArtifact) NeedsEventLog() bool {
	return a.MayQueueHandover() && a.Mark.Seq > 0
}

func (a DispatchArtifact) WithStatusChange(events []json.RawMessage) (DispatchArtifact, error) {
	through := int64(math.MaxInt64)
	if a.Issue != nil && a.Issue.LastSeq > 0 {
		through = a.Issue.LastSeq
	}
	changed, err := statusChangedAfter(events, a.Mark.Seq, through)
	if err != nil {
		return a, err
	}
	a.StatusChangedSeq = changed
	return a, nil
}

func statusChangedAfter(events []json.RawMessage, seq, through int64) (int64, error) {
	status, known := "", false
	for event, err := range walkIssueStatusHistory(events, through, false) {
		if err != nil {
			return 0, err
		}
		if event.Seq > seq && known && (event.Status != status || event.TodoAfterStop != 0) {
			return event.Seq, nil
		}
		status, known = event.Status, true
	}
	return 0, nil
}
