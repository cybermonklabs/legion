package intake

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// StatusChange is what one event of an issue's Dispatch event log says about the issue's status:
// the event's sequence, whether the event changed the status, who made the event, and the marked
// status write that made it.
type StatusChange struct {
	// Seq is the event's place in its issue's event log.
	Seq int64
	// Changed is true for an issue.closed, and for an issue.updated whose payload.changed holds
	// "status" (statusChanged, the rule the decoder reads the same event by). Every other event is
	// false: a comment, a message, a document version, a claim, an issue.created, and an
	// issue.updated that moved other fields. Dispatch leaves changed out of an event whose write
	// moved no field (its IssueEventPayload carries the list with omitzero), so a write of the
	// status the issue already shows is false too.
	Changed bool
	// Actor is who Dispatch names as the author of the event.
	Actor dispatch.Actor
	// DaemonActor is true when the daemon made the event, by the rule the decoder applies to the
	// same event (DispatchIssue.DaemonActor): the actor is the session of the event's issue that
	// dispatch.DaemonSession names. The set-back's check passes over the daemon's own changes.
	DaemonActor bool
	// WriteID is the UUID of the marked status write that made the event, as the decoder reads it
	// on the same event (DispatchIssue.WriteID): the issue's `write_id` on an issue.updated or an
	// issue.closed, empty on every other event and on the event of every other write. The outbox's
	// recovery read of a next change's todo looks for its own write's UUID among them.
	WriteID string
	// StatusRights is the event's status_rights, as the decoder reads it on the same event
	// (DispatchIssue.StatusRights): Dispatch judged the writer of this status change on a child.
	StatusRights bool
}

// Person is the Dispatch user who made the change, by the rule the decoder names its event's
// author by (DispatchIssue.PersonActor), "" where no person did.
func (c StatusChange) Person() string {
	return personOf(c.Actor)
}

// Session is the session that made the change, by the rule the decoder names its event's session
// by (DispatchIssue.ActorSession): "" for a person, a person's own session among them, for the
// daemon's own change and for Dispatch itself.
func (c StatusChange) Session() string {
	if c.Actor.Kind != "session" || c.Actor.ActsFor != "" || c.DaemonActor {
		return ""
	}
	return c.Actor.ID
}

// personOf is the person actor names as an event's author: a user actor with an id, or a session
// that acts for its person (dispatch.Actor.ActsFor), as Dispatch counts it.
func personOf(actor dispatch.Actor) string {
	switch {
	case actor.Person() && actor.ID != "":
		return actor.ID
	case actor.Kind == "session":
		return actor.ActsFor
	}
	return ""
}

// StatusChangeOf reads one event of an issue's Dispatch event log, as dispatch.Client.EventsAfter
// serves it. The outbox reads the events after a set-back's sequence with it, so that the set-back
// never writes over a later status change. Only a status change counts for that check: a comment,
// a message or the daemon's own reason post moves the sequence and changes no status. An event
// that does not decode as a Dispatch event, or an issue.updated or issue.closed whose payload does
// not decode, is an error, because a log the daemon cannot read tells it nothing it can act on.
func StatusChangeOf(raw json.RawMessage) (StatusChange, error) {
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return StatusChange{}, fmt.Errorf("decode Dispatch event: %w", err)
	}
	change := StatusChange{Seq: event.Seq, Actor: event.actor(), DaemonActor: event.daemonActor()}
	if event.Type != "issue.updated" && event.Type != "issue.closed" {
		return change, nil
	}
	var issue struct {
		Changed      []string `json:"changed"`
		WriteID      string   `json:"write_id"`
		StatusRights bool     `json:"status_rights"`
	}
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return StatusChange{}, fmt.Errorf("decode the issue payload of Dispatch event %d: %w", event.Seq, err)
		}
	}
	change.WriteID, change.StatusRights = issue.WriteID, issue.StatusRights
	change.Changed = statusChanged(event.Type, issue.Changed)
	return change, nil
}

// statusChanged is the one rule of whether a Dispatch event of type typ, whose payload's changed
// list is changed, changed its issue's status: an issue.closed, or an issue.updated whose changed
// holds "status". StatusChangeOf reads an event of the log by it, and the decoder reads an event of
// the stream by it (DispatchIssue.StatusChanged), so the workflow and the outbox's set-back judge
// one event alike. An issue.updated with no changed list says false: Dispatch sends none for a write
// that moved no field, and an event of an older Dispatch carries none. An issue.closed says true
// whatever its payload carries.
func statusChanged(typ string, changed []string) bool {
	return typ == "issue.closed" || typ == "issue.updated" && slices.Contains(changed, "status")
}

