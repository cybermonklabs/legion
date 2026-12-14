package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// issueOfOwnProject is the project step of every route that writes an issue's status for its
// caller (set_status, release_children, rerun_child). Each route takes it before it reads or writes
// anything of the issue, and the step makes no Dispatch call of its own. A key that is no issue key
// is refused 400 INVALID_ISSUE. An issue of another Dispatch project than the daemon's is refused
// 403 ISSUE_OF_ANOTHER_PROJECT, and the refusal names the issue, its project and the daemon's
// project. This is the rule the Dispatch consumer reads an event's key with (intake's
// projectIssueKey): the consumer drops every event of another project, so no record of this daemon
// follows such an issue, and its status is not this daemon's to write. A server given no Dispatch
// project (a test's) takes every issue key as its own (ownDispatchIssue).
func (s *server) issueOfOwnProject(w http.ResponseWriter, r *http.Request, key string) bool {
	if !claim.IsIssueKey(key) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", fmt.Sprintf("%q is not a Dispatch issue key", key))
		return false
	}
	if !s.ownDispatchIssue(key) {
		project, _, _ := strings.Cut(key, "-")
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT", fmt.Sprintf(
			"%s is an issue of the Dispatch project %s, and this daemon runs the Dispatch project %s, so it does not write the status of %s. Nothing was read or written for any issue of this request.",
			key, project, s.dispatchProject, key))
		return false
	}
	return true
}

// statusWriteLanded, statusWriteNotLanded and statusWriteUnsettled are the messages
// setDispatchStatus logs, one line per status write: the first for a write Dispatch took; the
// second for a write that never lands, because Dispatch's refusal settled it (sendOwnWrite drops
// its row) or the route sent no status write (its read before the write failed, or another write
// holds its reading); and the third for a write whose answer left it unsettled
// (ownWriteUnsettled), which may have landed: a 5xx, an answer lost or naming no key back,
// KEY_COMMITTED, which shows only that an earlier request under its key committed, and every
// other answer that keeps the write's row. The production check reads the first by its message.
// None holds an apostrophe, so a log filter quotes it plainly.
const (
	statusWriteLanded    = "api: a route wrote an issue status in Dispatch for its caller"
	statusWriteNotLanded = "api: a route did not write an issue status in Dispatch for its caller"
	statusWriteUnsettled = "api: a route cannot tell whether an issue status it asked Dispatch to write for its caller was written"
)

// statusWriteRoute is a route that writes an issue's status in Dispatch for its caller
// (setDispatchStatus): its name, which the write's log line and its key name, its answer texts,
// which say what its caller does next, and whether its reading is the caller's sequence alone.
type statusWriteRoute struct {
	// name is the route's operation: set_status, release_children or rerun_child.
	name string
	// changed is the text of the route's 409 ISSUE_CHANGED for the write at reading, whose sequence
	// is not the issue's last_seq: Dispatch refused the write, settling it, or, for a route whose
	// reading is its caller's (callersReading), the route's read of Dispatch showed another sequence
	// and no write was sent.
	changed func(reading dispatch.Issue) string
	// held is the route's 409 ISSUE_CHANGED text when another write's row holds the reading,
	// rather than Dispatch refusing a status request. A route with partial writes uses it to
	// disclose those writes; nil takes heldStatusWriteRefusal and the route's retry guidance.
	held func(reading dispatch.Issue) string
	// unsettled is the route's text for the write at reading whose answer left it unsettled
	// (ownWriteUnsettled): why says what Dispatch answered and that the write may have landed. A
	// route with partial writes uses it to disclose those writes; nil takes why and the route's
	// retry guidance (unsettledStatusWriteRetry).
	unsettled func(reading dispatch.Issue, why string) string
	// callersReading is a route whose reading is a sequence its caller gave and no read of
	// Dispatch's: setDispatchStatus reads the issue first, and writes only at a sequence Dispatch
	// shows (set_status).
	callersReading bool
}

