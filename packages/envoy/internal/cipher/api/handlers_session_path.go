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
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/oidc"
)

// SessionPathStore is the store of each session's mail path as the routes ask it, sessionpath.Store
// in a deployment.
type SessionPathStore interface {
	Change(ctx context.Context, rules sessionpath.Rules, r sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error)
	Read(ctx context.Context, session string) (sessionpath.State, error)
	ChangedSince(ctx context.Context, since time.Time, after string, limit int) (page []sessionpath.SessionChange, next string, err error)
	EndSession(ctx context.Context, rules sessionpath.Rules, session string) (since time.Time, refused *sessionpath.ChangeRefused, err error)
	ResumeOldPath(ctx context.Context, by string) (sessionpath.OldPath, error)
}

// SessionMover is a session-move entry of BROKER_NATS_SERVICES: the account of the tool that moves
// sessions, and the names of the issuers its token is taken from.
type SessionMover struct {
	Account identity.Account
	Issuers []string
}

// SessionPaths is what the routes of a session's mail path need beside NATSHold, whose operator
// entry they admit too. Token verifies a platform token for the NATS audiences, as
// NATSHold.OperatorToken does; nil, a broker with no NATS audience, admits no caller. EndsOldPath is a copy
// whose setting ends the old path at each start, so that it takes back no end of it.
type SessionPaths struct {
	Store       SessionPathStore
	Rules       sessionpath.Rules
	EndsOldPath bool
	Token       func(ctx context.Context, raw string) (identity.Caller, error)
	Movers      []SessionMover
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
		return m.Account == verified.Account && oidc.NamesIssuer(m.Issuers, verified.Issuer)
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

// pathChange is one change of a session's path.
type pathChange struct {
	// The change's number among the session's changes, from 1.
	Place int64 `json:"place"`
	// The random id of the path that this change stored, 64 lower-case hex characters.
	Link string `json:"link"`
	// When the change was made by the database's clock, RFC 3339 in UTC.
	At string `json:"at"`
	// The id of the move that asked for it.
	Transfer string `json:"transfer"`
	// The path before the change: legacy or native, or unknown for a stored word that this release does
	// not know.
	From string `json:"from"`
	// The path that the change stored: legacy or native, or unknown as from is.
	To string `json:"to"`
}

// pathAnswer is PUT /v1/nats/sessions/{session}/path's answer.
type pathAnswer struct {
	// The session's path now: legacy, native, ended where the old path has ended for the session, or none
	// if its stored path has lapsed. Where it is not the change's to, the change no longer counts.
	Path string `json:"path"`
	// The path's new link, 64 lower-case hex characters, where the request asked for one; absent for
	// every other request. A repeated request is answered with its change's own link alone, since a
	// caller that was given up must not learn the present one.
	Link string `json:"link,omitempty"`
	// The change that the request made or repeats; absent for a request without a transfer.
	Change *pathChange `json:"change,omitempty"`
	// From when on no login that was judged by the change's from can still live, RFC 3339 in UTC, by
	// the database's clock. A caller does not compare it with its own clock: it sends the same request
	// again until from_path_ended is true.
	FromPathEnds string `json:"from_path_ends,omitempty"`
	// Whether that time is over, or, where the broker cuts connections, whether those logins are gone.
	FromPathEnded *bool `json:"from_path_ended,omitempty"`
}

// pathRefusal is a refusal of a session path's routes, with the session's state where the store
// read it.
type pathRefusal struct {
	// The refusal's code: invalid, not_operator, service_ended, no_path, other_path, change_open,
	// transfer_used, old_path_ended, program_too_old, not_offered, try_again or issuer_unavailable.
	Error string `json:"error"`
	// What was refused.
	Message string `json:"message"`
	// The session's path now: legacy, native, ended, none, or unknown for a stored word that this release
	// does not know.
	Path string `json:"path,omitempty"`
	// The session's newest change; absent where it has none.
	Change *pathChange `json:"change,omitempty"`
	// From when on no login that was judged by the change's from can still live, RFC 3339 in UTC.
	FromPathEnds string `json:"from_path_ends,omitempty"`
	// Whether that time is over by the database's clock, or, where the broker cuts connections, whether
	// those logins are gone.
	FromPathEnded *bool `json:"from_path_ended,omitempty"`
}

// recordedPathChange is one change that GET /v1/nats/sessions/{session}/path lists.
type recordedPathChange struct {
	pathChange
	// From when on no login that was judged by from can still live, RFC 3339 in UTC.
	FromPathEnds string `json:"from_path_ends"`
	// Whether that time is over by the database's clock, or, where the broker cuts connections, whether
	// those logins are gone.
	FromPathEnded bool `json:"from_path_ended"`
}

// pathState is GET /v1/nats/sessions/{session}/path's answer.
type pathState struct {
	// The session's stored path: legacy, native, ended where the old path has ended for the session, none
	// without one, or unknown for a word that this release does not know. A caller waits with a session that
	// is unknown, as after a 503.
	Path string `json:"path"`
	// The random id of the stored path, 64 lower-case hex characters, which a request to move the
	// session names in after; absent where no path is stored.
	Link string `json:"link,omitempty"`
	// The paths that the session's program said it can run, and both for an actor, whose program counts
	// as able; null where a program has not said so.
	ProgramPaths []string `json:"program_paths"`
	// Whether the stack offers native to this session. Where it does not, a move there is refused.
	Offered bool `json:"offered"`
	// Each change of the session's path by its place; empty when there is none.
	Changes []recordedPathChange `json:"changes"`
}

// changedSession is one session that GET /v1/nats/sessions lists.
type changedSession struct {
	// The session's id.
	Session string `json:"session"`
	// The session's path now: legacy, native, ended, none if its stored path has lapsed, or unknown for a
	// stored word that this release does not know.
	Path string `json:"path"`
	// The session's newest change.
	Change *pathChange `json:"change"`
	// From when on no login that was judged by the change's from can still live, RFC 3339 in UTC.
	FromPathEnds string `json:"from_path_ends"`
	// Whether that time is over by the database's clock, or, where the broker cuts connections, whether
	// those logins are gone.
	FromPathEnded *bool `json:"from_path_ended"`
}

// changedSessions is GET /v1/nats/sessions' answer.
type changedSessions struct {
	// One page of the sessions whose path changed at or after the time, by their id; empty when there
	// is none.
	Changes []changedSession `json:"changes"`
	// What the next page's after names; absent on the last page.
	Next string `json:"next,omitempty"`
}

func pathTime(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

func answeredChange(c sessionpath.Change) pathChange {
	return pathChange{Place: c.Place, Link: c.Link, At: pathTime(c.At), Transfer: c.Transfer, From: string(c.From), To: string(c.To)}
}

func pathChangeOf(state sessionpath.Changed) (change *pathChange, ends string, ended *bool) {
	if state.Change == nil {
		return nil, "", nil
	}
	answered := answeredChange(*state.Change)
	return &answered, pathTime(state.Change.FromPathEnds), &state.FromPathEnded
}

func writePathRefusal(w http.ResponseWriter, status int, code, message string, state sessionpath.Changed) {
	body := pathRefusal{Error: code, Message: message, Path: state.Path}
	body.Change, body.FromPathEnds, body.FromPathEnded = pathChangeOf(state)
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

// sessionPathBody is PUT /v1/nats/sessions/{session}/path's body.
type sessionPathBody struct {
	// The move's id, 32 lower-case hex characters. With from none it is absent, and with from any it
	// is there where the change is recorded as that move's.
	Transfer *string `json:"transfer,omitempty"`
	// The path that the caller expects: legacy or native; none, for the operator's step that stores a
	// path where there is none; or any, for the operator's new link of the path and, without an after,
	// for its request after a restore of the sessions' paths.
	From string `json:"from"`
	// The path that the caller wants: legacy or native; legacy alone with from none, and the present
	// path for a new link.
	To string `json:"to"`
	// With from any and a transfer, the place that the change gets, from 1 to 9007199254740991; absent
	// otherwise.
	Place *int64 `json:"place,omitempty"`
	// The link of the stored path as the caller read it before its first request, 64 lower-case hex
	// characters. With from legacy or native it is required, and with from any it asks for a new link;
	// absent otherwise.
	After *string `json:"after,omitempty"`
}

func (b sessionPathBody) request(session string, who pathCaller) sessionpath.ChangeRequest {
	asked := sessionpath.ChangeRequest{Session: session, From: b.From, To: b.To, By: who.account, Operator: who.operator}
	if b.Transfer != nil {
		asked.Transfer, asked.Empty = *b.Transfer, *b.Transfer == ""
	}
	if b.Place != nil {
		asked.Place, asked.Empty = *b.Place, asked.Empty || *b.Place == 0
	}
	if b.After != nil {
		asked.After, asked.Empty = *b.After, asked.Empty || *b.After == ""
	}
	return asked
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
	changed, refused, err := paths.Store.Change(r.Context(), paths.Rules, body.request(session, who))
	switch {
	case err != nil:
		refusePathUnread(w, "change the session's path", err, "session", session)
	case refused != nil:
		writeChangeRefused(w, *refused)
	default:
		answer := pathAnswer{Path: changed.Path, Link: changed.Link}
		answer.Change, answer.FromPathEnds, answer.FromPathEnded = pathChangeOf(changed)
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
	case sessionpath.RefusedOldPathEnded:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedOldPathEnded, "the old path has ended on this stack, so no session goes to legacy", refused.Changed)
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
			pathChange: answeredChange(c.Change), FromPathEnds: pathTime(c.FromPathEnds), FromPathEnded: c.FromPathEnded,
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
		row.Change, row.FromPathEnds, row.FromPathEnded = pathChangeOf(changed.Changed)
		answer.Changes = append(answer.Changes, row)
	}
	writeJSON(w, http.StatusOK, answer)
}
