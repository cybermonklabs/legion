package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type KnownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
}

var knownSessionsStatement = `
	with listed as (
		select distinct on (entry->>'session_id')
		       entry->>'session_id' as id, nullif(entry->>'title', '') as title
		from route_roster roster, jsonb_array_elements(roster.sessions) entry
		order by entry->>'session_id'
	)
	select asked.id, case when ` + knownSessionsEveryRow + ` then listed.title
		when asked.id = $2::jsonb->>'session' then coalesce(stored.title, listed.title)
		when stored.present then stored.title
		when ` + access.SessionContentClause("asked.id", "$2") + `
			or not exists (select from public.agent_sessions kept where kept.id = asked.id) then listed.title end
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
	   or exists (select 1 from comment_deliveries c where c.session_id = asked.id)
	   or exists (select 1 from artifacts a where a.session_id = asked.id)
	   or exists (select 1 from ` + askrows.FollowersUnchecked + ` f where f.session_id = asked.id))
	order by asked.position`

const KnownSessionIDMax = text.MaxTargetBytes

func (s *Server) KnownSessionsOf(ctx context.Context, asked []string) ([]KnownSession, error) {
	switch {
	case len(asked) == 0:
		return nil, Errorf(apicode.InvalidQuery,
			"id is required: name each session id asked about in an id parameter of its own, 1 to %d of them",
			contracts.KnownSessionsMax)
	case len(asked) > contracts.KnownSessionsMax:
		return nil, Errorf(apicode.InvalidQuery,
			"id names at most %d session ids (%d named)", contracts.KnownSessionsMax, len(asked))
	}
	ids := make([]string, 0, len(asked))
	for _, id := range asked {
		if len(id) > KnownSessionIDMax {
			return nil, Errorf(apicode.InvalidQuery,
				"id names a session id of %d bytes, and no reference in text names one longer than %d",
				len(id), KnownSessionIDMax)
		}
		if !text.IsSessionID(id) {
			return nil, Errorf(apicode.InvalidQuery,
				"id %q is not a session id: one is not empty and holds no whitespace, no control "+
					"character and none of the characters that end a reference in text", id)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}

	untitled, err := UntitledAgents(ctx, s.Deps.Store.Pool, viewer, ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, knownSessionsStatement, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []KnownSession{}
	for rows.Next() {
		var session KnownSession
		if err := rows.Scan(&session.SessionID, &session.Title); err != nil {
			return nil, err
		}
		if untitled(session.SessionID) {
			session.Title = nil
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

var knownSessionsEveryRow = `(` + access.ViewerFlag("$2", "all") + ` or (` + access.ViewerFlag("$2", "open") + ` and not ` + access.ViewerFlag("$2", "private") + `))`
