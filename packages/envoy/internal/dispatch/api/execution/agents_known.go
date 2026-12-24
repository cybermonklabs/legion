package execution

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type KnownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
}

type KnownSessions struct {
	Sessions []KnownSession `json:"sessions"`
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

const KnownSessionIDMax = text.MaxTargetBytes

func (s *SessionLookup) ListLegacy(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	sessions, err := s.knownSessionsOf(r.Context(), r.URL.Query()["id"])
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, KnownSessions{Sessions: sessions})
}

func (s *SessionLookup) knownSessionsOf(ctx context.Context, asked []string) ([]KnownSession, error) {
	switch {
	case len(asked) == 0:
		return nil, s.deps.Errorf(apicode.InvalidQuery,
			"id is required: name each session id asked about in an id parameter of its own, 1 to %d of them",
			contracts.KnownSessionsMax)
	case len(asked) > contracts.KnownSessionsMax:
		return nil, s.deps.Errorf(apicode.InvalidQuery,
			"id names at most %d session ids (%d named)", contracts.KnownSessionsMax, len(asked))
	}
	ids := make([]string, 0, len(asked))
	for _, id := range asked {
		if len(id) > KnownSessionIDMax {
			return nil, s.deps.Errorf(apicode.InvalidQuery,
				"id names a session id of %d bytes, and no reference in text names one longer than %d",
				len(id), KnownSessionIDMax)
		}
		if !text.IsSessionID(id) {
			return nil, s.deps.Errorf(apicode.InvalidQuery,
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
	sessions := []KnownSession{}
	for rows.Next() {
		var session KnownSession
		if err := rows.Scan(&session.SessionID, &session.Title); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

type KnownSessionsV2Query struct {
	Limit  int      `query:"limit"`
	Offset int      `query:"offset"`
	ID     []string `query:"id"`
}

func (s *SessionLookup) List(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	query := s.deps.Query(r)
	sessions, err := s.knownSessionsOf(r.Context(), query.ID)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WritePage(w, sessions, query.Limit, query.Offset)
}

type KnownSessionsDeps struct {
	Store                *store.Store
	RequireAuthenticated apiroute.RequireAuthenticated
	WriteHandlerError    apiroute.WriteHandlerError
	Errorf               apiroute.Errorf
	WriteJSON            apiroute.WriteJSON
	Query                func(*http.Request) KnownSessionsV2Query
	WritePage            func(http.ResponseWriter, []KnownSession, int, int)
}

type SessionLookup struct {
	deps KnownSessionsDeps
}

func NewSessionLookup(deps KnownSessionsDeps) SessionLookup { return SessionLookup{deps: deps} }