// setStatusRoute is set_status, the controller's and the operator's status write. Its reading is
// the caller's expectedSequence alone, and one that is not the issue's last_seq is answered
// ISSUE_CHANGED: the route's read of Dispatch shows another sequence and no write is sent, or
// Dispatch refuses the write. The issue changed after the caller's reading at it, or the reading is
// no sequence of the issue, one above the last_seq among them. Its text names both causes.
var setStatusRoute = statusWriteRoute{name: "set_status", callersReading: true, changed: func(reading dispatch.Issue) string {
	return fmt.Sprintf("The status write of %[1]s at sequence %[2]d did not land: %[2]d is not %[1]s's last_seq in Dispatch, "+
		"because %[1]s changed after the reading at that sequence or %[2]d is not a sequence of %[1]s. "+
		"Dispatch showed another sequence before the write, or refused the write, so nothing was written. "+
		"Read %[1]s again (dispatch api --path /api/v1/issues/%[1]s), decide again, and call with its last_seq.", reading.Key, reading.LastSeq)
}}

// rerunChildRoute is rerun_child, whose reading is its own read of the child in the request.
var rerunChildRoute = statusWriteRoute{name: "rerun_child", changed: func(reading dispatch.Issue) string {
	return fmt.Sprintf("%s changed in Dispatch after this rerun read it at sequence %d, so nothing was written. Read it again and call rerun_child again.",
		reading.Key, reading.LastSeq)
}}

// heldStatusWriteRefusal is why an issue's status write was not sent when another write's row
// holds its reading. It speaks only of that issue: a release may already have written another
// child. The route adds its own accounting and retry guidance.
func heldStatusWriteRefusal(reading dispatch.Issue) string {
	return fmt.Sprintf("Another status write holds %s at sequence %d. No status request was sent and no new write intent was recorded for %s at that reading. "+
		"The daemon may post a fence message so a later reading can advance; a writer still in flight is left alone.",
		reading.Key, reading.LastSeq, reading.Key)
}

// unsettledStatusWriteWhy is why a status write of reading's issue to status, whose answer cause left
// it unsettled (ownWriteUnsettled), is answered as it is: the write may have landed, so the text
// claims neither that Dispatch refused it nor that nothing was written. It speaks only of that
// issue: a release may already have written another child. The route adds its own accounting and
// retry guidance.
func unsettledStatusWriteWhy(reading dispatch.Issue, status string, cause error) string {
	return fmt.Sprintf("Dispatch's answer to the status write of %s to %s at sequence %d leaves it unsettled (%v), so the write may have landed.",
		reading.Key, status, reading.LastSeq, cause)
}

// unsettledStatusWriteRetry is the next step a route's caller takes after a write of reading's
// issue that may have landed: read the issue again before deciding again. The write's row stands
// at the reading, so the same call at the same reading, where Dispatch still shows that reading,
// sends the same write again under the row's key (sendOwnWrite), and Dispatch's keyed layer
// answers how the first one ended. Where the first write landed, Dispatch shows the issue past
// that reading, so set_status's own read answers first that the issue changed.
func unsettledStatusWriteRetry(reading dispatch.Issue, route string) string {
	return fmt.Sprintf(" Read %s again before you decide again; the same %s call at the same reading, where Dispatch still shows that reading, sends the same write again under its key.",
		reading.Key, route)
}

// statusWriteCaller is who a status write is made for, as the write's log line names it. Only
// callerOf builds one, from the grant the request was made with, so every status write names the
// identity that minted its grant and never the grant's id, which is the bearer of its calls and is
// never logged (credential.Grant.ID).
type statusWriteCaller struct{ name string }

// callerOf is the caller a grant names: `operator` for a controller grant the operator's bearer
// minted, `controller session <session>` for one a controller session minted (as controllerActor
// tells the two apart), and `<role> claim <token>` for a claim's grant, `architect claim <token>`
// on the architect routes.
func callerOf(grant credential.Grant) statusWriteCaller {
	switch {
	case grant.Operator:
		return statusWriteCaller{operatorCaller}
	case grant.Controller:
		return statusWriteCaller{controllerSessionCaller(grant.Session)}
	default:
		return statusWriteCaller{string(grant.Role) + " claim " + string(grant.Claim)}
	}
}

