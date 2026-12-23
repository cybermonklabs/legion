package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/lonecr"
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
	if !s.requireAuthenticated(w, r) {
		return
	}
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
	sessionID, ok := followerPathSession(w, r)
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

func followerPathSession(w http.ResponseWriter, r *http.Request) (string, bool) {
	sent := r.PathValue("session_id")
	sessionID := strings.TrimSpace(sent)
	if sessionID == "" {
		writeError(w, r, apicode.FollowerInput, "follower session id is required")
		return "", false
	}
	if err := loneCRFollowerRefusal(sent); err != nil {
		writeAPIError(w, r, err)
		return "", false
	}
	return sessionID, true
}

func (s *server) askFollowerActor(
	w http.ResponseWriter, r *http.Request, actor model.Actor, person bool, sessionID string, named *model.Actor,
) (model.Actor, bool) {
	resolved, ok, denied := s.sessionOrPersonActor(w, r, actor, person, sessionID, named)
	if denied {
		writeError(w, r, apicode.FollowerForbidden,
			"a session may follow or unfollow only itself; acting for another session needs the person scope")
	}
	return resolved, ok
}

// sessionOrPersonActor is whom a credential that is no person at a browser acts as on a write to
// the session sessionID's own state, a follow or a subscription: the session it acts as, where
// that is sessionID, since that is its own act and no person's (bearerSessionActor: the session a
// broker-issued token proved, else the one named names); otherwise, where person says the
// credential holds the person scope, its person with the agent named names beside them
// (actingPerson, actSessionFromBody), since acting on another session is the person's act. It
// writes each refusal those calls make, and a lone-CR named actor.id that is sessionID itself.
// denied is true where it wrote nothing because the credential may not act on another session:
// its caller words that refusal. A bearer that names no session is told that first, as it always
// was (400 ACTOR_KIND). A lone-CR acting session on the person branch is refused before
// bearerSessionActor runs, since that call notes the broker session in the access log.
func (s *server) sessionOrPersonActor(
	w http.ResponseWriter, r *http.Request, caller model.Actor, person bool, sessionID string, named *model.Actor,
) (actor model.Actor, ok, denied bool) {
	loneCRActing := lonecr.HoldsALoneCR(requestSessionSent(r)) || (named != nil && lonecr.HoldsALoneCR(named.ID))
	if !person || !credentialProvesSession(caller) || caller.ID == sessionID || !loneCRActing {
		asTheSession, sessionErr := bearerSessionActor(r, caller, named)
		loneCRActor := errors.Is(sessionErr, errLoneCRActorID)
		switch {
		case sessionErr == nil && asTheSession.ID == sessionID:
			return asTheSession, true, false
		case loneCRActor && named != nil && named.ID == sessionID, !person && sessionErr != nil && !loneCRActor:
			s.writeHandlerError(w, r, sessionErr)
			return model.Actor{}, false, false
		case !person:
			return model.Actor{}, false, true
		}
	}
	// actingPerson cannot refuse the scope here, which the caller has just read; it still refuses a
	// `session` parameter naming a session other than the one a broker-issued token proved.
	acting, ok := s.actingPerson(w, r)
	if !ok {
		return model.Actor{}, false, false
	}
	actor, ok = actSessionFromBody(w, r, acting, named)
	return actor, ok, false
}

func (s *server) writeAskFollower(
	w http.ResponseWriter, r *http.Request, actor model.Actor, askID, sessionID string, follow bool,
	readBack func(ctx context.Context, q queryer) error,
) bool {
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(r.Context())
	own, scope, err := s.loadAskOwnerAndScope(r.Context(), tx, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if err := s.deps.Events.LockOwners(r.Context(), tx, own.event("", actor, nil)); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	eventType := "ask.follower_added"
	var changed bool
	var held graphstore.Uncaused
	if follow {
		var followed asks.Followed
		followed, err = asks.Follow(r.Context(), tx, askID, sessionID, actor, time.Now(), graphstore.NoEvent)
		changed, held = followed.Added, followed.Uncaused
	} else {
		eventType = "ask.follower_removed"
		var unfollowed asks.Unfollowed
		unfollowed, err = asks.Unfollow(r.Context(), tx, askID, sessionID, actor, time.Now().UTC())
		changed, held = unfollowed.Removed, unfollowed.Uncaused
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !changed {
		if !follow {
			writeError(w, r, apicode.FollowerNotFound, "session does not follow this ask")
			return false
		}
		return s.readFollowerBack(w, r, tx, readBack)
	}
	event, err := s.appendCausingEvent(r.Context(), tx, own.event(eventType, actor, model.AskFollowerEventPayload{
		AskID: askID, SessionID: sessionID, By: actor, ScopeArtifactID: scope,
	}), held)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !s.readFollowerBack(w, r, tx, readBack) {
		return false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	s.publish(r.Context(), event)
	return true
}

func (s *server) readFollowerBack(w http.ResponseWriter, r *http.Request, tx queryer, readBack func(ctx context.Context, q queryer) error) bool {
	if readBack == nil {
		return true
	}
	if err := readBack(r.Context(), tx); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) followerActor(w http.ResponseWriter, r *http.Request, sessionID string) (model.Actor, bool) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