// FirstStatusChange is the first event of events, an issue's Dispatch event log after some
// sequence as dispatch.Client.EventsAfter serves it, that changed the issue's status and that the
// daemon made where byDaemon is true, or that it did not make where byDaemon is false
// (StatusChange.DaemonActor); nil for none. An acceptance or a close answered KEY_COMMITTED asks
// it for the daemon's change, to tell whether its own status write is among what its key
// committed (a close settles its documents in a transaction of its own first): under the issue's
// lock no other write of the daemon's changes that issue's status. An acceptance whose record has
// not taken the status Dispatch shows, and the outbox's set-back, ask it for a person's or a
// session's move. An event it cannot read is StatusChangeOf's error.
func FirstStatusChange(events []json.RawMessage, byDaemon bool) (*StatusChange, error) {
	for _, raw := range events {
		change, err := StatusChangeOf(raw)
		if err != nil {
			return nil, err
		}
		if change.Changed && change.DaemonActor == byDaemon {
			return &change, nil
		}
	}
	return nil, nil
}

// NewestStatusChange is the last event of events, a page of an issue's Dispatch event log as
// dispatch.Client.EventsAfter serves it, oldest first, at or below sequence upTo, that changed the
// issue's status (StatusChange.Changed), whoever made it; nil for none. The page ascends
// (EventsAfter checks that it does), so the walk stops at the first event whose sequence
// (StatusChange.Seq) is above upTo: what the log holds past upTo is not the status a listing at
// upTo shows. Every event after the change it answers, up to upTo, changed no status: a comment, a
// message, or an issue.updated of another field. The boot listing's preparation asks it whose
// write the status a listing shows is, by the change's WriteID and Seq, and who made it, by its
// DaemonActor.
//
// An event it cannot read (StatusChangeOf) at or below upTo is an error, since a change after it
// is unknown: a *dispatch.EventLogError that names the event's place in the page and its sequence,
// and wraps StatusChangeOf's error. Such an event's sequence is read alone to place it against
// upTo.
func NewestStatusChange(events []json.RawMessage, upTo int64) (*StatusChange, error) {
	var newest *StatusChange
	for i, raw := range events {
		change, err := StatusChangeOf(raw)
		if err != nil {
			var event struct {
				Seq int64 `json:"seq"`
			}
			// EventsAfter serves no event whose seq does not decode, and one that did not would
			// stay at sequence 0, at or below upTo, and be this error all the same.
			_ = json.Unmarshal(raw, &event)
			if event.Seq > upTo {
				break
			}
			return nil, &dispatch.EventLogError{Event: i + 1, Seq: event.Seq, Err: fmt.Errorf("decode Dispatch event %d of %d: %w", i+1, len(events), err)}
		}
		if change.Seq > upTo {
			break
		}
		if change.Changed {
			newest = &change
		}
	}
	return newest, nil
}

// StatusChangeTo is a status change of an issue's Dispatch event log (StatusChange) with the status
// the event leaves the issue at, which StatusChange does not carry.
type StatusChangeTo struct {
	StatusChange
	Status string
}