// setDispatchStatus is the one status write of the routes that write an issue's status in Dispatch
// for a caller (set_status, release_children, rerun_child). It writes as the daemon, fenced on
// reading, the issue as the caller decided the status on it (dispatch.Client.SetStatusAtKeyed), so
// a change Dispatch recorded after that reading, a person's move among them, is refused rather than
// written over. It returns the issue as Dispatch answered the write, which applyOwnStatusWrite
// applies to the record. requester and person are who asked the route for the write
// (ownWriteAsker for set_status, the architect with no person for the architect routes).
//
// Dispatch records the write as the daemon's, so before the write the route records it with who
// asked (record.Store.RecordOwnWriteAsker) at the reading's sequence, under a fresh Idempotency-Key
// (ownWriteKey), in a transaction of its own that commits before the write goes, and sends the
// write under that key. A route whose reading is its caller's number (statusWriteRoute's
// callersReading) first reads the issue, and records and writes nothing unless Dispatch shows it
// at that sequence: so every row stands at a sequence Dispatch showed, which no write's events
// straddle, and a read that names no sequence proves nothing and is answered as another sequence.
// The issue's first real event past the reading takes the row (intake's
// takeOwnWriteAsker): the route's own fact, which says who asked already, or the write's event as
// the Dispatch consumer delivers it, which then takes the row's asker. So the record names the
// asker whichever of the two applies first. A landed write keeps on its row the sequence Dispatch
// answered it at, and an event that comes while the write still waits on its answer waits for it
// (sendOwnWrite). A server with no store (a test's) records nothing.
//
// A row that stands at the reading is never written over, however old: its write may have landed
// with its answer lost, and its event may still be on its way. A row of the same write, the same
// status asked by the same asker (record.OwnWriteAsker.SameWrite), is a route asking again for it,
// a retry of a write that did not settle among them: the write goes again under the row's key, and
// Dispatch's keyed layer answers how the first one ended, or runs it now if it never ran. Any other
// row is a write that may still land, so the route answers 409 ISSUE_CHANGED as Dispatch would,
// sends no status write and records no row of its own; where that row's writer in this daemon's
// registry no longer waits on Dispatch, it first posts the row's fence message (fenceHeldWrite), so the
// caller's next read of the issue is past that reading. Dispatch's answer reads as a verdict
// (dispatch.VerdictOf). Its refusal deletes the row only where it settles that the row's write
// never lands: the refusal of the request that recorded the row, its write's first, or a refusal
// its key's stored answer replays; a fresh refusal of a write sent again proves nothing of the
// first request, whose key Dispatch may no longer hold, and KEY_REUSED proves nothing of the key's
// own request. Every other answer — a 5xx, a lost answer, KEY_COMMITTED — keeps the row, since the
// write may have landed.
//
// A reading at no sequence (below 1) is refused 500 STATUS_WRITE_UNFENCED and nothing is written:
// Dispatch takes a write with no expected_sequence as unfenced, so no route may send one. A read of
// a caller's reading that fails is answered 502 with the read's code, or DISPATCH_FAILED where it
// names none, in words that name that read: no status write was sent, so nothing was written. A
// read at another sequence is answered 409 ISSUE_CHANGED. A refusal of Dispatch that settles the
// write, one whose row sendOwnWrite drops, is answered as a write that never lands: an
// ISSUE_CHANGED as 409 ISSUE_CHANGED with the route's own text, since its caller reads again
// rather than sending the same request again, and any other refusal as 502 with Dispatch's code,
// or DISPATCH_FAILED where it names none, and its message. Every other answer leaves the write
// unsettled (ownWriteUnsettled): a 5xx, an answer lost or naming no key back, a refusal that
// settles nothing of the row's first request, KEY_COMMITTED. That write may have landed, so its
// answer says so, claims neither that Dispatch refused it nor that nothing was written, and tells
// the caller to read the issue again before deciding again, since the same call at the same
// reading, where Dispatch still shows that reading, sends the same write again under its key: 502
// with Dispatch's code, or DISPATCH_FAILED where it names none, and 409 ISSUE_CHANGED for an
// ISSUE_CHANGED, each naming the issue, the status and Dispatch's answer. Among them,
// KEY_COMMITTED says only that an earlier request under the write's key committed, which does not
// show whether its status was written, so its text claims neither. A record of the asker that
// fails is answered 500 RECORD_UNAVAILABLE, and nothing is written. Every write leaves one line in
// the log, naming the route, the issue, the status, the caller and the sequence it was fenced on:
// statusWriteLanded for a write Dispatch took, statusWriteUnsettled with the code and the error
// for a write whose answer left it unsettled, and statusWriteNotLanded with the code and the error
// for a write that never lands or was never sent. A test's seam (Options.StatusWriteRead) is told
// of the write between the reading and the record of its asker.
func (s *server) setDispatchStatus(w http.ResponseWriter, r *http.Request, route statusWriteRoute, caller statusWriteCaller, reading dispatch.Issue, status string,
	requester claim.Role, person string) (dispatch.Issue, bool) {
	named := []any{"route", route.name, "issue", reading.Key, "status", status, "caller", caller.name, "sequence", reading.LastSeq}
	answerFailure := func(httpStatus int, code, message string) (dispatch.Issue, bool) {
		s.writeFailure(w, r, httpStatus, code, message)
		return dispatch.Issue{}, false
	}
	// logged logs err under msg with Dispatch's code, or DISPATCH_FAILED where it names none, and
	// answers that code and Dispatch's answer, nil where err carries none.
	logged := func(msg string, err error) (string, *dispatch.Error) {
		code := "DISPATCH_FAILED"
		var answer *dispatch.Error
		if errors.As(err, &answer) {
			code = cmp.Or(answer.Code, code)
			s.log.Warn(msg, append(named, "code", code, "error", answer.Message)...)
		} else {
			s.logRequestFailure(r, err, msg, append(named, "code", code)...)
		}
		return code, answer
	}
	// answerUnsettled answers err, Dispatch's answer that left the write unsettled
	// (ownWriteUnsettled): the write may have landed and its row stands, so neither its line nor
	// its answer says that Dispatch refused it or that nothing was written. KEY_COMMITTED says what
	// it alone shows in a sentence of its own; every unsettled answer then takes the route's
	// accounting and retry guidance.
	answerUnsettled := func(err error) (dispatch.Issue, bool) {
		code, answer := logged(statusWriteUnsettled, err)
		httpStatus := http.StatusBadGateway
		why := unsettledStatusWriteWhy(reading, status, err)
		switch code {
		case dispatch.IdempotencyKeyCommitted:
			why = fmt.Sprintf("Dispatch answered the status write of %s to %s %s: an earlier request under its key committed, which alone does not show whether the status was written: %s.",
				reading.Key, status, code, strings.TrimSuffix(answer.Message, "."))
		case "ISSUE_CHANGED":
			httpStatus = http.StatusConflict
		}
		if route.unsettled != nil {
			return answerFailure(httpStatus, code, route.unsettled(reading, why))
		}
		return answerFailure(httpStatus, code, why+unsettledStatusWriteRetry(reading, route.name))
	}
	// answerRefused answers refusal, Dispatch's refusal that settles the write (sendOwnWrite dropped
	// its row): the write never lands, so nothing was written.
	answerRefused := func(refusal *dispatch.Error) (dispatch.Issue, bool) {
		s.log.Warn(statusWriteNotLanded, append(named, "code", refusal.Code, "error", refusal.Message)...)
		if refusal.Code == "ISSUE_CHANGED" {
			return answerFailure(http.StatusConflict, "ISSUE_CHANGED", route.changed(reading))
		}
		return answerFailure(http.StatusBadGateway, cmp.Or(refusal.Code, "DISPATCH_FAILED"),
			fmt.Sprintf("Dispatch refused the status write of %s to %s: %s", reading.Key, status, refusal.Message))
	}
	if reading.LastSeq < 1 {
		message := fmt.Sprintf("the status write of %s to %s names no Dispatch reading to fence on (sequence %d), so nothing was written", reading.Key, status, reading.LastSeq)
		s.logFailure(statusWriteNotLanded, append(named, "code", "STATUS_WRITE_UNFENCED", "error", message)...)
		return answerFailure(http.StatusInternalServerError, "STATUS_WRITE_UNFENCED", message)
	}
	if s.dispatch == nil {
		s.logFailure(statusWriteNotLanded, append(named, "code", "DISPATCH_UNAVAILABLE", "error", "Dispatch is unavailable")...)
		return answerFailure(http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
	}
	if route.callersReading {
		shown, err := s.dispatch.IssueRow(r.Context(), reading.Key)
		switch {
		case err != nil:
			// The read failed, so no status write was sent.
			code, _ := logged(statusWriteNotLanded, err)
			return answerFailure(http.StatusBadGateway, code,
				fmt.Sprintf("the Dispatch read of %s before its status write to %s failed, so nothing was written: %v", reading.Key, status, err))
		case shown.LastSeq != reading.LastSeq:
			s.log.Warn(statusWriteNotLanded, append(named, "code", "ISSUE_CHANGED", "error", fmt.Sprintf("Dispatch shows %s at sequence %d", reading.Key, shown.LastSeq))...)
			return answerFailure(http.StatusConflict, "ISSUE_CHANGED", route.changed(reading))
		}
	}
	if s.statusWriteRead != nil {
		s.statusWriteRead(r.Context(), route.name, reading.Key)
	}
	var held *ownWriteHeld
	var unsettled *ownWriteUnsettled
	var refusal *dispatch.Error
	written, err := s.sendOwnWrite(r.Context(), reading, record.OwnWriteAsker{Issue: reading.Key, ReadingSeq: reading.LastSeq, Status: status,
		Requester: requester, Person: person, Operation: ownWriteKey(route.name, reading.Key)})
	switch {
	case err == nil:
		s.log.Info(statusWriteLanded, named...)
		return written, true
	case errors.Is(err, errOwnWriteUnrecorded):
		s.logRequestFailure(r, err, statusWriteNotLanded, append(named, "code", "RECORD_UNAVAILABLE")...)
		return answerFailure(http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("could not record who asked for the status write of %s to %s, so nothing was written; retry", reading.Key, status))
	case errors.As(err, &held):
		s.fenceHeldWrite(r.Context(), held.held, named)
		s.log.Warn(statusWriteNotLanded, append(named, "code", "ISSUE_CHANGED", "error", err.Error())...)
		var message string
		if route.held != nil {
			message = route.held(reading)
		} else {
			message = heldStatusWriteRefusal(reading) + fmt.Sprintf(" Read %s again, decide again, and call %s again.", reading.Key, route.name)
		}
		return answerFailure(http.StatusConflict, "ISSUE_CHANGED", message)
	// Every error of sendOwnWrite that is not Dispatch's settling refusal leaves the write
	// unsettled: an error that carries no answer of Dispatch's says nothing of the write either.
	case errors.As(err, &unsettled) || !errors.As(err, &refusal):
		return answerUnsettled(err)
	}
	return answerRefused(refusal)
}

// errOwnWriteUnrecorded is sendOwnWrite's error where the write's row could not be recorded, so
// nothing was sent.
var errOwnWriteUnrecorded = errors.New("could not record the row of the status write")

// ownWriteHeld is the error of a status write the daemon did not send because another write's row
// holds its reading (held): a write that may still land, whose asker no other write may take. A
// held row with no issue is one another transaction recorded while this write's insert waited on
// it (record.Store.RecordOwnWriteAsker), which names nothing to fence.
type ownWriteHeld struct{ held record.OwnWriteAsker }

func (e *ownWriteHeld) Error() string {
	if e.held.Issue == "" {
		return "another status write was recorded at that reading beside this one, and may still land"
	}
	return fmt.Sprintf("the status write of %s to %s at sequence %d, for %s, holds that reading and may still land",
		e.held.Issue, e.held.Status, e.held.ReadingSeq, cmp.Or(e.held.Person, string(e.held.Requester), "the daemon itself"))
}

// ownWriteUnsettled is sendOwnWrite's error where Dispatch's answer leaves the write unsettled, so
// its row stands: an answer that settles nothing (dispatch.Unsettled), a transport failure among
// them; KEY_COMMITTED (dispatch.Committed); and a refusal that settles nothing of the row's first
// request, a fresh refusal of a write sent again under its standing row's key or KEY_REUSED. The
// write may have landed. It wraps Dispatch's answer, so a reader still takes its code
// (dispatch.Error).
type ownWriteUnsettled struct{ err error }

func (e *ownWriteUnsettled) Error() string { return e.err.Error() }

func (e *ownWriteUnsettled) Unwrap() error { return e.err }

// fenceHeldWrite posts the fence of held (fenceOwnWrite), the write whose row holds the reading of
// a route's status write that setDispatchStatus refuses, where held's writer in this daemon's
// registry no longer waits on Dispatch's answer: held's write was never sent, or
// its answer settled nothing, and nothing else need move the issue past its reading. Without the
// fence each later call read the issue at that same reading and was refused again, for ever. After
// it, held has landed before the fence or never lands, and the caller's next read of the issue is
// past the reading. The fence is a message, no status write, and it changes no row: held's row
// stands with its asker, for its write's event to take or for the issue's event log to settle
// (intake.SettleOwnWrites). A writer still in flight is left to its answer, and a held row that
// names no issue names nothing to fence. A fence that cannot be posted is logged, and the next call
// at that reading posts it again.
func (s *server) fenceHeldWrite(ctx context.Context, held record.OwnWriteAsker, named []any) {
	if held.Issue == "" || s.ownWrites().Active(held.Operation) {
		return
	}
	named = append(named, "held", held.Status, "requester", cmp.Or(held.Person, string(held.Requester)), "operation", held.Operation)
	if err := s.fenceOwnWrite(ctx, held); err != nil {
		s.log.Warn("api: could not post the fence of a status write that holds a refused route's reading; the next call at that reading posts it again",
			append(named, "error", err)...)
		return
	}
	s.log.Info("api: a route refused at a reading another status write holds posted that write's fence; a read of the issue is now past it", named...)
}

// sendOwnWrite makes write, a status write fenced on reading that a caller asked for, as
// setDispatchStatus states it: it records write's row before the write goes (recordOwnWrite), or
// takes the row of the same write that stands at the reading (record.OwnWriteAsker.SameWrite), and
// sends the write under that row's key (dispatch.Client.SetStatusAtKeyed), answering the issue as
// Dispatch answered it. The write is in flight in this daemon's registry (store.InFlight) from
// before its row is recorded until its answer is kept, so an event of its issue that would take
// its asker waits for that answer, and a route refused at its reading posts no fence of it
// meanwhile (fenceHeldWrite). A landed write keeps on its row the sequence Dispatch answered it at
// (landOwnWrite), which bounds its events, before the route applies its own fact. Dispatch's
// refusal deletes the row (dropOwnWrite) only where it settles that the row's write never lands:
// a Refused verdict, but KEY_REUSED, of the request that recorded the row, or one its key's stored
// answer replays; that refusal is answered as it is. Every other answer keeps the row, since the
// write may have landed, and is answered wrapped in an *ownWriteUnsettled, so the row and the
// caller's words follow one rule. It answers errOwnWriteUnrecorded, wrapped, and an
// *ownWriteHeld, where it sent no status write. setDispatchStatus and an acceptance's write back
// (writeBack) make every such write.
func (s *server) sendOwnWrite(ctx context.Context, reading dispatch.Issue, write record.OwnWriteAsker) (dispatch.Issue, error) {
	defer s.ownWrites().Begin(write.Operation)()
	held, recorded, err := s.recordOwnWrite(ctx, write)
	switch {
	case err != nil:
		return dispatch.Issue{}, fmt.Errorf("%w of %s at sequence %d: %w", errOwnWriteUnrecorded, write.Issue, write.ReadingSeq, err)
	case !recorded && !held.SameWrite(write):
		return dispatch.Issue{}, &ownWriteHeld{held: held}
	}
	if !recorded {
		defer s.ownWrites().Begin(held.Operation)()
	}
	written, err := s.dispatch.SetStatusAtKeyed(ctx, reading, write.Status, held.Operation)
	var refusal *dispatch.Error
	switch {
	case err == nil:
		s.landOwnWrite(ctx, held, written.LastSeq)
		return written, nil
	case dispatch.VerdictOf(err) == dispatch.Refused && errors.As(err, &refusal) && refusal.Code != dispatch.IdempotencyKeyReused && (recorded || refusal.Replayed):
		s.dropOwnWrite(ctx, held)
		return written, err
	}
	return written, &ownWriteUnsettled{err: err}
}

// ownWrites is this daemon's registry, or nil for a server with no store, which tracks no writes.
func (s *server) ownWrites() *store.InFlight {
	if s.pool == nil {
		return nil
	}
	return s.pool.InFlight()
}

// landOwnWrite keeps on write's row the sequence Dispatch answered the write at
// (record.Store.LandOwnWriteAsker). A server with no store records nothing; a Dispatch that answered
// no sequence past the reading, and a keep that fails, leave the row as its writer left it, which a
// later event of the write takes as a write whose writer has finished, and the failure is logged.
func (s *server) landOwnWrite(ctx context.Context, write record.OwnWriteAsker, landedSeq int64) {
	if s.pool == nil || landedSeq <= write.ReadingSeq {
		return
	}
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.LandOwnWriteAsker(ctx, tx, write, landedSeq)
	}); err != nil {
		s.log.Warn("api: could not keep the sequence a status write landed at on its row", "issue", write.Issue, "sequence", write.ReadingSeq,
			"landed", landedSeq, "error", err)
	}
}

