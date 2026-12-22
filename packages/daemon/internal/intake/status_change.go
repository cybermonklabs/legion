package intake

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	// StatusRights, StatusRole and PersonScoped belong to the same event as Actor, never to a later
	// read of the issue: Dispatch's mark that it authorized the change, `controller` where the
	// change's session is the project's proven status controller, and its word that a person made
	// the event (DispatchIssue.PersonScoped).
	StatusRights bool
	StatusRole   string
	PersonScoped bool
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
	// PreviousStatus is the status an issue.closed event replaced, where Dispatch recorded it.
	PreviousStatus string
	// BearerPerson comes only from the credential stamp on a Dispatch status event.
	// It is derived by the decoder, not read from a serialized StatusChange.
	BearerPerson string `json:"-"`
}

// Person is the person who wrote the event, named directly by a user actor or proved by
// Dispatch's status stamp on a bearer write. It is empty when the event names no person.
func (c StatusChange) Person() string {
	if c.BearerPerson != "" {
		return c.BearerPerson
	}
	return personOf(c.Actor)
}

// ByPerson reports a user or a proved personal bearer, even if its event names no person.
func (c StatusChange) ByPerson() bool {
	return !c.DaemonActor && (c.Actor.Person() || c.PersonScoped || c.BearerPerson != "")
}

// personOf is the person actor names as an event's author: only a user actor with an id is one.
func personOf(actor dispatch.Actor) string {
	if actor.Person() && actor.ID != "" {
		return actor.ID
	}
	return ""
}

func sessionOf(actor dispatch.Actor, daemon bool, bearerPerson string) string {
	if actor.Kind == "session" && !daemon && bearerPerson == "" {
		return actor.ID
	}
	return ""
}

// statusEventPayload is the part of an issue event needed to read its status change and author.
type statusEventPayload struct {
	Changed        []string `json:"changed"`
	WriteID        string   `json:"write_id"`
	PreviousStatus string   `json:"previous_status"`
	StatusRights   bool     `json:"status_rights"`
	StatusRole     string   `json:"status_role"`
	PersonScoped   bool     `json:"by_person"`
	StatusByPerson bool     `json:"status_by_person"`
	ClosedByPerson bool     `json:"closed_by_person"`
}

// bearerPerson is the owner Dispatch proved made this status change with their own credential.
// A session's owner alone is not proof. Older personal closes carry only closed_by_person.
func (p statusEventPayload) bearerPerson(event dispatchEvent, changed, daemonActor bool) string {
	if changed && !daemonActor && event.Actor.Kind == "session" &&
		(p.StatusByPerson || event.Type == "issue.closed" && p.ClosedByPerson) {
		return event.Actor.Owner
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
	var issue statusEventPayload
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &issue); err != nil {
			return StatusChange{}, fmt.Errorf("decode the issue payload of Dispatch event %d: %w", event.Seq, err)
		}
	}
	change.WriteID = issue.WriteID
	change.StatusRights, change.StatusRole, change.PersonScoped = issue.StatusRights, issue.StatusRole, issue.PersonScoped
	change.Changed = statusChanged(event.Type, issue.Changed)
	change.BearerPerson = issue.bearerPerson(event, change.Changed, change.DaemonActor)
	if event.Type == "issue.closed" {
		change.PreviousStatus = issue.PreviousStatus
	}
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

// CuesAncestorsRead says whether an issue event changes what the close of each issue above it
// reads, for a recorded child and a foreign one alike.
func CuesAncestorsRead(typ string, statusChanged, parentChanged bool) bool {
	return typ == "issue.created" || statusChanged || parentChanged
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

// TakeStatusSource gives the daemon's own write no StatusMoveSeq, since its live event proves no
// move either.
func (f *DispatchIssue) TakeStatusSource(source StatusChange) {
	f.StatusRights, f.DaemonActor, f.StatusSourced, f.StatusSourceSeq = source.StatusRights, source.DaemonActor, true, source.Seq
	f.ActorSession, f.PersonActor, f.PersonScoped = sessionOf(source.Actor, source.DaemonActor, source.BearerPerson), source.Person(), source.PersonScoped
	f.Requester = statusRequester(f.StatusSession(), source.StatusRole)
	if f.Status == record.DoneStatus {
		f.PreviousStatus = source.PreviousStatus
	}
	if !source.DaemonActor && (source.ByPerson() || source.StatusRights || f.Requester != "") {
		f.StatusMoveSeq = source.Seq
	}
	if source.WriteID != "" {
		f.WriteID, f.WriteSeq = source.WriteID, source.Seq
	}
}

func statusRequester(session, role string) claim.Role {
	if session != "" && role == string(claim.RoleController) {
		return claim.RoleController
	}
	return ""
}

func (f DispatchIssue) ChildTodo() bool {
	return f.Status == "todo" && f.Parent != ""
}

// StatusSession is the session that wrote the status this fact shows as an agent: ActorSession,
// and "" where Dispatch says a person made the event (PersonScoped), whose bearer it records as a
// session. Every reader that asks whether a session or a person moved the issue asks it here.
func (f DispatchIssue) StatusSession() string {
	if f.PersonScoped {
		return ""
	}
	return f.ActorSession
}

// UnprovenChildTodo says a session set this child to todo and Dispatch did not authorize it. Only
// the author of the status counts (StatusChanged, StatusSourced): an edit's event names its editor,
// and Dispatch marks no edit.
func (f DispatchIssue) UnprovenChildTodo() bool {
	return f.ChildTodo() && (f.StatusChanged || f.StatusSourced) && f.StatusSession() != "" && !f.StatusRights
}

func (f DispatchIssue) ArchitectStatus() bool {
	return f.StatusRights && f.StatusSession() != "" && f.Requester != claim.RoleController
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
