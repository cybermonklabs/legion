package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// knownSession is one session GET /api/v1/agents/known and GET /api/v2/known-sessions found a
// record of. Title is the title the registry copy holds for it, and null where that copy does not
// list the session or lists it with no title: no table of Dispatch's own keeps a session's title.
type knownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
	state     string
	markedAt  string
	history   bool
	fields    bool
}

// knownSessions is GET /api/v1/agents/known's answer: the asked sessions Dispatch has any record
// of, in the order they were asked, each once.
type knownSessions struct {
	Sessions []knownSession `json:"sessions"`
}

// knownSessionsStatement answers, in one statement, which of the session ids $1 names Dispatch
// holds any record of, in the order of $1, with the title the registry copy holds. Each record is
// read through an index keyed by the session, or for a pending mention through the partial index
// of the pending attempts alone, so a batch of a hundred ids costs a hundred probes of each index
// and never a scan of a table that grows with use:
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
//   - comment deliveries: a mention delivered to the session (comment_deliveries_session, 0146),
//     or a mention of the session still pending, whose attempt names the session by its target
//     alone until the relay sends it and writes session_id (comment_deliveries_pending, a partial
//     index of the pending attempts alone, so its rows stay as few as the sends in flight). A
//     mention the relay gave up on with no answer names no session, and counts no more than any
//     other mention that was never delivered.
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
var knownSessionsStatement = `
	with listed as (
		select distinct on (entry->>'session_id')
		       entry->>'session_id' as id, nullif(entry->>'title', '') as title,
		       entry->>'state' as state, entry->>'marked_at' as marked_at, entry->'projects' as projects
		from route_roster roster, jsonb_array_elements(roster.sessions) entry
		where entry->>'state' is distinct from 'suspended' or jsonb_typeof(entry->'projects') = 'array'
		order by entry->>'session_id'
	)
	select asked.id, case when current_fields.visible then listed.title end,
	       coalesce(listed.state, ''), coalesce(listed.marked_at, ''),
	       case when listed.state = 'suspended' then history.recorded or exists (
	         select 1 from session_projects acted where acted.session_id = asked.id
	       ) else false end, current_fields.visible
	from unnest($1::text[]) with ordinality as asked (id, position)
	left join listed on listed.id = asked.id
	cross join lateral (
		select ` + access.RosterFieldsClause("asked.id", "listed.projects", "$2") + ` as visible
	) current_fields
	cross join lateral (
		select exists (select 1 from events e
		              where e.actor->>'kind' = 'session' and e.actor->>'id' = asked.id)
		   or exists (select 1 from messages m
		              where m.in_reply_to is null and m.target = 'session:' || asked.id)
		   or exists (select 1 from message_deliveries d where d.session_id = asked.id)
		   or exists (select 1 from comment_deliveries c
		              where c.session_id = asked.id or (c.state = 'pending' and c.target = 'session:' || asked.id))
		   or exists (select 1 from artifacts a where a.session_id = asked.id)
		   or exists (select 1 from ask_followers f where f.session_id = asked.id) as recorded
	) history
	where (listed.id is not null or history.recorded) and ` + access.SessionClause("asked.id", "$2") + `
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
	sessions, err := s.knownSessionsOf(r, r.URL.Query()["id"])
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
func (s *server) knownSessionsOf(r *http.Request, asked []string) ([]knownSession, error) {
	switch {
	case len(asked) == 0:
		return nil, errorf(apicode.InvalidQuery,
			"id is required: name each session id asked about in an id parameter of its own, 1 to %d of them",
			contracts.KnownSessionsMax)
	case len(asked) > contracts.KnownSessionsMax:
		return nil, errorf(apicode.InvalidQuery,
			"id names at most %d session ids (%d named)", contracts.KnownSessionsMax, len(asked))
	}
	ids := make([]string, 0, len(asked))
	for _, id := range asked {
		if len(id) > knownSessionIDMax {
			return nil, errorf(apicode.InvalidQuery,
				"id names a session id of %d bytes, and no reference in text names one longer than %d",
				len(id), knownSessionIDMax)
		}
		if !text.IsSessionID(id) {
			return nil, errorf(apicode.InvalidQuery,
				"id %q is not a session id: one is not empty and holds no whitespace, no control "+
					"character and none of the characters that end a reference in text", id)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	r, viewer, _, err := s.requestViewerOf(r)
	if err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), knownSessionsStatement, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []knownSession{}
	for rows.Next() {
		var session knownSession
		if err := rows.Scan(&session.SessionID, &session.Title, &session.state, &session.markedAt, &session.history, &session.fields); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	view := rosterView{server: s, request: r}
	defer view.close()
	visible := sessions[:0]
	for _, session := range sessions {
		switch {
		case !session.fields:
			if session.state != "suspended" || session.history {
				visible = append(visible, session)
			}
		case view.confirm(session.SessionID, session.state, session.markedAt):
			visible = append(visible, session)
		case session.history:
			session.Title = nil
			visible = append(visible, session)
		}
	}
	return visible, nil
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
	sessions, err := s.knownSessionsOf(r, query.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(sessions, query.pageQuery))
}