// NewestStatusChangeTo is the newest event of events, an issue's Dispatch event log after some
// sequence as dispatch.Client.EventsAfter serves it, oldest first, that changed the issue's status,
// whoever made it (NewestStatusChange over the whole page), with the status that event leaves the
// issue at, as walkIssueEvents gives it for the issue event of the same sequence; nil for none.
// StatusChange carries no status, so the two reads of the same events are paired by sequence. The
// outbox asks it of the events after a set-back it finishes without writing (the daemon's
// finishUnwritten), to tell whether the newest move is a person's move to an accepted status. An
// event either read cannot decode is that read's error.
func NewestStatusChangeTo(events []json.RawMessage) (*StatusChangeTo, error) {
	change, err := NewestStatusChange(events, math.MaxInt64)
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

// NeedsEventLog says whether the fact's preparation reads the issue's Dispatch event log: a
// person's approval that may queue its parked root (MayQueueHandover) and that carries a sequence
// to place it by in that log (Mark.Seq). A review from a read that carries no sequence cannot be
// placed, and reads no log. The daemon's preparation reads the log for such a fact and sets what it
// shows (WithStatusChange), so this method is the one rule for which approvals read the log.
func (a DispatchArtifact) NeedsEventLog() bool {
	return a.MayQueueHandover() && a.Mark.Seq > 0
}

// WithStatusChange is the fact with StatusChangedSeq set from events, the issue's Dispatch event
// log as dispatch.Client.EventsAfter serves it from sequence 0, oldest first: the sequence of the
// first issue event after the approval (Mark.Seq) that changed the issue's status, 0 when none did
// (statusChangedAfter). It is for a fact that needs the log (NeedsEventLog), whose Mark.Seq places
// the approval in it. A log the daemon cannot decode is an error, with the fact unchanged.
func (a DispatchArtifact) WithStatusChange(events []json.RawMessage) (DispatchArtifact, error) {
	changed, err := statusChangedAfter(events, a.Mark.Seq)
	if err != nil {
		return a, err
	}
	a.StatusChangedSeq = changed
	return a, nil
}

// statusChangedAfter is the sequence of the first issue event after seq, in an issue's Dispatch
// event log as dispatch.Client.EventsAfter serves it from sequence 0, oldest first, that changed
// the issue's status; 0 when no event after seq changed it. The issue events are the ones
// walkIssueEvents gives, each carrying the issue's status as the event leaves it; every other
// event (a comment, a claim, a review) is passed over. The status at seq is the status of the
// last issue event at or before it, and an issue event after seq changes the status when it
// carries another status than the issue event before it. When no issue event stands at or before
// seq, the first one after it sets the status the later ones are compared with, and is no change
// itself. For a log walkIssueEvents cannot read, it returns the walk's *dispatch.EventLogError,
// since a log the daemon cannot read cannot say the status stayed.
//
// The walk reads the log from sequence 0 because an event carries the status it leaves, not the
// one it found: no event after seq says what the status was at seq, and the walk tells a change
// by comparing each issue event's status with the issue event before it.
func statusChangedAfter(events []json.RawMessage, seq int64) (int64, error) {
	status, known := "", false
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return 0, err
		}
		if event.Seq > seq && known && event.Status != status {
			return event.Seq, nil
		}
		status, known = event.Status, true
	}
	return 0, nil
}

// StatusUnchangedThrough requires a complete log through end and no status move after seq.
func StatusUnchangedThrough(events []json.RawMessage, seq, end int64, status string) (bool, error) {
	_, changed, err := StatusTransitionAt(events, seq, status)
	if err != nil || !changed {
		return false, err
	}
	if err := completeHistoryThrough(events, end); err != nil {
		return false, err
	}
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return false, err
		}
		if event.Status == "" {
			return false, fmt.Errorf("issue event %d omitted its status", event.Seq)
		}
	}
	after, err := statusChangedAfter(events, seq)
	return after == 0, err
}

// StatusTransitionAt reads the status before the delivered issue event at seq, and verifies that
// the log contains that event at the expected status. An incomplete log cannot decide a write.
func StatusTransitionAt(events []json.RawMessage, seq int64, status string) (string, bool, error) {
	if err := completeHistoryThrough(events, seq); err != nil {
		return "", false, err
	}
	var prior string
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			return "", false, err
		}
		if event.Seq == seq {
			if prior == "" || event.Status != status {
				return "", false, fmt.Errorf("event %d has no prior status or does not show %q", seq, status)
			}
			return prior, prior != status, nil
		}
		if event.Seq > seq {
			break
		}
		prior = event.Status
	}
	return "", false, fmt.Errorf("event %d is absent from the issue history", seq)
}

func completeHistoryThrough(events []json.RawMessage, end int64) error {
	want := int64(1)
	for _, raw := range events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return err
		}
		if event.Seq != want {
			return fmt.Errorf("issue history is missing sequence %d", want)
		}
		if event.Seq == end {
			return nil
		}
		want++
	}
	return fmt.Errorf("issue history is missing sequence %d", want)
}

