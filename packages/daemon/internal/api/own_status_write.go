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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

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

const (
	statusWriteLanded    = "api: a route wrote an issue status in Dispatch for its caller"
	statusWriteNotLanded = "api: a route did not write an issue status in Dispatch for its caller"
	statusWriteUnsettled = "api: a route cannot tell whether an issue status it asked Dispatch to write for its caller was written"
)

type statusWriteRoute struct {
	name           string
	changed        func(reading dispatch.Issue) string
	held           func(reading dispatch.Issue) string
	unsettled      func(reading dispatch.Issue, why string) string
	callersReading bool
}

var setStatusRoute = statusWriteRoute{name: "set_status", callersReading: true, changed: func(reading dispatch.Issue) string {
	return fmt.Sprintf("The status write of %[1]s at sequence %[2]d did not land: %[2]d is not %[1]s's last_seq in Dispatch, "+
		"because %[1]s changed after the reading at that sequence or %[2]d is not a sequence of %[1]s. "+
		"Dispatch showed another sequence before the write, or refused the write, so nothing was written. "+
		"Read %[1]s again (dispatch api --path '/api/v1/issues/%[1]s?referenced_by_count=none'), decide again, and call with its last_seq.", reading.Key, reading.LastSeq)
}}

var rerunChildRoute = statusWriteRoute{name: "rerun_child", changed: func(reading dispatch.Issue) string {
	return fmt.Sprintf("%s changed in Dispatch after this rerun read it at sequence %d, so nothing was written. Read it again and call rerun_child again.",
		reading.Key, reading.LastSeq)
}}

func heldStatusWriteRefusal(reading dispatch.Issue) string {
	return fmt.Sprintf("Another status write holds %s at sequence %d. No status request was sent and no new write intent was recorded for %s at that reading. "+
		"The daemon may post a fence comment so a later reading can advance; a writer still in flight is left alone.",
		reading.Key, reading.LastSeq, reading.Key)
}

func unsettledStatusWriteWhy(reading dispatch.Issue, status string, cause error) string {
	return fmt.Sprintf("Dispatch's answer to the status write of %s to %s at sequence %d leaves it unsettled (%v), so the write may have landed.",
		reading.Key, status, reading.LastSeq, cause)
}

func unsettledStatusWriteRetry(reading dispatch.Issue, route string) string {
	return fmt.Sprintf(" Read %s again before you decide again; the same %s call at the same reading, where Dispatch still shows that reading, sends the same write again under its key.",
		reading.Key, route)
}

type statusWriteCaller struct{ name string }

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

func (s *server) setDispatchStatus(w http.ResponseWriter, r *http.Request, route statusWriteRoute, caller statusWriteCaller, reading dispatch.Issue, status string,
	requester claim.Role, person string) (dispatch.Issue, bool) {
	named := []any{"route", route.name, "issue", reading.Key, "status", status, "caller", caller.name, "sequence", reading.LastSeq}
	answerFailure := func(httpStatus int, code, message string) (dispatch.Issue, bool) {
		s.writeFailure(w, r, httpStatus, code, message)
		return dispatch.Issue{}, false
	}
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
	var held *intake.OwnWriteHeld
	var unsettled *ownWriteUnsettled
	var refusal *dispatch.Error
	var kept *dispatch.StatusKept
	written, err := s.sendOwnWrite(r.Context(), reading, record.OwnWriteAsker{Issue: reading.Key, ReadingSeq: reading.LastSeq, Status: status,
		Requester: requester, Person: person, Operation: ownWriteKey(route.name, reading.Key)})
	switch {
	case err == nil:
		s.log.Info(statusWriteLanded, named...)
		return written, true
	case errors.Is(err, intake.ErrOwnWriteUnrecorded):
		s.logRequestFailure(r, err, statusWriteNotLanded, append(named, "code", "RECORD_UNAVAILABLE")...)
		return answerFailure(http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("could not record who asked for the status write of %s to %s, so nothing was written; retry", reading.Key, status))
	case errors.As(err, &held):
		s.fenceHeldWrite(r.Context(), held.Held, named)
		s.log.Warn(statusWriteNotLanded, append(named, "code", "ISSUE_CHANGED", "error", err.Error())...)
		var message string
		if route.held != nil {
			message = route.held(reading)
		} else {
			message = heldStatusWriteRefusal(reading) + fmt.Sprintf(" Read %s again, decide again, and call %s again.", reading.Key, route.name)
		}
		return answerFailure(http.StatusConflict, "ISSUE_CHANGED", message)
	case errors.As(err, &kept):
		s.log.Warn(statusWriteNotLanded, append(named, "code", "ISSUE_CHANGED", "error", kept.Error())...)
		return answerFailure(http.StatusConflict, "ISSUE_CHANGED",
			kept.Error()+fmt.Sprintf(", so nothing was written. Read %s again, decide again, and call %s again.", reading.Key, route.name))
	case errors.As(err, &unsettled) || !errors.As(err, &refusal):
		return answerUnsettled(err)
	}
	return answerRefused(refusal)
}

