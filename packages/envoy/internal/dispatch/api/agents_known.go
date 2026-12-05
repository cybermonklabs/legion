package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
// holds any record of, in the order of $1, with the title the registry copy holds. Each record is
// read through an index keyed by the session, so a batch of a hundred ids costs a hundred probes
// of each index and never a scan of a table that grows with use:
//
//   - the registry copy: the route_roster row's sessions, the listener's last list of live and
//     unresponsive sessions that GET /api/v1/agents lists (migration 0159), read whatever its age,
//     since a session it ever listed existed. It is one row of a few hundred entries, unnested
//     once.
//   - agent activity: an event a session wrote, which is every ask, comment, reply, claim, document
//     version and handoff a session made: the newest of them events' own rule passes, which
//     dispatch_session_last_event (plan D6, form F3, migration 20261129182417) reads as the owner
//     through events_session_actor_created_at_idx (0026), read by its id under row security,
//     since under row security no index serves the actor's expression.
//   - the conversation's roots: a message targeted at the session (messages_session_roots, 0051),
//     by the target 'session:<id>' worked out for each asked id in a sub-select run with offset 0,
//     so the probe compares the index's column with a plain value: a concatenation of the asked
//     id written in the probe calls textcat, which is not leakproof (plan D6, form F1).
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
//
// Of the sessions with a record it keeps those the request's viewer sees, by the rule the agents
// list keeps (agentSessionSeen, access.SessionClause), in the same statement, so the batch stays
// one round trip: a row for a session the caller cannot see would show the caller that it exists.
var knownSessionsStatement = `
	with listed as (
		select distinct on (entry->>'session_id')
		       entry->>'session_id' as id, nullif(entry->>'title', '') as title
		from route_roster roster, jsonb_array_elements(roster.sessions) entry
		order by entry->>'session_id'
	)
	select asked.id, listed.title
	from (
		select asked.id, asked.position, 'session:' || asked.id as target
		from unnest($1::text[]) with ordinality as asked (id, position)
		offset 0
	) asked
	left join listed on listed.id = asked.id
	where (listed.id is not null
	   or exists (select 1 from public.dispatch_session_last_event(asked.id) newest
	              where exists (select 1 from events e where e.id = newest.id))
	   or exists (select 1 from messages m
	              where m.in_reply_to is null and m.target = asked.target)
	   or exists (select 1 from message_deliveries d where d.session_id = asked.id)
	   or exists (select 1 from comment_deliveries c where c.session_id = asked.id)
	   or exists (select 1 from artifacts a where a.session_id = asked.id)
	   or exists (select 1 from ask_followers f where f.session_id = asked.id))
	  and ` + agentSessionSeen("asked.id") + `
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
// It answers only what its caller could already learn, so it admits exactly the callers GET
// /api/v1/agents/{session_id}/messages admits: the `person` scope its caller rule implies
// (callerPerson), and actingPerson, which that read opens with too. That read already tells such a
// caller whether a session has a conversation, one id per request. So `session` means here what it means on
// every route, the session the request acts for, and a credential that proved a session is
// refused one naming another (403 ACTOR_SESSION_MISMATCH). It answers only the sessions the
// caller sees, as the agents list does (access.SessionClause, knownSessionsOf): a session the
// caller cannot see is answered as one Dispatch holds no record of.
//
// `id` is held to its rule before anything is read, each refusal 400 INVALID_QUERY naming it: no
// `id` at all, more than contracts.KnownSessionsMax of them (counted as sent, duplicates
// included), a value that is no session id by text.IsSessionID, the rule every route that takes a
// session id applies, and one longer than knownSessionIDMax. A parameter the route does not take
// is read by nothing, so it changes no answer (no_reach_test.go,
// TestTheStoreAddsNoReachAndNoReadChangesShape).
func (s *server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	sessions, err := s.knownSessionsOf(r.Context(), r.URL.Query()["id"])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, knownSessions{Sessions: sessions})
}

// knownSessionsOf is the work GET /api/v1/agents/known and GET /api/v2/known-sessions
// (listKnownSessionsV2) both do once each has read its caller as the acting person: asked held to
// the rule listKnownSessions describes, a refusal 400 INVALID_QUERY naming id, and then the
// sessions of asked Dispatch holds any record of and the caller's viewer sees, as the agents list
// keeps them (knownSessionsStatement), in the order asked, each once, [] for none.
func (s *server) knownSessionsOf(ctx context.Context, asked []string) ([]knownSession, error) {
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

	rows, err := s.deps.Store.Pool.Query(ctx, knownSessionsStatement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []knownSession{}
	for rows.Next() {
		var session knownSession
		if err := rows.Scan(&session.SessionID, &session.Title); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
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
// answers (knownSessionsOf), to the callers it admits (actingPerson behind the row's person
// scope), as one page of the list envelope.
func (s *server) listKnownSessionsV2(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	query := v2Query[knownSessionsV2Query](r)
	sessions, err := s.knownSessionsOf(r.Context(), query.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(sessions, query.pageQuery))
}