// ParentAt reconstructs an omitted parent from a complete event history without attributing a
// newer observation to the delivered event. An omission whose change list cannot rule out a
// parent move cannot establish the parent.
func ParentAt(events []json.RawMessage, seq int64, key, eventType, status string) (string, error) {
	if err := completeHistoryThrough(events, seq); err != nil {
		return "", err
	}
	parent, known := "", false
	for _, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return "", err
		}
		if event.Seq > seq {
			break
		}
		if !IsIssueEvent(event.Type) {
			continue
		}
		var issue struct {
			Key     string          `json:"key"`
			Parent  json.RawMessage `json:"parent"`
			Changed json.RawMessage `json:"changed"`
			Status  string          `json:"status"`
		}
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return "", err
		}
		if event.IssueKey != key || issue.Key != key || event.Seq == seq && event.Type != eventType {
			return "", fmt.Errorf("issue event %d does not match %s", event.Seq, key)
		}
		if issue.Parent != nil {
			var value *string
			if err := json.Unmarshal(issue.Parent, &value); err != nil {
				return "", err
			}
			parent, known = "", true
			if value != nil {
				if !claim.IsIssueKey(*value) {
					return "", fmt.Errorf("issue event %d has invalid parent %q", event.Seq, *value)
				}
				parent = *value
			}
		} else {
			var changed []string
			if len(issue.Changed) == 0 || string(issue.Changed) == "null" || json.Unmarshal(issue.Changed, &changed) != nil || slices.Contains(changed, "parent") {
				known = false
			}
		}
		if event.Seq == seq {
			if !known {
				return "", fmt.Errorf("issue event %d cannot establish its omitted parent", event.Seq)
			}
			if issue.Status != status {
				return "", fmt.Errorf("issue event %d does not show status %q", seq, status)
			}
			return parent, nil
		}
	}
	return "", fmt.Errorf("issue event %d is absent from the history", seq)
}

// ParentUnchangedThrough proves that no later issue event moved the delivered event's parent.
func ParentUnchangedThrough(events []json.RawMessage, seq, end int64, key, eventType, status, parent string) (bool, error) {
	if err := completeHistoryThrough(events, end); err != nil {
		return false, err
	}
	at, err := ParentAt(events, seq, key, eventType, status)
	if err != nil {
		return false, err
	}
	if at != parent {
		return false, fmt.Errorf("event %d does not match %s's parent", seq, key)
	}
	for _, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return false, err
		}
		if event.Seq <= seq || !IsIssueEvent(event.Type) {
			continue
		}
		var issue struct {
			Key     string          `json:"key"`
			Parent  json.RawMessage `json:"parent"`
			Changed json.RawMessage `json:"changed"`
		}
		if event.IssueKey != key || json.Unmarshal(event.Payload, &issue) != nil || issue.Key != key {
			return false, fmt.Errorf("issue event %d does not match %s", event.Seq, key)
		}
		if issue.Parent != nil {
			var next *string
			if err := json.Unmarshal(issue.Parent, &next); err != nil {
				return false, err
			}
			if ParentKey(next) != parent {
				return false, nil
			}
			continue
		}
		var changed []string
		if len(issue.Changed) == 0 || string(issue.Changed) == "null" || json.Unmarshal(issue.Changed, &changed) != nil || slices.Contains(changed, "parent") {
			return false, fmt.Errorf("issue event %d cannot prove its parent", event.Seq)
		}
	}
	return true, nil
}

// IssueActorAt proves the writer of the exact issue event from its ordered Dispatch history.
func IssueActorAt(events []json.RawMessage, seq int64, key, eventType, status, parent string) (dispatch.Actor, bool, error) {
	if err := completeHistoryThrough(events, seq); err != nil {
		return dispatch.Actor{}, false, err
	}
	for _, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.Actor{}, false, err
		}
		if event.Seq != seq {
			continue
		}
		var issue struct {
			Key    string          `json:"key"`
			Status string          `json:"status"`
			Parent json.RawMessage `json:"parent"`
		}
		if event.Type != eventType || !IsIssueEvent(event.Type) || event.IssueKey != key || json.Unmarshal(event.Payload, &issue) != nil || issue.Key != key || issue.Status != status {
			return dispatch.Actor{}, false, fmt.Errorf("event %d does not match issue %s", seq, key)
		}
		if issue.Parent != nil {
			var at *string
			if err := json.Unmarshal(issue.Parent, &at); err != nil || ParentKey(at) != parent {
				return dispatch.Actor{}, false, fmt.Errorf("event %d does not match %s's parent", seq, key)
			}
		}
		actor := event.actor()
		if actor.Kind != "user" && actor.Kind != "session" && actor.Kind != "system" || (actor.Kind == "user" || actor.Kind == "session") && actor.ID == "" {
			return dispatch.Actor{}, false, fmt.Errorf("event %d of %s does not identify its writer", seq, key)
		}
		return actor, event.daemonActor(), nil
	}
	return dispatch.Actor{}, false, fmt.Errorf("event %d of %s is missing", seq, key)
}