// ownWriteKey is a fresh Idempotency-Key for one status write the daemon makes: the writer, the
// issue and a random part, well inside Dispatch's bound (dispatch.IdempotencyKeyMax). A route's
// write for its caller takes it, and so does an acceptance's request (acceptanceKey).
func ownWriteKey(writer, issue string) string {
	return "legion:" + writer + ":" + issue + ":" + uuid.NewString()
}

// recordOwnWrite records write, a fenced status write the daemon is about to make in Dispatch, and
// who asked for it (record.Store.RecordOwnWriteAsker), in a transaction of its own that commits
// before the write goes, and answers the row that holds write's reading and whether this call
// recorded it. A server with no store (a test's) records nothing, and answers write as recorded.
func (s *server) recordOwnWrite(ctx context.Context, write record.OwnWriteAsker) (record.OwnWriteAsker, bool, error) {
	if s.pool == nil {
		return write, true, nil
	}
	var held record.OwnWriteAsker
	var recorded bool
	err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, recorded, err = s.records.RecordOwnWriteAsker(ctx, tx, write)
		return err
	})
	return held, recorded, err
}

// dropOwnWrite deletes write's row (record.Store.DropOwnWriteAsker), once Dispatch refused that very
// write, so no event of it comes. A drop that fails leaves the row to the issue's next real event
// past the reading, which takes it, and is logged: the refusal is answered all the same.
func (s *server) dropOwnWrite(ctx context.Context, write record.OwnWriteAsker) {
	if s.pool == nil {
		return
	}
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.DropOwnWriteAsker(ctx, tx, write)
	}); err != nil {
		s.log.Warn("api: could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
			"issue", write.Issue, "sequence", write.ReadingSeq, "operation", write.Operation, "error", err)
	}
}

