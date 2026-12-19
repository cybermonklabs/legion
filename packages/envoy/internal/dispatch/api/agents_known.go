package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// knownSession is one session GET /api/v1/agents/known and GET /api/v2/known-sessions found a
// record of. Title is the title the registry copy holds for it, and null where that copy does not
// list the session or lists it with no title: no table of Dispatch's own keeps a session's title.
type knownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
}

// knownSessions is GET /api/v1/agents/known's answer: the asked sessions Dispatch has any record
// of, in the order they were asked, each once.
type knownSessions struct {
	Sessions []knownSession `json:"sessions"`
}

// knownSessionsStatement answers, in one statement, which of the session ids $1 names Dispatch
// holds any record of, in the order of $1, with the title the registry copy holds and the roles it
// lists beside that title (knownTitlesSeenBy). Each record is read through an index keyed by the
// session, so a batch of a hundred ids costs a hundred probes of each index and never a scan of a
// table that grows with use:
//
//   - the registry copy: the route_roster row's sessions, the listener's last list of live and
//     unresponsive sessions that GET /api/v1/agents lists (migration 0159), read whatever its age,
//     since a session it ever listed existed. It is one row of a few hundred entries, unnested
//     once.
//   - agent activity: an event a session wrote (events_session_actor_created_at_idx, 0026), which
//     is every ask, comment, reply, claim, document version and handoff a session made.
//   - the conversation's roots: a message targeted at the session (messages_session_roots, 0051).
//   - message deliveries: an attempt to deliver a message to the session, a broadcast copy among
//     them (message_deliveries_session, 0051).
//   - comment deliveries: a mention delivered to the session (comment_deliveries_session, 0146).
//   - the conversation's files and images (artifacts_session_id, 0071).
//   - ask followers: an ask the session follows, whose answers Dispatch delivers to it
//     (ask_followers_session_id).
//
// An answer delivered to a session is one of these but in one case: an ask's answer reaches the
// ask's followers, a comment its mentions and a message its deliveries. The events whose
// published_destinations name the session's topic are not read: no index serves that array for
// every event (the partial events_person_words_destinations, 20261125131000, serves it for a
// person's events of five types alone), and every such event reached the session through one of
// the rows above, but for that case. It is an answer whose text names a session that does not
// follow the ask (model.AskAnsweredEventPayload.NamedTargets), which reaches the session with none
// of those rows: such a session is counted by its own activity or the registry copy, and an
// answer that named it alone is no record here, since no index serves named_targets or
// published_destinations for every event. A person's own marks on a conversation
// (user_agent_state, user_agent_read, user_agent_reply_read) are not counted either: they are one
// viewer's, and a person may write one for any id at all.
//
// A session whose only trace is a live registration younger than the stored copy (at most
// routeRosterTTL old) has no record here yet; a caller asks this route only for the sessions the
// live registry, GET /api/v1/agents, does not list.
const knownSessionsStatement = `
	with listed as (
		select distinct on (entry->>'session_id')
		       entry->>'session_id' as id, nullif(entry->>'title', '') as title, entry->'roles' as roles
		from route_roster roster, jsonb_array_elements(roster.sessions) entry
		order by entry->>'session_id'
	)
	select asked.id, listed.title, listed.roles
	from unnest($1::text[]) with ordinality as asked (id, position)
	left join listed on listed.id = asked.id
	where listed.id is not null
	   or exists (select 1 from events e
	              where e.actor->>'kind' = 'session' and e.actor->>'id' = asked.id)
	   or exists (select 1 from messages m
	              where m.in_reply_to is null and m.target = 'session:' || asked.id)
	   or exists (select 1 from message_deliveries d where d.session_id = asked.id)
	   or exists (select 1 from comment_deliveries c where c.session_id = asked.id)
	   or exists (select 1 from artifacts a where a.session_id = asked.id)
	   or exists (select 1 from ask_followers f where f.session_id = asked.id)
	order by asked.position`

// knownSessionIDMax is the longest session id, in bytes, GET /api/v1/agents/known answers for. The
// route exists to tell a page whether a dispatch://agent/<session id> reference it holds links,
// and text names a session only while the reference's target id, which for a session is the id
// itself (text.TargetID; the dashboard's routeTarget alike), holds at most text.MaxTargetBytes:
// past that the text is no reference, so a longer id is one no page asks about.
const knownSessionIDMax = text.MaxTargetBytes

// listKnownSessions answers which of the sessions a page references Dispatch holds any record of,
// so a dispatch://agent/<session id> reference links where its conversation exists - an ended
// session's included, which the live registry no longer lists - and not where no agent ever held
// the id. A page asks once for every such reference it holds (knownSessionsStatement reads them
// in one statement), naming each in `id`, 1 to contracts.KnownSessionsMax times.
//
// The record of a session belongs to no project, so every authenticated caller reads it, as every
// caller reads the people list (listUsers). Its title is the listener's word on the session, so a
// session that is the agent of a project the caller does not see, by the stored copy the title
// comes from or by the listener's current list, answers with none (knownTitlesSeenBy). The route
// takes no `session` parameter, so one a request sends is read by nothing.
//
// `id` is held to its rule before anything is read, each refusal 400 INVALID_QUERY naming it: no
// `id` at all, more than contracts.KnownSessionsMax of them (counted as sent, duplicates
// included), a value that is no session id by text.IsSessionID, the rule every route that takes a
// session id applies, and one longer than knownSessionIDMax. A parameter the route does not take
// is read by nothing, so it changes no answer (no_reach_test.go,
// TestTheStoreAddsNoReachAndNoReadChangesShape).
func (s *server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	sessions, listed, err := s.knownSessionsOf(r.Context(), r.URL.Query()["id"])
	if err == nil {
		err = s.knownTitlesSeenBy(r, sessions, listed)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, knownSessions{Sessions: sessions})
}

