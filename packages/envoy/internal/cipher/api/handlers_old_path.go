package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

// sessionEndBody is POST /v1/nats/sessions/{session}/end's body.
type sessionEndBody struct {
	// Why the session ends, for the log: a line that names who decided it.
	Reason string `json:"reason"`
}

// sessionEnd is POST /v1/nats/sessions/{session}/end's answer.
type sessionEnd struct {
	// The session's id.
	Session string `json:"session"`
	// The session's path now: ended.
	Path string `json:"path"`
	// Since when it has ended by the database's clock, RFC 3339 in UTC. The same request again answers the
	// first end.
	EndedAt string `json:"ended_at"`
}

// oldPathBody is PUT /v1/nats/old-path's body.
type oldPathBody struct {
	// Whether the old path has ended; false is the one value that a caller may send.
	Ended *bool `json:"ended"`
}

// oldPathState is PUT /v1/nats/old-path's answer.
type oldPathState struct {
	// Whether the stack's old path has ended.
	Ended bool `json:"ended"`
	// When that was last changed by the database's clock, RFC 3339 in UTC; absent where it never was.
	ChangedAt string `json:"changed_at,omitempty"`
	// The account or the copy of the service that changed it; absent where it never was.
	ChangedBy string `json:"changed_by,omitempty"`
}

func (s *server) pathOperator(w http.ResponseWriter, who pathCaller) bool {
	if !who.operator {
		writePathRefusal(w, http.StatusForbidden, sessionpath.RefusedNotOperator, "this request is the operator's alone", sessionpath.Changed{})
		return false
	}
	if s.deps.SessionPaths.Rules.Offer == sessionpath.Restoring {
		refusePathForNow(w, pathsRestoring)
		return false
	}
	return true
}

func (s *server) endSession(w http.ResponseWriter, r *http.Request, who pathCaller) {
	if !s.pathOperator(w, who) {
		return
	}
	session, ok := pathSession(w, r)
	if !ok {
		return
	}
	var body sessionEndBody
	if !readPathBody(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Reason) == "" {
		refusePathRequest(w, "the end of a session names a reason")
		return
	}
	paths := s.deps.SessionPaths
	since, refused, err := paths.Store.EndSession(r.Context(), paths.Rules, session)
	switch {
	case err != nil:
		refusePathUnread(w, "end the session", err, "session", session)
		return
	case refused == nil:
	case refused.Code == sessionpath.RefusedNoPath:
		writePathRefusal(w, http.StatusNotFound, sessionpath.RefusedNoPath, "no path is stored for the session, so there is nothing to end", refused.Changed)
		return
	case refused.Code == sessionpath.RefusedOtherPath:
		writePathRefusal(w, http.StatusConflict, sessionpath.RefusedOtherPath, "the session is not on legacy, and only a session on the old path is ended here", refused.Changed)
		return
	default:
		writeInternal(w, "end the session", fmt.Errorf("the store refused with the unknown code %q", refused.Code))
		return
	}
	at := pathTime(since)
	slog.Info(operatorActMessage, "act", "session_ended", "session", session, "by", who.account, "at", at, "reason", body.Reason)
	writeJSON(w, http.StatusOK, sessionEnd{Session: session, Path: string(sessionpath.Ended), EndedAt: at})
}

func (s *server) resumeOldPath(w http.ResponseWriter, r *http.Request, who pathCaller) {
	if !s.pathOperator(w, who) {
		return
	}
	var body oldPathBody
	if !readPathBody(w, r, &body) {
		return
	}
	paths := s.deps.SessionPaths
	switch {
	case body.Ended == nil || *body.Ended:
		refusePathRequest(w, `the body is {"ended": false}: only the start of a copy of the broker ends the old path`)
		return
	case paths.EndsOldPath:
		writePathRefusal(w, http.StatusConflict, "setting_is_native", "BROKER_NATS_SESSION_PROFILES is native here, so the next start would end the old path again: set it to legacy,native on each copy first", sessionpath.Changed{})
		return
	}
	now, err := paths.Store.ResumeOldPath(r.Context(), who.account)
	if err != nil {
		refusePathUnread(w, "take the end of the old path back", err)
		return
	}
	state := oldPathState{Ended: now.Ended, ChangedBy: now.By}
	if !now.At.IsZero() {
		state.ChangedAt = pathTime(now.At)
	}
	slog.Info(operatorActMessage, "act", "old_path_resumed", "by", who.account, "at", state.ChangedAt)
	writeJSON(w, http.StatusOK, state)
}
