package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func parseAskID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return "", errorf(apicode.AskIDInput, "%s", idPathProblem("ask"))
	}
	return id, nil
}

const (
	askOwnerColumns = `a.issue_key, a.artifact_id::text`
	askOwnerByID    = `from asks a where a.id = $1`
)

func (s *server) loadAskOwner(ctx context.Context, q queryer, askID string) (owner, error) {
	if hidesID(ctx, askID) {
		return owner{}, pgx.ErrNoRows
	}
	var issueKey, artifactID *string
	if err := q.QueryRow(ctx, `
		select `+askOwnerColumns+`
		`+askOwnerByID, askID).Scan(&issueKey, &artifactID); err != nil {
		return owner{}, err
	}
	return ownerOf(issueKey, artifactID), nil
}

func (s *server) loadAskOwnerAndScope(ctx context.Context, q queryer, askID string) (owner, string, error) {
	if hidesID(ctx, askID) {
		return owner{}, "", pgx.ErrNoRows
	}
	var issueKey, artifactID, scope *string
	if err := q.QueryRow(ctx, `
		select a.issue_key, a.artifact_id::text, `+askScopeColumn+` from asks a`+askScopeJoin+` where a.id = $1
	`, askID).Scan(&issueKey, &artifactID, &scope); err != nil {
		return owner{}, "", err
	}
	return ownerOf(issueKey, artifactID), deref(scope), nil
}

type askFollowersRead struct {
	Followers []model.AskFollower `json:"followers"`
}

func (s *server) listAskFollowers(w http.ResponseWriter, r *http.Request) {
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := s.loadAskOwner(r.Context(), s.deps.Store.Pool, askID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	followers, err := asks.Followers(r.Context(), s.deps.Store.Pool, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, askFollowersRead{Followers: followers})
}

func (s *server) followAsk(w http.ResponseWriter, r *http.Request) {
	s.changeAskFollower(w, r, true)
}

func (s *server) unfollowAsk(w http.ResponseWriter, r *http.Request) {
	s.changeAskFollower(w, r, false)
}

func (s *server) changeAskFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	sessionID, ok := followerPathSession(w, r, follow)
	if !ok {
		return
	}
	actor, ok := s.followerActor(w, r, sessionID)
	if !ok {
		return
	}
	if !s.writeAskFollower(w, r, actor, askID, sessionID, follow, nil) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func followerPathSession(w http.ResponseWriter, r *http.Request, follow bool) (string, bool) {
	sent := r.PathValue("session_id")
	warnOfALoneCR(r, "session_id", sent)
	sessionID := strings.TrimSpace(sent)
	if sessionID == "" {
		writeError(w, r, apicode.FollowerInput, "follower session id is required")
		return "", false
	}
	if follow && !native.ValidSubjectToken(sessionID) {
		writeError(w, r, apicode.FollowerInput, "follower session id must be one literal notification address token")
		return "", false
	}
	return sessionID, true
}

func (s *server) askFollowerActor(
	w http.ResponseWriter, r *http.Request, actor model.Actor, person bool, sessionID string, named *model.Actor,
) (model.Actor, bool) {
	asTheSession, sessionErr := bearerSessionActor(r, actor, named)
	if person && (sessionErr != nil || asTheSession.ID != sessionID) {
		acting, ok := s.actingPerson(w, r)
		if !ok {
			return model.Actor{}, false
		}
		return actSessionFromBody(w, r, acting, named)
	}
	switch {
	case sessionErr != nil:
		s.writeHandlerError(w, r, sessionErr)
		return model.Actor{}, false
	case asTheSession.ID != sessionID:
		s.writeHandlerError(w, r, errFollowerOfAnotherSession)
		return model.Actor{}, false
	}
	return asTheSession, true
}

var errFollowerOfAnotherSession = errors.New("api: a follower write reached its handler acting as a session other than the path's, which its caller rule refuses")

func (s *server) writeAskFollower(
	w http.ResponseWriter, r *http.Request, actor model.Actor, askID, sessionID string, follow bool,
	readBack askReadBack,
) bool {
	change := asking.Follow{AskID: askID, Session: sessionID, Follows: follow}
	if mutation := goingMutation(r.Context()); mutation != nil {
		change.Undo = &asking.Undo{
			Check: func(ctx context.Context, tx pgx.Tx) error { return mutation.checkFollower(ctx, tx, askID, sessionID) },
			Keep:  func(ctx context.Context, tx pgx.Tx) error { return mutation.keepFollower(ctx, tx, follow) },
		}
	}
	events, err := s.askUses().Follow(r.Context(), change, actor, readBack.inUse())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	s.publish(r.Context(), events...)
	return true
}

func (s *server) followerActor(w http.ResponseWriter, r *http.Request, sessionID string) (model.Actor, bool) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	actor = actor.Recorded()
	if human {
		return actor, true
	}
	var input actorInput
	person := s.callerHoldsScope(r, model.ScopePerson)
	if person {
		if !s.decodeOptionalJSON(w, r, &input) {
			return model.Actor{}, false
		}
	} else if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return s.askFollowerActor(w, r, actor, person, sessionID, input.Actor)
}