// knownSessionsOf is the work GET /api/v1/agents/known and GET /api/v2/known-sessions
// (listKnownSessionsV2) both do once each has authenticated its caller: asked held to
// the rule listKnownSessions describes, a refusal 400 INVALID_QUERY naming id, and then the
// sessions of asked Dispatch holds any record of, in the order asked, each once, [] for none.
// listed is each of those sessions as the registry copy its title came from lists it, by its id and
// the roles that copy lists beside the title, none where the copy does not list it.
func (s *server) knownSessionsOf(ctx context.Context, asked []string) (sessions []knownSession, listed []envoy.Session, err error) {
	switch {
	case len(asked) == 0:
		return nil, nil, errorf(apicode.InvalidQuery,
			"id is required: name each session id asked about in an id parameter of its own, 1 to %d of them",
			contracts.KnownSessionsMax)
	case len(asked) > contracts.KnownSessionsMax:
		return nil, nil, errorf(apicode.InvalidQuery,
			"id names at most %d session ids (%d named)", contracts.KnownSessionsMax, len(asked))
	}
	ids := make([]string, 0, len(asked))
	for _, id := range asked {
		if len(id) > knownSessionIDMax {
			return nil, nil, errorf(apicode.InvalidQuery,
				"id names a session id of %d bytes, and no reference in text names one longer than %d",
				len(id), knownSessionIDMax)
		}
		if !text.IsSessionID(id) {
			return nil, nil, errorf(apicode.InvalidQuery,
				"id %q is not a session id: one is not empty and holds no whitespace, no control "+
					"character and none of the characters that end a reference in text", id)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	rows, err := s.deps.Store.Pool.Query(ctx, knownSessionsStatement, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	sessions = []knownSession{}
	for rows.Next() {
		var session knownSession
		var roles []string
		if err := rows.Scan(&session.SessionID, &session.Title, &roles); err != nil {
			return nil, nil, err
		}
		sessions = append(sessions, session)
		listed = append(listed, envoy.Session{SessionID: session.SessionID, Roles: roles})
	}
	return sessions, listed, rows.Err()
}

// knownSessionsV2Query is GET /api/v2/known-sessions's query: the session ids asked about, as GET
// /api/v1/agents/known takes them, and the page of the answer.
type knownSessionsV2Query struct {
	pageQuery
	// ID is one session id asked about, repeated: 1 to contracts.KnownSessionsMax of them, each a
	// session id (text.IsSessionID) of at most knownSessionIDMax bytes.
	ID []string `query:"id"`
}

// listKnownSessionsV2 answers GET /api/v2/known-sessions: the sessions GET /api/v1/agents/known
// answers (knownSessionsOf), to every authenticated caller, as one page of the list envelope.
func (s *server) listKnownSessionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[knownSessionsV2Query](r)
	sessions, listed, err := s.knownSessionsOf(r.Context(), query.ID)
	if err == nil {
		err = s.knownTitlesSeenBy(r, sessions, listed)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(sessions, query.pageQuery))
}

// knownTitlesSeenBy blanks the title of each of sessions that the caller of r may not read
// (hiddenSessions): a session that holds a Legion role of a project the caller does not see, by
// listed, the roles the registry copy lists beside the title (knownSessionsOf), or by the roles the
// listener's current list names for it where the listener answered (routeRosterOrUnknown). The
// title and the copy's roles are one entry of one stored copy, so while the listener does not
// answer, and when its newer list no longer names the session, a title still shows only where the
// copy it came from says its session held no such role; and a copy taken after the session
// registered its title and before it claimed its role shows no title once the listener names that
// role. The title is the listener's word on that project's agent; the session's id, which the
// caller asked about, stays. Where no session asked about has a title nothing more is read, and
// where no session holds a Legion role by either list the caller's projects are not read.
func (s *server) knownTitlesSeenBy(r *http.Request, sessions []knownSession, listed []envoy.Session) error {
	if !slices.ContainsFunc(sessions, func(known knownSession) bool { return known.Title != nil }) {
		return nil
	}
	if roster := s.routeRosterOrUnknown(r.Context()); roster.answered {
		for index := range listed {
			if at, held := roster.entries[listed[index].SessionID]; held {
				// The roster's sessions are shared and read-only, so the two lists join in a
				// slice of this read's own.
				listed[index].Roles = append(slices.Clone(listed[index].Roles), roster.sessions[at].Roles...)
			}
		}
	}
	if !holdALegionRole(listed) {
		return nil
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		return err
	}
	hidden, err := s.hiddenSessions(r.Context(), viewer, listed)
	if err != nil {
		return err
	}
	for index := range sessions {
		if hidden[sessions[index].SessionID] {
			sessions[index].Title = nil
		}
	}
	return nil
}
