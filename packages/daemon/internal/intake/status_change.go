package intake

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// StatusChange is what one event of an issue's Dispatch event log says about the issue's status:
// the event's sequence, whether the event changed the status, who made the event, and the marked
// status write that made it.
type StatusChange struct {
	Seq         int64
	Changed     bool
	Actor       dispatch.Actor
	DaemonActor bool
	WriteID     string
}

// Person is the Dispatch user who made the change, by the rule the decoder names its event's
// author by (DispatchIssue.PersonActor), "" where no person did.
func (c StatusChange) Person() string {
	return personOf(c.Actor)
}

func personOf(actor dispatch.Actor) string {
	if actor.Person() && actor.ID != "" {
		return actor.ID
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
	change := StatusChange{Seq: event.Seq, Actor: dispatch.Actor(event.Actor), DaemonActor: event.daemonActor()}
	if event.Type != "issue.updated" && event.Type != "issue.closed" {
		return change, nil
	}
	var issue struct {
		Changed []string `json:"changed"`
		WriteID string   `json:"write_id"`
	}
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return StatusChange{}, fmt.Errorf("decode the issue payload of Dispatch event %d: %w", event.Seq, err)
		}
	}
	change.WriteID = issue.WriteID
	change.Changed = statusChanged(event.Type, issue.Changed)
	return change, nil
}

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
