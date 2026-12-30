package api

import (
	"context"

	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) loadAskOwner(ctx context.Context, q core.Queryer, askID string) (core.Owner, error) {
	if core.HidesID(ctx, askID) {
		return core.Owner{}, pgx.ErrNoRows
	}
	var issueKey, artifactID *string
	if err := q.QueryRow(ctx, `
		select `+core.AskOwnerColumns+`
		`+core.AskOwnerByID, askID).Scan(&issueKey, &artifactID); err != nil {
		return core.Owner{}, err
	}
	return core.OwnerOf(issueKey, artifactID), nil
}

func (s *server) loadAskOwnerAndScope(ctx context.Context, q core.Queryer, askID string) (core.Owner, string, error) {
	if core.HidesID(ctx, askID) {
		return core.Owner{}, "", pgx.ErrNoRows
	}
	var issueKey, artifactID, scope *string
	if err := q.QueryRow(ctx, `
		select a.issue_key, a.artifact_id::text, `+core.AskScopeColumn+` from asks a`+core.AskScopeJoin+` where a.id = $1
	`, askID).Scan(&issueKey, &artifactID, &scope); err != nil {
		return core.Owner{}, "", err
	}
	return core.OwnerOf(issueKey, artifactID), core.Deref(scope), nil
}

type askFollowersRead struct {
	Followers []model.AskFollower `json:"followers"`
}

func (s *server) listAskFollowers(w http.ResponseWriter, r *http.Request) {
	askID, err := core.ParseAskID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := s.loadAskOwner(r.Context(), s.Deps.Store.Pool, askID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followers, err := asks.Followers(r.Context(), s.Deps.Store.Pool, askID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, askFollowersRead{Followers: followers})
}

func (s *server) followAsk(w http.ResponseWriter, r *http.Request) {
	s.changeAskFollower(w, r, true)
}

func (s *server) unfollowAsk(w http.ResponseWriter, r *http.Request) {
	s.changeAskFollower(w, r, false)
}

func (s *server) changeAskFollower(w http.ResponseWriter, r *http.Request, follow bool) {
	askID, err := core.ParseAskID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sessionID, ok := s.FollowerPathSession(w, r, follow)
	if !ok {
		return
	}
	actor, ok := s.FollowerActor(w, r, sessionID)
	if !ok {
		return
	}
	if !s.writeAskFollower(w, r, actor, askID, sessionID, follow, nil) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func unfollowRefusal(followed bool) error {
	if followed {
		return nil
	}
	return core.Errorf(apicode.FollowerNotFound, "session does not follow this ask")
}

func (s *server) writeAskFollower(
	w http.ResponseWriter, r *http.Request, actor model.Actor, askID, sessionID string, follow bool,
	readBack func(ctx context.Context, q core.Queryer) error,
) bool {
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(r.Context())
	own, scope, err := s.loadAskOwnerAndScope(r.Context(), tx, askID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := s.Deps.Events.LockOwners(r.Context(), tx, own.Event("", actor, nil)); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	mutation := core.GoingMutation(r.Context())
	if err := mutation.CheckFollower(r.Context(), tx, askID, sessionID); err != nil {
		s.WriteHandlerError(w, r, err)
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
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !follow {
		if err := unfollowRefusal(changed); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	}
	if !changed {
		if !s.readFollowerBack(w, r, tx, readBack) {
			return false
		}
		if mutation != nil {
			if err := mutation.KeepFollower(r.Context(), tx, follow); err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
			if err := tx.Commit(r.Context()); err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
		}
		return true
	}
	event, err := s.AppendCausingEvent(r.Context(), tx, own.Event(eventType, actor, model.AskFollowerEventPayload{
		AskID: askID, SessionID: sessionID, By: actor, ScopeArtifactID: scope,
	}), held)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !s.readFollowerBack(w, r, tx, readBack) {
		return false
	}
	if err := mutation.KeepFollower(r.Context(), tx, follow); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	s.Publish(r.Context(), event)
	return true
}

func (s *server) readFollowerBack(w http.ResponseWriter, r *http.Request, tx core.Queryer, readBack func(ctx context.Context, q core.Queryer) error) bool {
	if readBack == nil {
		return true
	}
	if err := readBack(r.Context(), tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
