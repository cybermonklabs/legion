package record

import "strings"

// A stop actor names who made the stop that holds an issue (issues.stop_actor). Dispatch decides who
// may stop work; the actor decides who may clear the stop. Only a person or the project's controller
// clears a stop whose actor is not a session. A session clears only its own stop of a child
// (ResumeOwnStop), which is how a managing parent resumes a child it parked (R35).
const (
	// StopActorUnnamed is a stop recorded with no actor: one written before the actor was kept, or
	// by a stop path that names none. It reads as a stop no session made.
	StopActorUnnamed = ""
	// StopActorController is the project's controller (Dispatch's status_role controller).
	StopActorController = "controller"
	// StopActorDispatch is a stop the daemon took from a read of Dispatch's current facts, which show
	// that Dispatch accepted the move but not who made it. It reads as a stop no session made, so a
	// lost notification never lets a session clear a person's or the controller's stop.
	StopActorDispatch = "dispatch"
)

const sessionStopPrefix = "session:"

// StopActorOf names the actor of a Dispatch event that stopped an issue: "user:<id>" for a person,
// StopActorController for the project's controller, and "<kind>:<id>" for any other writer.
func StopActorOf(kind, id string, controller bool) string {
	switch {
	case kind == "user" && id != "":
		return "user:" + id
	case controller:
		return StopActorController
	case kind == "" || id == "":
		return StopActorDispatch
	}
	return kind + ":" + id
}

// SessionStop reports whether actor names a session, whose stop that session alone may clear.
func SessionStop(actor string) bool {
	return strings.HasPrefix(actor, sessionStopPrefix) && len(actor) > len(sessionStopPrefix)
}

// StopCause names what stopped an issue, for the reason a stop writes and for a reader of the
// record. It does not change what a stop does: every cause takes the same stop.
type StopCause string

const (
	// StopBacklog is a move of the issue to backlog, icebox or triage by a person or the
	// project's controller, its verification park included.
	StopBacklog StopCause = "backlog"
	// StopLabelRemoved is the removal of the issue's legion label.
	StopLabelRemoved StopCause = "label_removed"
	// StopCancelled is the close of the issue as cancelled.
	StopCancelled StopCause = "cancelled"
)

// StopInput names one issue a stop reaches, the source key that orders it, and what caused it.
// By names the stopped issue, possibly in another project, or Issue for a notice whose source is
// hidden. Source names the stopped issue in a text for a reader. BySeq is the sequence of the stop's
// event in By's event log, which for a hidden-source notice is the notice's own, or zero where the
// entry does not know it. Alone keeps the stop from what lies beneath Issue.
type StopInput struct {
	Issue  string
	By     string
	Source string
	Cause  StopCause

	BySeq int64

	// LeaveStatus is set when the caller owns the named issue's leave.
	LeaveStatus string

	// SparesIssue leaves the named issue itself unmarked, so the stop holds only what lies beneath
	// it. A managing parent's park of its child is one (R35): that parent may resume the child it
	// parked, which a mark on the child refuses, while R36 holds the open issues beneath the child.
	SparesIssue bool

	Alone bool
}

// StopSource names, in a text for a reader, the issue whose stop the record says holds key. A stop
// recorded under key itself is key's own, or that of an ancestor that Dispatch does not show.
func StopSource(key, by string) string {
	if by != key {
		return by
	}
	return key + " itself or an ancestor that Dispatch does not show"
}
