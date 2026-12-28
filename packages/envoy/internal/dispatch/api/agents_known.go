package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type knownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
}

type knownSessions struct {
	Sessions []knownSession `json:"sessions"`
}

var knownSessionsEveryRow = `(` + access.ViewerFlag("$2", "all") + ` or (` + access.ViewerFlag("$2", "open") + ` and not ` + access.ViewerFlag("$2", "private") + `))`

// knownSessionsStatement answers an id with no stored row as sessionsInList does. What names such an id can be a follow
// that the lists keep from the reader. The policy on route_roster shows a limited member no live list, so a stored row is
// what makes a session known to them.
var knownSessionsStatement = `
	with listed as (
		select distinct on (entry->>'session_id')
		       entry->>'session_id' as id, nullif(entry->>'title', '') as title
		from route_roster roster, jsonb_array_elements(roster.sessions) entry
		order by entry->>'session_id'
	)
	select asked.id, case when ` + knownSessionsEveryRow + ` then listed.title
		when stored.present then stored.title
		when ` + access.SessionContentClause("asked.id", "$2") + ` then listed.title end
	from unnest($1::text[]) with ordinality as asked (id, position)
	cross join lateral (select 'session:' || asked.id as target offset 0) addressed
	left join listed on listed.id = asked.id
	left join lateral public.session_title_readable(asked.id, $2::jsonb) stored on true
	where ` + access.SessionClause("asked.id", "$2") + `
	  and (` + knownSessionsEveryRow + ` or listed.id is not null or asked.id = $2::jsonb->>'session'
	   or exists (select from public.agent_sessions kept where kept.id = asked.id)
	   or (select ` + access.EveryProjectClause("$2") + `))
	  and (listed.id is not null
	   or not ` + access.ViewerFlag("$2", "open") + ` and exists (select from public.agent_sessions kept where kept.id = asked.id)
	   or asked.id in (select e.actor->>'id' from events e
	                   where e.id = any(array(select found.id from public.dispatch_session_last_event_keys($1::text[]) found)))
	   or exists (select 1 from messages m
	              where m.in_reply_to is null and m.target = addressed.target)
	   or exists (select 1 from message_deliveries d where d.session_id = asked.id)
	   or exists (select 1 from comment_deliveries c
	              where c.session_id = asked.id or (c.state = 'pending' and c.target = addressed.target))
	   or exists (select 1 from artifacts a where a.session_id = asked.id)
	   or exists (select 1 from ask_followers f where f.session_id = asked.id))
	order by asked.position`

const knownSessionIDMax = text.MaxTargetBytes

func (s *server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	sessions, err := s.knownSessionsOf(r.Context(), r.URL.Query()["id"])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, knownSessions{Sessions: sessions})
}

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
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := s.deps.Store.Pool.Query(ctx, knownSessionsStatement, ids, access.VisibilityArgument(viewer))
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

type knownSessionsV2Query struct {
	pageQuery
	ID []string `query:"id"`
}

func (s *server) listKnownSessionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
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