// applyOwnStatusWrite applies the daemon's own status write to the record in the request that made
// it, as the write's event applies it when the Dispatch consumer delivers it. Without it the record
// moved only on that event, so every route that writes a status waited for the consumer: a consumer
// running half an hour behind left a released child unrecorded, and its tree's architect waiting on
// it, for that half hour.
//
// written is the issue as Dispatch answered the write, the state the write's event carries, at that
// event's sequence (intake.OwnStatusWrite). It applies through the fact path every event takes, under
// the fact lock and with the same handlers, as Dispatch's view of the issue that settles under the
// lock (intake.DispatchIssue.Observed): an issue the workflow still does not record takes the view,
// as the consumer prepares an unrecorded issue's event; one it records takes the event itself, with
// the daemon's own actor. Either way the record stands at the write's sequence, so the event, when
// the consumer delivers it, is at or below the record's sequence and changes nothing, in the
// workflow, in admission and in the Dispatch mirror alike. The event is a status move, proved at its
// own sequence (intake.DispatchIssue.StatusMoveSeq): it lands ahead of events the consumer has not
// delivered, so the workflow takes its status even where the record last saw Dispatch at it. A
// Dispatch that answered no sequence gives the event no fence to find, so nothing applies here and
// the event applies the write when the consumer delivers it. No route writes an issue of another
// Dispatch project, since each refuses one before it writes (issueOfOwnProject), and the record
// would not take one either: the consumer records no event of another project, which it decodes to
// no fact, or to a rank input that names no issue (intake's decodeMessage, intake.ForeignIssue), so
// recordOwnStatusWrite keeps its own check of the project.
//
// Once the write has landed, a failure here leaves the record to the event, and the caller is
// answered so (recordOwnStatusWrite says which failure). A route that writes the status again on
// its retry gets the issue back at the sequence of that write's own event, and applies it then.
// requester and person are who asked the route for the write (ownWriteAsker).
func (s *server) applyOwnStatusWrite(w http.ResponseWriter, r *http.Request, written dispatch.Issue, requester claim.Role, person string) bool {
	if failure := s.recordOwnStatusWrite(r.Context(), written, requester, person); failure != nil {
		s.writeFailure(w, r, failure.status, failure.code, failure.message)
		return false
	}
	return true
}

