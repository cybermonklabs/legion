package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A follower of an ask, and a session that follows a comment thread, is sent each later answer,
// edit and reply there on its own topic, and an issue's route each comment on the issue. Each is a
// way to a session that does not pass through a message's check of its writer, so each is held to
// that check (routeReached): a follow is taken only where a message of its writer would reach the
// session (followReached), and the outbox sends a copy through an issue's route, an ask's follower
// or a thread's follow only where a message of the copy's writer would (writerReaches, which it
// reads as outbox.Deps.WriterReaches), so a route or a follower row that someone who may reach the
// session stored carries no text of a writer who may not. The lists of followers name no session
// their reader reads nothing of, nor one the listener's roster could not clear (hiddenSessionsOf),
// as the subscriber lists name none.

// writerReaches reports whether writer may reach route by a post on the issue issueKey or the
// document artifactID, by the rule a message or a mention is held to (routeReached). A session
// route to the writer itself is reached: what a session wrote reaching that session is no other
// writer's reach. The follower routes ask it of a follow (followReached), and the outbox asks it,
// through Background.WriterReaches, of each copy it sends through a route or a follow.
func (s *server) writerReaches(ctx context.Context, writer model.Actor, issueKey, artifactID *string, route model.Route) (bool, error) {
	if route.Kind == "session" && writer.SameAs(model.Actor{Kind: "session", ID: route.ID}) {
		return true, nil
	}
	return s.routeReached(ctx, postWriter{author: writer, issueKey: issueKey, artifactID: artifactID}, route)
}

// followReached reports whether actor may put sessionID on the followers of an ask or a thread of
// own, the ask or the thread being the post (writerReaches), and writes the refusal where it may
// not: 400 FOLLOWER_INPUT with the text a message of actor's to the session fails with
// (contracts.NoLiveSession and the id), so the refusal tells actor no more of the session than
// that message would. A read that fails is answered as writeEnvoyError answers it, 503
// ENVOY_UNAVAILABLE for the listener's. Its caller runs it before the follow's transaction opens,
// since the read may call the listener (envoy_resolve.go), and writes nothing once it answers
// false.
func (s *server) followReached(w http.ResponseWriter, r *http.Request, actor model.Actor, own owner, sessionID string) bool {
	reached, err := s.writerReaches(r.Context(), actor, own.IssueKey, own.ArtifactID, model.Route{Kind: "session", ID: sessionID})
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return false
	}
	if !reached {
		writeError(w, r, apicode.FollowerInput, contracts.NoLiveSession+" "+sessionID)
		return false
	}
	return true
}

// hiddenSessionsOf is the ids of sessions that the reader viewerOf answers for reads nothing of
// (hiddenSessions): each that holds a Legion role of a project the reader does not see, by the
// route roster's record of the session. A list of an ask's or a thread's followers leaves such a
// session out. The reader is read first, and a reader that sees every project (seesEveryProject)
// reads no roster, so a read of an ask a session follows in a deployment that holds no private
// project asks the listener nothing more than it did. For every other reader, a roster the
// listener did not answer clears no session, so every session of sessions is hidden, as a
// subscriber list leaves out a session whose read failed: a list a listener outage left unread
// names no agent the reader may not read, and the read still answers. A server with no listener
// configured judges no session, as routeReached reaches every session then.
func (s *server) hiddenSessionsOf(ctx context.Context, sessions []string, viewerOf func() (model.Viewer, error)) (map[string]bool, error) {
	if len(sessions) == 0 || s.deps.Envoy == nil {
		return nil, nil
	}
	viewer, err := viewerOf()
	if err != nil || seesEveryProject(viewer) {
		return nil, err
	}
	roster := s.routeRosterOrUnknown(ctx)
	if !roster.answered {
		hidden := make(map[string]bool, len(sessions))
		for _, sessionID := range sessions {
			hidden[sessionID] = true
		}
		return hidden, nil
	}
	listed := make([]envoy.Session, len(sessions))
	for index, sessionID := range sessions {
		listed[index] = envoy.Session{SessionID: sessionID}
		if at, held := roster.entries[sessionID]; held {
			listed[index] = roster.sessions[at]
		}
	}
	return s.hiddenSessions(ctx, viewer, listed)
}

// askFollowersSeenBy leaves out of followers, each ask's followers keyed by its id, every session
// the reader viewerOf answers for reads nothing of (hiddenSessionsOf), in one read for all of
// them.
func (s *server) askFollowersSeenBy(ctx context.Context, followers map[string][]model.AskFollower, viewerOf func() (model.Viewer, error)) error {
	var sessions []string
	for _, list := range followers {
		for _, follower := range list {
			sessions = append(sessions, follower.SessionID)
		}
	}
	hidden, err := s.hiddenSessionsOf(ctx, sessions, viewerOf)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for askID, list := range followers {
		kept := make([]model.AskFollower, 0, len(list))
		for _, follower := range list {
			if !hidden[follower.SessionID] {
				kept = append(kept, follower)
			}
		}
		followers[askID] = kept
	}
	return nil
}
