package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/loginroutes"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

// SessionPathStore is the store that the routes of a session's mail path ask.
type SessionPathStore = loginroutes.SessionPathStore

// SessionMover is an entry of BROKER_NATS_SERVICES that may move sessions.
type SessionMover = loginroutes.SessionMover

type (
	sessionPathBody    = loginroutes.SessionPathBody
	pathAnswer         = loginroutes.PathAnswer
	pathRefusal        = loginroutes.PathRefusal
	pathState          = loginroutes.PathState
	recordedPathChange = loginroutes.RecordedPathChange
	changedSession     = loginroutes.ChangedSession
	changedSessions    = loginroutes.ChangedSessions
)

// SessionPaths is what the routes of a session's mail path need beside NATSHold, whose operator
// entry they admit too. Token verifies a platform token for the NATS audiences, as
// NATSHold.OperatorToken does; nil, a broker with no NATS audience, admits no caller.
type SessionPaths struct {
	Store  SessionPathStore
	Rules  sessionpath.Rules
	Token  func(ctx context.Context, raw string) (identity.Caller, error)
	Movers []SessionMover
}

type pathCaller struct {
	account  string
	operator bool
}

func (s *server) sessionMoveCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	paths, hold := s.deps.SessionPaths, s.deps.NATSHold
	if paths.Token == nil || (hold.OperatorAccount.Address == "" && len(paths.Movers) == 0) {
		writeHoldRefusal(w, http.StatusForbidden, "not_operator", "this broker admits no caller here: BROKER_NATS_SERVICES lists no operator entry and no session-move entry, or no NATS audience verifies its token", nil)
		return caller{}, false
	}
	verified, err := verifyPlatformToken(r, paths.Token)
	if err != nil {
		s.refuseHoldCaller(w, "verify the caller's platform token", err)
		return caller{}, false
	}
	who := pathCaller{account: verified.Account.Address, operator: hold.namesOperator(verified)}
	mover := slices.ContainsFunc(paths.Movers, func(m SessionMover) bool {
		return loginroutes.EntryNames(m.Account, m.Issuers, verified)
	})
	if !who.operator && !mover {
		writeHoldRefusal(w, http.StatusForbidden, "not_operator", "the caller's token names no operator entry and no session-move entry of BROKER_NATS_SERVICES", nil)
		return caller{}, false
	}
	ended, err := s.hasEnded(r.Context(), s.deps.Enroll.Store.Pool, verified)
	switch {
	case err != nil:
		logUnavailable(readCallerEnd, err)
		refusePathForNow(w, "the broker could not read whether the caller's pod or account has ended")
	case ended:
		writePathRefusal(w, http.StatusForbidden, "service_ended", callerEndedMessage, sessionpath.Changed{})
	default:
		return caller{path: who}, true
	}
	return caller{}, false
}

func writePathRefusal(w http.ResponseWriter, status int, code, message string, state sessionpath.Changed) {
	body := pathRefusal{Error: code, Message: message, Path: state.Path}
	body.Change, body.FromPathEnds, body.FromPathEnded = loginroutes.PathChangeOf(state)
	writeJSON(w, status, body)
}

func refusePathRequest(w http.ResponseWriter, message string) {
	writePathRefusal(w, http.StatusBadRequest, sessionpath.RefusedInvalid, message, sessionpath.Changed{})
}

func refusePathForNow(w http.ResponseWriter, why string) {
	w.Header().Set("Retry-After", "5")
	writePathRefusal(w, http.StatusServiceUnavailable, sessionpath.RefusedTryAgain, why+": send the same request again after Retry-After", sessionpath.Changed{})
}

func refusePathUnread(w http.ResponseWriter, op string, err error, attrs ...any) {
	logUnavailable(op, err, attrs...)
	refusePathForNow(w, "the broker could not read or store the paths of the sessions")
}

const pathsRestoring = "a restore of the sessions' paths is not finished"

func (p SessionPaths) holdsReader(w http.ResponseWriter, who pathCaller) bool {
	if p.Rules.Offer != sessionpath.Restoring || who.operator {
		return false
	}
	refusePathForNow(w, pathsRestoring)
	return true
}

func pathSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	session := r.PathValue("session")
	if !exchange.ValidStoredSession(session) {
		refusePathRequest(w, "the address names no session id that the broker stores")
		return "", false
	}
	return session, true
}

func readPathBody(w http.ResponseWriter, r *http.Request, v any) bool {
	err := decodeJSONBody(w, r, v)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return true
	case errors.As(err, &tooLarge):
		refusePathRequest(w, fmt.Sprintf("the body exceeds %d bytes", maxJSONBodyBytes))
	default:
		refusePathRequest(w, "body must be one valid JSON object: "+holdBodyFault(err))
	}
	return false
}