type ownWriteUnsettled struct{ err error }

func (e *ownWriteUnsettled) Error() string { return e.err.Error() }

func (e *ownWriteUnsettled) Unwrap() error { return e.err }

func (s *server) fenceHeldWrite(ctx context.Context, held record.OwnWriteAsker, named []any) {
	if s.ownWrites().Active(held.Operation) {
		return
	}
	named = append(named, "held", held.Status, "requester", cmp.Or(held.Person, string(held.Requester)), "operation", held.Operation)
	if err := intake.FenceOwnWrite(ctx, s.dispatch, held); err != nil {
		s.log.Warn("api: could not post the fence of a status write that holds a refused route's reading; the next call at that reading posts it again",
			append(named, "error", err)...)
		return
	}
	s.log.Info("api: a route refused at a reading another status write holds posted that write's fence; a read of the issue is now past it", named...)
}

func (s *server) sendOwnWrite(ctx context.Context, reading dispatch.Issue, write record.OwnWriteAsker) (dispatch.Issue, error) {
	var written dispatch.Issue
	err := intake.WriteOwnStatus(ctx, s.pool, s.records, intake.OwnWrite{Asker: write, RetakesSameWrite: true, DropFailed: s.ownWriteDropFailed,
		Send: func(row record.OwnWriteAsker, recorded bool) (bool, error) {
			var err error
			written, err = s.dispatch.SetStatusAtKeyed(ctx, reading, write.Status, row.Operation)
			var refusal *dispatch.Error
			switch {
			case err == nil:
				s.landOwnWrite(ctx, row, written.LastSeq)
				return false, nil
			case dispatch.Kept(err):
				return true, err
			case dispatch.VerdictOf(err) == dispatch.Refused && errors.As(err, &refusal) && refusal.Code != dispatch.IdempotencyKeyReused && (recorded || refusal.Replayed):
				return true, err
			}
			return false, &ownWriteUnsettled{err: err}
		}})
	return written, err
}

func (s *server) ownWrites() *store.InFlight {
	if s.pool == nil {
		return nil
	}
	return s.pool.InFlight()
}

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

func ownWriteKey(writer, issue string) string {
	return "legion:" + writer + ":" + issue + ":" + uuid.NewString()
}

func (s *server) ownWriteDropFailed(write record.OwnWriteAsker, err error) {
	s.log.Warn("api: could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
		"issue", write.Issue, "sequence", write.ReadingSeq, "operation", write.Operation, "error", err)
}

func (s *server) applyOwnStatusWrite(w http.ResponseWriter, r *http.Request, written dispatch.Issue, requester claim.Role, person string) bool {
	if failure := s.recordOwnStatusWrite(r.Context(), written, requester, person); failure != nil {
		s.writeFailure(w, r, failure.status, failure.code, failure.message)
		return false
	}
	return true
}

const operatorPerson = "operator"

func ownWriteAsker(grant credential.Grant) (claim.Role, string) {
	if grant.Operator {
		return record.RequesterPerson, operatorPerson
	}
	return claim.RoleController, ""
}

type ownWriteFailure struct {
	status        int
	code, message string
}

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

func (s *server) ownDispatchIssue(key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return s.dispatchProject == "" || project == s.dispatchProject
}
