package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

// SessionPathStore is the store of each session's mail path as the routes ask it, sessionpath.Store
// in a deployment.
type SessionPathStore interface {
	Change(ctx context.Context, rules sessionpath.Rules, r sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error)
	Read(ctx context.Context, session string) (sessionpath.State, error)
	ChangedSince(ctx context.Context, since time.Time, after string, limit int) (page []sessionpath.SessionChange, next string, err error)
}

// SessionPaths is what the routes of a session's mail path need beside NATSHold, whose operator
// entry they admit. Token verifies a platform token for the NATS audiences, as
// NATSHold.OperatorToken does; nil, a broker with no NATS audience, admits no caller.
type SessionPaths struct {
	Store SessionPathStore
	Rules sessionpath.Rules
	Token func(ctx context.Context, raw string) (identity.Caller, error)
}

func (s *server) sessionMoveCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	paths, hold := s.deps.SessionPaths, s.deps.NATSHold
	if paths.Token == nil || hold.OperatorAccount.Address == "" {
		writeHoldRefusal(w, http.StatusForbidden, "not_operator", "this broker admits no caller here: BROKER_NATS_SERVICES lists no operator entry, or no NATS audience verifies its token", nil)
		return caller{}, false
	}
	verified, err := verifyPlatformToken(r, paths.Token)
	if err != nil {
		s.refuseHoldCaller(w, "verify the caller's platform token", err)
		return caller{}, false
	}
	if !hold.namesOperator(verified) {
		writeHoldRefusal(w, http.StatusForbidden, "not_operator", "the caller's token names no operator entry of BROKER_NATS_SERVICES", nil)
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
		return caller{operator: verified.Account.Address}, true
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
	// The path that the session has now: native.
	Path string `json:"path"`
}

// pathRefusal is a refusal of a session path's routes, with the session's state where the store
// read it.
type pathRefusal struct {
	// The refusal's code: invalid, not_operator, service_ended, old_path_ended, try_again or
	// issuer_unavailable.
	Error string `json:"error"`
	// What was refused.
	Message string `json:"message"`
	// The session's path now: legacy, native, none, or unknown for a stored word that this release does
	// not know.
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
	// The session's stored path: legacy, native, none without one, or unknown for a word that this
	// release does not know. A caller waits with such a session, as after a 503.
	Path string `json:"path"`
	// The random id of the stored path, 64 lower-case hex characters; absent where no path is stored.
	Link string `json:"link,omitempty"`
	// The paths that the session's program said it can run, and both for an actor, whose program counts
	// as able; null where a program has not said so.
	ProgramPaths []string `json:"program_paths"`
	// Whether the stack offers native to this session.
	Offered bool `json:"offered"`
	// Each change of the session's path by its place; empty when there is none.
	Changes []recordedPathChange `json:"changes"`
}

// changedSession is one session that GET /v1/nats/sessions lists.
type changedSession struct {
	// The session's id.
	Session string `json:"session"`
	// The session's path now: legacy, native, none if its stored path has lapsed, or unknown for a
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
	// The path that the caller expects: any, since the request stores a path whatever was stored.
	From string `json:"from"`
	// The path that the caller wants: native.
	To string `json:"to"`
	// The id of a move. A request that names one is refused as old_path_ended.
	Transfer *string `json:"transfer,omitempty"`
	// The place of a move's change. A request that names one is refused as old_path_ended.
	Place *int64 `json:"place,omitempty"`
	// The link of the stored path. A request that names one is refused as old_path_ended.
	After *string `json:"after,omitempty"`
}

// refusesChange refuses each request but the one that gives a session its path after a restore. No release
// of the listener serves legacy, so a session that went there would hear nothing. One that came from there
// would hear nothing either: its change has a number, and the read service serves a session with such a
// number only by the record of its move, which no program writes.
func refusesChange(w http.ResponseWriter, rules sessionpath.Rules, asked sessionPathBody) bool {
	if rules.Offer == sessionpath.Restoring && asked == (sessionPathBody{From: sessionpath.FromAny, To: string(sessionpath.Native)}) {
		return false
	}
	writePathRefusal(w, http.StatusConflict, "old_path_ended", "no release of the listener serves the old path, so no session changes its path: give the agent a new session. "+
		`Only after a restore of the sessions' paths, while BROKER_NATS_SESSION_PROFILES is restore, is {"from": "any", "to": "native"} taken, with no other field`, sessionpath.Changed{})
	return true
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

func (s *server) changeSessionPath(w http.ResponseWriter, r *http.Request, operator string) {
	session, ok := pathSession(w, r)
	if !ok {
		return
	}
	var body sessionPathBody
	if !readPathBody(w, r, &body) {
		return
	}
	paths := s.deps.SessionPaths
	if refusesChange(w, paths.Rules, body) {
		return
	}
	changed, refused, err := paths.Store.Change(r.Context(), paths.Rules, sessionpath.ChangeRequest{
		Session: session, From: body.From, To: body.To, By: operator, Operator: true,
	})
	switch {
	case err != nil:
		refusePathUnread(w, "change the session's path", err, "session", session)
	case refused != nil && refused.Code == sessionpath.RefusedInvalid:
		refusePathRequest(w, refused.Why)
	case refused != nil:
		writeInternal(w, "change the session's path", fmt.Errorf("the store refused with the code %q", refused.Code))
	default:
		writeJSON(w, http.StatusOK, pathAnswer{Path: changed.Path})
	}
}

func (s *server) readSessionPath(w http.ResponseWriter, r *http.Request, _ string) {
	session, ok := pathSession(w, r)
	if !ok {
		return
	}
	paths := s.deps.SessionPaths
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

func (s *server) readChangedSessions(w http.ResponseWriter, r *http.Request, _ string) {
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
	page, next, err := s.deps.SessionPaths.Store.ChangedSince(r.Context(), since, after, changedSessionsPage)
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