func (s *server) changeSessionPath(w http.ResponseWriter, r *http.Request, who pathCaller) {
	session, ok := pathSession(w, r)
	if !ok {
		return
	}
	var body sessionPathBody
	if !readPathBody(w, r, &body) {
		return
	}
	paths := s.deps.SessionPaths
	changed, refused, err := paths.Store.Change(r.Context(), paths.Rules, body.Request(session, who.account, who.operator))
	switch {
	case err != nil:
		refusePathUnread(w, "change the session's path", err, "session", session)
	case refused != nil:
		writeChangeRefused(w, *refused)
	default:
		answer := pathAnswer{Path: changed.Path, Link: changed.Link}
		answer.Change, answer.FromPathEnds, answer.FromPathEnded = loginroutes.PathChangeOf(changed)
		writeJSON(w, http.StatusOK, answer)
	}
}

func writeChangeRefused(w http.ResponseWriter, refused sessionpath.ChangeRefused) {
	why := func(reason string) string {
		if refused.Before {
			return "this move was refused before, for the same reason, and stays refused: a new try is a new move, with another transfer"
		}
		return reason
	}
	switch refused.Code {
	case sessionpath.RefusedTryAgain:
		refusePathForNow(w, pathsRestoring)
	case sessionpath.RefusedInvalid:
		writePathRefusal(w, http.StatusBadRequest, sessionpath.RefusedInvalid, refused.Why, refused.Changed)
	case sessionpath.RefusedNotOperator:
		writePathRefusal(w, http.StatusForbidden, sessionpath.RefusedNotOperator, `"from": "any" is the operator's alone`, refused.Changed)
	case sessionpath.RefusedNoPath:
		writePathRefusal(w, http.StatusNotFound, sessionpath.RefusedNoPath, why("no path is stored for the session, and its newest change is not to native"), refused.Changed)
	case sessionpath.RefusedOtherPath:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedOtherPath, why(refused.Why), refused.Changed)
	case sessionpath.RefusedChangeOpen:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedChangeOpen, "another move changed the session's path, and from_path_ended is still false: send the request again later", refused.Changed)
	case sessionpath.RefusedTransferUsed:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedTransferUsed, "the transfer is the id of another session's move", refused.Changed)
	case sessionpath.RefusedProgramTooOld:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedProgramTooOld, why(`the session's last token request did not say that its program can run "to", or there was none: start or update the program`), refused.Changed)
	case sessionpath.RefusedNotOffered:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedNotOffered, why("the stack does not offer native to this session"), refused.Changed)
	default:
		writeInternal(w, "change the session's path", fmt.Errorf("the store refused with the unknown code %q", refused.Code))
	}
}

func (s *server) readSessionPath(w http.ResponseWriter, r *http.Request, who pathCaller) {
	session, ok := pathSession(w, r)
	paths := s.deps.SessionPaths
	if !ok || paths.holdsReader(w, who) {
		return
	}
	state, err := paths.Store.Read(r.Context(), session)
	if err != nil {
		refusePathUnread(w, "read the session's path", err, "session", session)
		return
	}
	answer := pathState{Path: state.Path, Link: state.Link, Offered: paths.Rules.Offers(session), Changes: []recordedPathChange{}}
	if state.Programs != nil {
		answer.ProgramPaths = make([]string, 0, len(state.Programs))
	}
	for _, program := range state.Programs {
		answer.ProgramPaths = append(answer.ProgramPaths, string(program))
	}
	for _, c := range state.Changes {
		answer.Changes = append(answer.Changes, recordedPathChange{
			PathChange: loginroutes.AnsweredChange(c.Change), FromPathEnds: loginroutes.Time(c.FromPathEnds), FromPathEnded: c.FromPathEnded,
		})
	}
	writeJSON(w, http.StatusOK, answer)
}

const changedSessionsPage = 500

func (s *server) readChangedSessions(w http.ResponseWriter, r *http.Request, who pathCaller) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	known := err == nil
	for name, values := range query {
		known = known && (name == "changed_since" || name == "after") && len(values) == 1
	}
	if !known {
		refusePathRequest(w, "the query takes changed_since and after, each at most once")
		return
	}
	since, err := time.Parse(time.RFC3339, r.URL.Query().Get("changed_since"))
	if err != nil {
		refusePathRequest(w, "changed_since is an RFC 3339 time, such as 2026-01-02T03:04:05Z, with a + in it written %2B")
		return
	}
	after := r.URL.Query().Get("after")
	if query.Has("after") && !exchange.ValidStoredSession(after) {
		refusePathRequest(w, "after is the next of the page before")
		return
	}
	paths := s.deps.SessionPaths
	if paths.holdsReader(w, who) {
		return
	}
	page, next, err := paths.Store.ChangedSince(r.Context(), since, after, changedSessionsPage)
	if err != nil {
		refusePathUnread(w, "read the sessions whose path changed", err)
		return
	}
	answer := changedSessions{Changes: []changedSession{}, Next: next}
	for _, changed := range page {
		row := changedSession{Session: changed.Session, Path: changed.Path}
		row.Change, row.FromPathEnds, row.FromPathEnded = loginroutes.PathChangeOf(changed.Changed)
		answer.Changes = append(answer.Changes, row)
	}
	writeJSON(w, http.StatusOK, answer)
}
