package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type knownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
}

type knownSessions struct {
	Sessions []knownSession `json:"sessions"`
}

const knownSessionsStatement = `
	with listed as (
		select distinct on (entry->>'session_id')
		       entry->>'session_id' as id, nullif(entry->>'title', '') as title
		from route_roster roster, jsonb_array_elements(roster.sessions) entry
		order by entry->>'session_id'
	)
	select asked.id, listed.title
	from unnest($1::text[]) with ordinality as asked (id, position)
	left join listed on listed.id = asked.id
	where listed.id is not null
	   or exists (select 1 from events e
	              where e.actor->>'kind' = 'session' and e.actor->>'id' = asked.id)
	   or exists (select 1 from messages m
	              where m.in_reply_to is null and m.target = 'session:' || asked.id)
	   or exists (select 1 from message_deliveries d where d.session_id = asked.id)
	   or exists (select 1 from comment_deliveries c
	              where c.session_id = asked.id or (c.state = 'pending' and c.target = 'session:' || asked.id))
	   or exists (select 1 from artifacts a where a.session_id = asked.id)
	   or exists (select 1 from ask_followers f where f.session_id = asked.id)
	order by asked.position`

const knownSessionIDMax = text.MaxTargetBytes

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

	rows, err := s.deps.Store.Pool.Query(r.Context(), knownSessionsStatement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []knownSession{}
	candidates := make([]string, 0, len(ids))
	for rows.Next() {
		var session knownSession
		if err := rows.Scan(&session.SessionID, &session.Title); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
		candidates = append(candidates, session.SessionID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hidden, err := s.hiddenSessionsOf(r.Context(), candidates, func(ctx context.Context) (model.Viewer, error) {
		return s.callerViewer(r.WithContext(ctx))
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sessions, func(session knownSession) bool { return hidden[session.SessionID] }), nil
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
	sessions, err := s.knownSessionsOf(r, query.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(sessions, query.pageQuery))
}
