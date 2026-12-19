package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A follower of an ask, and a session that follows a comment thread, is sent each later answer,
// edit and reply there on its own topic, and an issue's route each comment on the issue. Each is a
// way to a session that does not pass through a message's check of its writer, so each is held to
// that check (routeReached): a follow is taken only where a message of its writer would reach the
// session (followReached), an unfollow of a session its writer may not reach answers as one of a
// session that does not follow and changes nothing (followReach), and the outbox sends a copy
// through an issue's route, an ask's follower, a session a comment's thread or document names (a
// writer there, a follower, a credited author), and the event of a follow or an unfollow to the
// session it names, only where a message of the event's writer would (writerJudge, which it
// reads as outbox.Deps.WriterJudge), so a route or a follower row that
// someone who may reach the session stored carries no text of a writer who may not. The lists of
// followers name no session their reader reads nothing of, nor one the listener's roster could
// not clear (hiddenSessionsOf), as the subscriber lists name none.

// writerReaches reports whether writer may reach route by a post on the issue issueKey or the
// document artifactID, by the rule a message or a mention is held to (routeReached). A session
// route to the writer itself is reached: what a session wrote reaching that session is no other
// writer's reach. The follower routes ask it of a follow (followReached); the outbox judges an
// event's copies by the same rule through writerJudge.
func (s *server) writerReaches(ctx context.Context, writer model.Actor, issueKey, artifactID *string, route model.Route) (bool, error) {
	if route.Kind == "session" && writer.SameAs(model.Actor{Kind: "session", ID: route.ID}) {
		return true, nil
	}
	return s.routeReached(ctx, postWriter{author: writer, issueKey: issueKey, artifactID: artifactID}, route)
}

// writerJudge is writer's reach for the copies of one post - an event the outbox sends, on the
// issue issueKey or the document artifactID - judged route by route by the rule writerReaches holds
// a message to; the outbox asks it once per event (Background.WriterJudge). What the rule needs of
// the writer and of the listener it reads once for the event, on its first session route, however
// many sessions the event's copies go to: the writer's projects, and the route roster, the
// listener's list of its sessions as Dispatch keeps it (routeRosterOrUnknown), which asks the
// listener itself only once that is stale, once for every process. routeReached reads one
// session's record from the listener per route instead.
//
// A role is judged as writerReaches judges it (roleReached), and a session by the roles the roster
// records it holding (sessionReached). A session the answered roster does not list holds none - a
// stopped session's record carries no roles, and the listener holds no other - and is reached, as
// routeReached reaches it. A writer that sees every project (seesEveryProject) reaches every
// session with no read of the roster, and a session reaches its own copies.
//
// While the roster is unanswered - the listener does not answer, answers late, or is refilling its
// list - a session the roster cannot clear is not judged reached: the judgment is the roster's
// error, so the event backs off with that copy still owed. A session the Legion agent registry can
// hold no entry of (legionAgentSessionID) is no agent, and so holds no Legion role, and its copy
// goes even then: a listener outage holds back no copy to a session that is not an agent, the rule
// #10613 holds the agent registry's outage to.
func (s *server) writerJudge(ctx context.Context, writer model.Actor, issueKey, artifactID *string) func(model.Route) (bool, error) {
	post := postWriter{author: writer, issueKey: issueKey, artifactID: artifactID}
	var read sync.Once
	var every bool
	var roster routeRoster
	var readErr error
	return func(route model.Route) (bool, error) {
		switch {
		case route.Kind == "role":
			_, _, reached, err := s.roleReached(ctx, post, route.ID)
			return reached, err
		case route.Kind != "session" || s.deps.Envoy == nil:
			return true, nil
		case writer.SameAs(model.Actor{Kind: "session", ID: route.ID}):
			return true, nil
		}
		read.Do(func() {
			viewer, err := access.RecordedViewer(ctx, s.deps.Store.Pool, writer)
			if err != nil {
				readErr = err
				return
			}
			if every = seesEveryProject(viewer); !every {
				roster = s.routeRosterOrUnknown(ctx)
			}
		})
		switch {
		case readErr != nil:
			return false, readErr
		case every:
			return true, nil
		case roster.answered:
			at, listed := roster.entries[route.ID]
			if !listed {
				return true, nil
			}
			return s.sessionReached(ctx, post, roster.sessions[at].Roles)
		case !legionAgentSessionID(route.ID):
			return true, nil
		case roster.err != nil:
			return false, roster.err
		}
		return false, fmt.Errorf("%w: the listener's list of sessions is unanswered (%s)", envoy.ErrUnavailable, roster.reason)
	}
}

