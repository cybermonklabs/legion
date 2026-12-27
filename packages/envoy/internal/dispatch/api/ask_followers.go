package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	if viewer := projectionViewer(r.Context()); !viewerSeesEveryRow(viewer) {
		ask, err := s.loadAsk(r.Context(), s.deps.Store.Pool, askID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := s.projectAskFollowers(r.Context(), viewer, []askFollowerList{{ask: ask, followers: &followers}}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	WriteJSON(w, http.StatusOK, askFollowersRead{Followers: followers})
}

type askFollowerList struct {
	ask       model.Ask
	followers *[]model.AskFollower
}

func (s *server) projectAskFollowers(ctx context.Context, viewer model.Viewer, lists []askFollowerList) error {
	var sessions []string
	for _, list := range lists {
		for _, follower := range *list.followers {
			sessions = append(sessions, follower.SessionID)
		}
	}
	seen, err := s.sessionsInList(ctx, sessions, viewer)
	if err != nil {
		return err
	}
	for _, list := range lists {
		*list.followers = visibleFollowers(viewer, list.ask, *list.followers, seen)
	}
	return nil
}

func visibleFollowers(viewer model.Viewer, ask model.Ask, followers []model.AskFollower, seen map[string]bool) []model.AskFollower {
	if viewerSeesEveryRow(viewer) {
		return followers
	}
	source := approvalAskSource(ask)
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	hidden := func(follower model.AskFollower) bool {
		return ask.Kind == "approval" && hiddenApprovalFollower(follower, source, sees) ||
			!seen[follower.SessionID]
	}
	if !slices.ContainsFunc(followers, hidden) {
		return followers
	}
	return slices.DeleteFunc(slices.Clone(followers), hidden)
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
	parent := func() bool {
		_, err := s.loadAskOwner(r.Context(), s.deps.Store.Pool, askID)
		if err != nil {
			s.writeHandlerError(w, r, err)
		}
		return err == nil
	}
	if viewerHidesRows(r.Context()) && !parent() {
		return
	}
	caller, ok := s.readFollowerCaller(w, r)
	if !ok {
		return
	}
	actor, ok := s.admitFollower(w, r, caller, sessionID, follow, askNotFollowed, parent)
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

const askNotFollowed = "session does not follow this ask"

const followerAddScope = "The caller names a session that they can see: one that GET /agents lists for them, or one that " +
	"has used Dispatch and that they may see. Every other id answers 400 FOLLOWER_INPUT in one fixed text, with no change, " +
	"whether it is hidden or unknown and whether or not it already follows. While the Envoy listener does not answer, an " +
	"id that only its session list could show answers 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING. After an upgrade, until " +
	"Dispatch has recorded the sessions that ended before it kept a record of each, a caller from whom nothing is hidden " +
	"can add an id that has no record. A session follows itself: always where the credential proves it, and where only " +
	"the request's actor names it, unless Dispatch holds that session and the caller cannot see it, which answers the " +
	"same 400. An id that Dispatch has never seen is then a new agent and is taken."

const followerRemoveScope = "A session the caller cannot see answers 404 FOLLOWER_NOT_FOUND and stays following, also " +
	"where only the request's actor names it. For a caller who does not see every project, that includes a session " +
	"whose use Dispatch has not recorded, unless GET /agents lists it for them: while the Envoy listener does not " +
	"answer, nothing lists it. A credential's proven session always unfollows itself."

type followerCaller struct {
	actor         model.Actor
	human, person bool
	named         *model.Actor
}

func (caller followerCaller) names(sessionID string) bool {
	return caller.named != nil && caller.named.Kind == "session" && caller.named.ID == sessionID
}

func (s *server) askFollowerActor(w http.ResponseWriter, r *http.Request, caller followerCaller, sessionID string) (model.Actor, bool) {
	if caller.human {
		return caller.actor, true
	}
	asTheSession, sessionErr := s.bearerSessionActor(r, caller.actor, caller.named)
	switch {
	case sessionErr == nil && asTheSession.ID == sessionID:
		return asTheSession, true
	case caller.person:
		acting, ok := s.actingPerson(w, r)
		if !ok {
			return model.Actor{}, false
		}
		return s.actSessionFromBody(w, r, acting, caller.named)
	default:
		if sessionErr != nil {
			s.writeHandlerError(w, r, sessionErr)
			return model.Actor{}, false
		}
		writeError(w, r, apicode.FollowerForbidden,
			"a session may follow or unfollow only itself; acting for another session needs the person scope")
		return model.Actor{}, false
	}
}

func (s *server) writeAskFollower(
	w http.ResponseWriter, r *http.Request, actor model.Actor, askID, sessionID string, follow bool,
	readBack func(ctx context.Context, q queryer) error,
) bool {
	if follow {
		var ok bool
		if r, ok = s.prepareRecipientRequest(w, r, []string{"session:" + sessionID}); !ok {
			return false
		}
	}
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
	if follow {
		if err := s.refuseStoredRecipients(r.Context(), tx, "asks", askID, []string{"session:" + sessionID}, "follow this ask"); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
	}
	if err := s.deps.Events.LockOwners(r.Context(), tx, own.event("", actor, nil)); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	mutation := goingMutation(r.Context())
	if err := mutation.checkFollower(r.Context(), tx, askID, sessionID); err != nil {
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
			writeError(w, r, apicode.FollowerNotFound, askNotFollowed)
			return false
		}
		if !s.readFollowerBack(w, r, tx, readBack) {
			return false
		}
		if mutation != nil {
			if err := mutation.keepFollower(r.Context(), tx, follow); err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			if err := tx.Commit(r.Context()); err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
		}
		return true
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
	if err := mutation.keepFollower(r.Context(), tx, follow); err != nil {
		s.writeHandlerError(w, r, err)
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

// admitFollower judges the followed session before it resolves the writer where something is hidden from the caller:
// resolving the writer records a use of the session that the body names, and that session can be the hidden one. A
// caller who sees every row gets a refusal of the writer first, then of parent, then of the session. A nil parent is
// one that the caller of admitFollower has already found.
func (s *server) admitFollower(
	w http.ResponseWriter, r *http.Request, caller followerCaller, sessionID string, follow bool, missing string, parent func() bool,
) (model.Actor, bool) {
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	everyRow := viewerSeesEveryRow(viewer)
	if !everyRow && !s.requireFollowerSession(w, r, caller, sessionID, follow, missing, nil) {
		return model.Actor{}, false
	}
	actor, ok := s.askFollowerActor(w, r, caller, sessionID)
	if !ok || !everyRow {
		return actor, ok
	}
	return actor, s.requireFollowerSession(w, r, caller, sessionID, follow, missing, parent)
}

func (s *server) requireFollowerSession(
	w http.ResponseWriter, r *http.Request, caller followerCaller, sessionID string, follow bool, missing string, parent func() bool,
) bool {
	seen, err := s.seesFollower(r.Context(), caller, sessionID, follow)
	switch {
	case err == nil && seen:
		return true
	case parent != nil && !parent():
	case err != nil:
		s.writeEnvoyError(w, r, err)
	case follow:
		writeError(w, r, apicode.FollowerInput, "this id cannot be added")
	default:
		writeError(w, r, apicode.FollowerNotFound, missing)
	}
	return false
}

func (s *server) seesFollower(ctx context.Context, caller followerCaller, sessionID string, follow bool) (bool, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return false, err
	}
	itself := caller.names(sessionID)
	switch {
	case viewer.Session != "" && viewer.Session == sessionID:
		return true, nil
	case !itself && !caller.human && !caller.person:
		// askFollowerActor refuses this caller every session but its own, so nothing here depends on the id.
		return true, nil
	case !follow && viewerSeesEveryRow(viewer):
		return true, nil
	case !follow:
		// A removal answers as the list does, so it takes an id that the list leaves out as one that does not follow.
		seen, err := s.sessionsInList(ctx, []string{sessionID}, viewer)
		return seen[sessionID], err
	case !itself:
		seen, err := s.seenSessions(ctx, []string{sessionID})
		return seen[sessionID], err
	}
	ctx = asof.WithoutCut(ctx)
	seen, err := s.projectVisibleSessions(ctx, []string{sessionID}, viewer)
	if err != nil || seen[sessionID] {
		return seen[sessionID], err
	}
	stored, err := sessionIsStored(ctx, s.deps.Store.Pool, sessionID)
	return err == nil && !stored, err
}

func (s *server) readFollowerCaller(w http.ResponseWriter, r *http.Request) (followerCaller, bool) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return followerCaller{}, false
	}
	caller := followerCaller{actor: actor.Recorded(), human: human}
	if human {
		return caller, true
	}
	if !credentialProvesSession(actor) {
		// The first use of a session that the body names takes its projects from the credential. A session that the
		// credential proves goes without it, so its follow is stored with no act.
		caller.actor = actor
	}
	var input actorInput
	caller.person = s.callerHoldsScope(r, model.ScopePerson)
	if caller.person {
		if !s.decodeOptionalJSON(w, r, &input) {
			return followerCaller{}, false
		}
	} else if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return followerCaller{}, false
	}
	caller.named = input.Actor
	return caller, true
}
