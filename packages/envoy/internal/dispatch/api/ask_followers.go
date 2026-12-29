package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if err := s.projectAskFollowers(r.Context(), projectionViewer(r.Context()), []askFollowerList{{ask: askID, followers: &followers}}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, askFollowersRead{Followers: followers})
}

type askFollowerList struct {
	ask       string
	followers *[]model.AskFollower
}

// projectAskFollowers leaves in each list the followers that viewer finds there.
func (s *server) projectAskFollowers(ctx context.Context, viewer model.Viewer, lists []askFollowerList) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	var sessions []string
	for _, list := range lists {
		for _, follower := range *list.followers {
			sessions = append(sessions, follower.SessionID)
		}
	}
	if len(sessions) == 0 {
		return nil
	}
	seen, err := s.sessionsInList(ctx, sessions, viewer)
	if err != nil {
		return err
	}
	for _, list := range lists {
		*list.followers = slices.DeleteFunc(slices.Clone(*list.followers), func(follower model.AskFollower) bool {
			return !seen[follower.SessionID]
		})
	}
	return shownAskFollowers(withHeldViewer(ctx, viewer), s.deps.Store.Pool, lists)
}

// shownAskFollowers leaves in each list, of sessions that ctx's reader sees, those that the reader finds there by what they
// follow the ask for (shownReasons). Such a follow starts, for that reader, with the first entry that shows it.
func shownAskFollowers(ctx context.Context, q store.Queryer, lists []askFollowerList) error {
	viewer := viewerFrom(ctx)
	var askIDs []string
	for _, list := range lists {
		if len(*list.followers) != 0 {
			askIDs = append(askIDs, list.ask)
		}
	}
	if len(askIDs) == 0 {
		return nil
	}
	if every, err := seesEveryWriter(ctx, q); err != nil || every {
		return err
	}
	reasons, err := askFollowReasons(ctx, q, askIDs)
	if err != nil {
		return err
	}
	var namings []agentNaming
	for _, list := range lists {
		for _, follower := range *list.followers {
			namings = append(namings, agentNaming{Agent: follower.SessionID, Reasons: reasons[list.ask][follower.SessionID]})
		}
	}
	shown, err := shownReasons(ctx, q, namings)
	if err != nil {
		return err
	}
	at := 0
	for _, list := range lists {
		found, moved := make([]model.AskFollower, 0, len(*list.followers)), false
		for _, follower := range *list.followers {
			all, shows := namings[at].Reasons, shown[at]
			at++
			switch {
			case len(shows) == 0 && follower.SessionID != viewer.Session:
				continue
			case len(shows) != 0 && !shows[0].At.Equal(all[0].At):
				follower.Since, moved = shows[0].At, true
			}
			found = append(found, follower)
		}
		if moved {
			slices.SortStableFunc(found, func(a, b model.AskFollower) int { return a.Since.Compare(b.Since) })
		}
		*list.followers = found
	}
	return nil
}

// findsAskFollower is whether ctx's caller finds the session among the followers of the ask, where it follows the ask.
func findsAskFollower(ctx context.Context, q store.Queryer, askID, sessionID string) (bool, error) {
	if viewerFrom(ctx).Session == sessionID {
		return true, nil
	}
	if every, err := seesEveryWriter(ctx, q); err != nil || every {
		return every, err
	}
	reasons, err := askFollowReasons(ctx, q, []string{askID})
	if err != nil {
		return false, err
	}
	shown, err := shownReasons(ctx, q, []agentNaming{{Agent: sessionID, Reasons: reasons[askID][sessionID]}})
	if err != nil {
		return false, err
	}
	return len(shown[0]) != 0, nil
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

const askFollowerRemoveScope = followerRemoveScope + " An agent that the caller can see gets the same answer, and stays " +
	"following, where it follows the question only through entries of its own whose writer Dispatch hides from the caller."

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
	if caller.person && (sessionErr != nil || asTheSession.ID != sessionID) {
		acting, ok := s.actingPerson(w, r)
		if !ok {
			return model.Actor{}, false
		}
		return s.actSessionFromBody(w, r, acting, caller.named)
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
	mutation := goingMutation(r.Context())
	if err := mutation.checkFollower(r.Context(), tx, askID, sessionID); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	// A run's plan names its own session, which checkFollower has just compared.
	found := mutation != nil
	if !found {
		if found, err = findsAskFollower(r.Context(), tx, askID, sessionID); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
	}
	if !follow && !found {
		writeError(w, r, apicode.FollowerNotFound, askNotFollowed)
		return false
	}
	eventType := "ask.follower_added"
	var changed bool
	var held graphstore.Uncaused
	if follow {
		var followed asks.Followed
		followed, err = asks.Follow(r.Context(), tx, askID, sessionID, actor, time.Now(), graphstore.NoEvent)
		changed, held = followed.Added || !found, followed.Uncaused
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

func (s *server) admitFollower(
	w http.ResponseWriter, r *http.Request, caller followerCaller, sessionID string, follow bool, missing string, parent func() bool,
) (model.Actor, bool) {
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	everyRow := access.SeesEveryRow(viewer)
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
		return true, nil
	case !follow && access.SeesEveryRow(viewer):
		return true, nil
	case !follow:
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

func followerCallerOf(actor model.Actor, human bool) followerCaller {
	if human || credentialProvesSession(actor) {
		actor = actor.Recorded()
	}
	return followerCaller{actor: actor, human: human}
}

func (s *server) readFollowerCaller(w http.ResponseWriter, r *http.Request) (followerCaller, bool) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return followerCaller{}, false
	}
	caller := followerCallerOf(actor, human)
	if human {
		return caller, true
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