// operatorPerson is the person a write through the operator's grant names (PersonActor): the
// operator's bearer names no one, so the write names the operator.
const operatorPerson = "operator"

// ownWriteAsker is who asked set_status for its write, by the grant it redeemed: a person
// (record.RequesterPerson), named operatorPerson, for the operator's grant (`legion issue status`,
// credential.Grant.Operator), and the controller for a controller session's. A person's request
// ends with no pull request only on that person's word.
func ownWriteAsker(grant credential.Grant) (claim.Role, string) {
	if grant.Operator {
		return record.RequesterPerson, operatorPerson
	}
	return claim.RoleController, ""
}

// ownWriteFailure is why the record did not take the daemon's own status write in the request that
// made it, as a route answers it.
type ownWriteFailure struct {
	status        int
	code, message string
}

// recordOwnStatusWrite is applyOwnStatusWrite's work, answering nothing, for a route that does not
// fail its call when the record does not take a write that landed: release_children, whose write's
// event records the child when the consumer delivers it. It reports why the record did not take the
// write, or nil when it did or when there was nothing to apply. The write's event says who asked
// (intake.OwnStatusWrite): requester, and person where a person asked through the operator's grant.
// The fact is prepared first (Options.PrepareRepository), which reads the issue's repository and
// applies first, from the issue's Dispatch event log, the events of an earlier status write a
// caller asked for that the fact would pass over. A preparation that asks to be retried later
// (intake.RetryLater) is reported 409 STATUS_APPLY_BACKOFF, and every other failed preparation 502
// DISPATCH_FAILED, whichever of its reads failed.
func (s *server) recordOwnStatusWrite(ctx context.Context, written dispatch.Issue, requester claim.Role, person string) *ownWriteFailure {
	if written.LastSeq <= 0 || !s.ownDispatchIssue(written.Key) {
		return nil
	}
	event := intake.OwnStatusWrite(written, requester, person)
	fact := intake.ObservedIssue(written)
	fact.Delivered = &event
	if s.prepare != nil {
		prepared, err := s.prepare(ctx, fact)
		var later *intake.RetryLater
		switch {
		case errors.As(err, &later):
			return &ownWriteFailure{http.StatusConflict, "STATUS_APPLY_BACKOFF", fmt.Sprintf("%s: Dispatch shows %s; %v; retry after %s", written.Key, written.Status, err, later.After)}
		case err != nil:
			return &ownWriteFailure{http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the daemon could not prepare its record: %v; retry", written.Key, written.Status, err)}
		}
		fact = prepared
	}
	result, err := s.apply(ctx, "api", requestFactID("status/own-write"), fact)
	if err != nil {
		return &ownWriteFailure{http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the record did not take it (%v); retry", written.Key, written.Status, err)}
	}
	if result.Refusal != nil {
		return &ownWriteFailure{result.Refusal.Status, result.Refusal.Code, result.Refusal.Message}
	}
	return nil
}

// ownDispatchIssue says whether key is an issue of the daemon's own Dispatch project, by its key's
// project as intake's projectIssueKey reads it. It is the project half of issueOfOwnProject, and
// recordOwnStatusWrite asks it again before the record takes a write. A server given no Dispatch
// project (a test's) takes every key as its own.
func (s *server) ownDispatchIssue(key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return s.dispatchProject == "" || project == s.dispatchProject
}