// legionAgentSessionID is whether id is a session id the listener's Legion agent registry can hold
// an entry of: one key token of its bucket - letters, digits, '-' and '_' - of at most 128 bytes.
// The registry refuses every other id, so a session of another id is no Legion agent. #10613 adds
// this rule as listenerwire.IsLegionAgentSessionID; whichever of #10785 and #10613 merges second
// calls that one and deletes this.
func legionAgentSessionID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for index := range len(id) {
		switch c := id[index]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// followReach reports whether actor may reach sessionID by a post on own, the ask or the thread a
// follow or an unfollow names (writerReaches), and ok is false once it has written the answer of a
// read that failed: as writeEnvoyError answers it, 503 ENVOY_UNAVAILABLE for the listener's. Its
// caller runs it before the write's transaction opens, since the read may call the listener
// (envoy_resolve.go), and writes nothing where the session is not reached: a follow is refused
// (followReached), and an unfollow answers as one of a session that does not follow, so neither
// answer tells actor more of the session than a message to it would, whether the session follows
// or not.
func (s *server) followReach(w http.ResponseWriter, r *http.Request, actor model.Actor, own owner, sessionID string) (reached, ok bool) {
	reached, err := s.writerReaches(r.Context(), actor, own.IssueKey, own.ArtifactID, model.Route{Kind: "session", ID: sessionID})
	if err != nil {
		s.writeEnvoyError(w, r, err)
		return false, false
	}
	return reached, true
}

// followReached is followReach for a follow, and writes the refusal where actor may not reach the
// session: 400 FOLLOWER_INPUT with the text a message of actor's to the session fails with
// (contracts.NoLiveSession and the id).
func (s *server) followReached(w http.ResponseWriter, r *http.Request, actor model.Actor, own owner, sessionID string) bool {
	reached, ok := s.followReach(w, r, actor, own, sessionID)
	if ok && !reached {
		writeError(w, r, apicode.FollowerInput, contracts.NoLiveSession+" "+sessionID)
	}
	return ok && reached
}

// hiddenSessionsOf is the ids of sessions that the reader viewerOf answers for reads nothing of
// (hiddenSessions): each that holds a Legion role of a project the reader does not see, by the
// route roster's record of the session. A list of an ask's or a thread's followers leaves such a
// session out. Who sees what is read as it stands now, as viewerOf reads it (asof.WithoutCut), at a
// cut too, so a list read at a cut names no agent its reader may not read today. The reader is
// read first, and a reader that sees every project (seesEveryProject) reads no roster, so a read
// of an ask a session follows in a deployment that holds no private project asks the listener
// nothing more than it did. For every other reader, a roster the listener did not answer clears
// no session, so every session of sessions is hidden, as a subscriber list leaves out a session
// whose read failed: a list a listener outage left unread names no agent the reader may not read,
// and the read still answers. A server with no listener configured judges no session, as
// routeReached reaches every session then.
func (s *server) hiddenSessionsOf(ctx context.Context, sessions []string, viewerOf func(context.Context) (model.Viewer, error)) (map[string]bool, error) {
	if len(sessions) == 0 || s.deps.Envoy == nil {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	viewer, err := viewerOf(ctx)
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
func (s *server) askFollowersSeenBy(ctx context.Context, followers map[string][]model.AskFollower, viewerOf func(context.Context) (model.Viewer, error)) error {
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

// readAskFollowersSeenBy is the followers of each of askIDs, keyed by the ask's id, each in the
// order it followed, less every session who, the reader of an ask read, reads nothing of
// (askFollowersSeenBy, readerViewer). An ask's read and the threads of the Inbox and of an issue's
// ask list read them here. With no cut, and no projects of the request's own credential on ctx
// (requestViewer), who's projects are those of the person who records (access.RecordedViewer), and
// they ride in the follower read itself (access.RecordedViewerSource), so the reach of the list
// costs a read no statement of its own. At a cut the followers are those of the cut, read on its
// shadow, and who's projects are read beside them as they stand now (hiddenSessionsOf), since a
// statement bound at the cut reads no access table; a request that carries its credential's
// projects reads those, as readerViewer does.
func (s *server) readAskFollowersSeenBy(ctx context.Context, askIDs []string, who model.Actor) (map[string][]model.AskFollower, error) {
	_, atCut := asof.CutFrom(ctx)
	_, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if atCut || carried {
		followers, err := s.loadInboxAskFollowers(ctx, s.deps.Store.Pool, askIDs)
		if err != nil {
			return nil, err
		}
		return followers, s.askFollowersSeenBy(ctx, followers, func(ctx context.Context) (model.Viewer, error) { return s.readerViewer(ctx, who) })
	}
	followers := make(map[string][]model.AskFollower, len(askIDs))
	for _, askID := range askIDs {
		followers[askID] = []model.AskFollower{}
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select v.sees, v.restricted, v.private, f.ask_id::text, f.session_id, f.since
		from `+access.RecordedViewerSource("v")+`
		left join ask_followers f on f.ask_id = any($5::uuid[])
		order by f.ask_id, f.since, f.session_id
	`, append(access.RecordedViewerArgs(who), askIDs)...)
	if err != nil {
		return nil, fmt.Errorf("load ask followers with what their reader sees: %w", err)
	}
	defer rows.Close()
	var viewer model.Viewer
	for rows.Next() {
		var sees []string
		var restricted, private bool
		var askID, sessionID *string
		var since *time.Time
		if err := rows.Scan(&sees, &restricted, &private, &askID, &sessionID, &since); err != nil {
			return nil, fmt.Errorf("scan ask follower: %w", err)
		}
		viewer = access.RecordedViewerOf(who, sees, restricted, private)
		if askID != nil {
			followers[*askID] = append(followers[*askID], model.AskFollower{SessionID: *sessionID, Since: *since})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load ask followers with what their reader sees: %w", err)
	}
	return followers, s.askFollowersSeenBy(ctx, followers, func(context.Context) (model.Viewer, error) { return viewer, nil })
}
