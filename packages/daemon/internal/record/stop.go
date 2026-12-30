package record

import (
	"strings"
	"sync/atomic"
)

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

var RecheckController atomic.Pointer[func(session string) bool]

func ControllerRechecked(session string) bool {
	recheck := RecheckController.Load()
	return recheck == nil || (*recheck)(session)
}

// StopActorOf names the actor of a Dispatch event that stopped an issue: "user:<id>" for a person,
// StopActorController for the project's controller, and "<kind>:<id>" for any other writer.
func StopActorOf(kind, id string, controller bool) string {
	switch {
	case kind == "user" && id != "":
		return "user:" + id
	case controller && ControllerRechecked(id):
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
	// StopBacklog is a move of the issue to backlog, icebox or triage that Dispatch accepted, by a
	// person, the project's controller or a session, the controller's verification park included.
	StopBacklog StopCause = "backlog"
	// StopLabelRemoved is the removal of the issue's legion label.
	StopLabelRemoved StopCause = "label_removed"
	// StopCancelled is the close of the issue as cancelled.
	StopCancelled StopCause = "cancelled"
)

// HiddenAncestor stands for the stopped issue in a stop whose source Dispatch does not show this
// daemon. It is no issue key, so such a stop acts as the stop of an issue of another project does. The
// record stores it, and a text that names the source of a stop prints it, so it keeps these words.
//
// Two ancestors that Dispatch does not show are one source to ClaimStopSeen, since no notice tells
// them apart. A notice of one of them that is applied after a newer notice of the other is not taken,
// where that of a named ancestor would be. If a person's todo has lifted the newer stop by then, the
// issue is not held again.
const HiddenAncestor = "an ancestor that Dispatch does not show"

// StopInput names one issue a stop reaches, the issue whose stop it is, and what caused it. By may
// name an issue of another project, which is why it is a key rather than a record, or HiddenAncestor.
// Actor names who made the stop where the caller knows it (a stop actor, as MarkStoppedBy takes it),
// so that a session's stop the custody write marked keeps that session's name; empty names none.
type StopInput struct {
	Issue string
	By    string
	Cause StopCause

	// BySeq is the Dispatch sequence of By's own event that made the stop, in By's own project: the
	// by_seq Dispatch's notice of the stop carries to each open descendant of By. For HiddenAncestor
	// it is the sequence of the notice in this issue's own log. A stop that knows it claims (issue,
	// By, BySeq) on each issue it marks or releases, so the same stop reaching an issue again by
	// another route applies nothing there. Zero where the entry does not know it.
	BySeq int64

	// LeaveStatus is set when the caller owns the named issue's leave.
	LeaveStatus string

	// SparesIssue leaves the named issue itself unmarked, so the stop holds only what lies beneath
	// it. A managing parent's park of its child is one (R35): that parent may resume the child it
	// parked, which a mark on the child refuses, while R36 holds the open issues beneath the child.
	SparesIssue bool

	Alone bool

	Actor string
}
