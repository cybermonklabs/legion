package core

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func ParseAskID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return "", Errorf(apicode.AskIDInput, "%s", IdPathProblem("ask"))
	}
	return id, nil
}

const (
	AskOwnerColumns = `a.issue_key, a.artifact_id::text`
	AskOwnerByID    = `from asks a where a.id = $1`
)

func FollowerPathSession(w http.ResponseWriter, r *http.Request, follow bool) (string, bool) {
	sent := r.PathValue("session_id")
	WarnOfALoneCR(r, "session_id", sent)
	sessionID := strings.TrimSpace(sent)
	if sessionID == "" {
		WriteError(w, r, apicode.FollowerInput, "follower session id is required")
		return "", false
	}
	if follow && !native.ValidSubjectToken(sessionID) {
		WriteError(w, r, apicode.FollowerInput, "follower session id must be one literal notification address token")
		return "", false
	}
	return sessionID, true
}

func (s *Server) AskFollowerActor(
	w http.ResponseWriter, r *http.Request, actor model.Actor, person bool, sessionID string, named *model.Actor,
) (model.Actor, bool) {
	asTheSession, noted, sessionErr := s.ResolveBearerSession(r, actor, named)
	if person && (sessionErr != nil || asTheSession.ID != sessionID) {
		acting, ok := s.ActingPerson(w, r)
		if !ok || !s.pathSessionOfThePerson(w, r, acting, sessionID) {
			return model.Actor{}, false
		}
		return s.ActSessionFromBody(w, r, acting, named)
	}
	switch {
	case sessionErr != nil:
		s.WriteHandlerError(w, r, sessionErr)
		return model.Actor{}, false
	case asTheSession.ID != sessionID:
		s.WriteHandlerError(w, r, errFollowerOfAnotherSession)
		return model.Actor{}, false
	}
	NoteActorSession(r, noted, named)
	return asTheSession, true
}

var errFollowerOfAnotherSession = errors.New("api: a follower write reached its handler acting as a session other than the path's, which its caller rule refuses")

func (s *Server) FollowerActor(w http.ResponseWriter, r *http.Request, sessionID string) (model.Actor, bool) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	actor = actor.Recorded()
	if human {
		return actor, true
	}
	var input ActorInput
	person := s.CallerHoldsScope(r, model.ScopePerson)
	if person {
		if !s.DecodeOptionalJSON(w, r, &input) {
			return model.Actor{}, false
		}
	} else if err := DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return s.AskFollowerActor(w, r, actor, person, sessionID, input.Actor)
}
