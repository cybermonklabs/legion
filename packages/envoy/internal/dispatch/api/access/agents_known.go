package access

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const limitedMembersKnownText = "A limited member gets a row for each of their own agents, also for one without a record, and for no other. " +
	"For one that only a token made in Dispatch named, title is the newest title that its own writes gave it, null where they gave none."

type knownSessions struct {
	Sessions []KnownSession `json:"sessions"`
}

func (s *Server) seenKnownSessionsOf(ctx context.Context, w http.ResponseWriter, asked []string) ([]KnownSession, error) {
	ids, err := knownSessionIDs(asked)
	if err != nil {
		return nil, err
	}
	known, err := s.KnownSessions(ctx, ids)
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]*string, len(known))
	for _, session := range known {
		recorded[session.SessionID] = session.Title
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if viewer.Open {
		ids = slices.DeleteFunc(ids, func(id string) bool {
			_, is := recorded[id]
			return !is
		})
	}
	ctx, visibility, err := s.AgentRosterVisibility(ctx, w, ids, nil)
	if err != nil {
		return nil, err
	}
	named, err := s.onlyNamedSessions(ctx, ids, visibility)
	if err != nil {
		return nil, err
	}
	titles, err := s.SeenSessionTitles(ctx, s.StoreOf(ctx).Pool, slices.Collect(maps.Keys(named)))
	if err != nil {
		return nil, fmt.Errorf("read the titles of sessions that do not run: %w", err)
	}
	sessions := make([]KnownSession, 0, len(ids))
	for _, id := range ids {
		title := recorded[id]
		if !visibility.Seen[id] {
			if !named[id] {
				continue
			}
			title = nil
			if stamped, is := titles[id]; is {
				title = &stamped
			}
		}
		sessions = append(sessions, KnownSession{SessionID: id, Title: title})
	}
	return sessions, nil
}

func (s *Server) onlyNamedSessions(ctx context.Context, ids []string, visibility core.RosterVisibility) (map[string]bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || viewer.Open {
		return nil, err
	}
	unseen := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return visibility.Seen[id] })
	return s.ProjectVisibleSessions(ctx, s.StoreOf(ctx).Pool, unseen, viewer)
}

func (s *Server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.seenKnownSessionsOf(r.Context(), w, r.URL.Query()["id"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, knownSessions{Sessions: sessions})
}

type knownSessionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	ID             []string `query:"id"`
}

func (s *Server) listKnownSessionsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[knownSessionsV2Query](r)
	sessions, err := s.seenKnownSessionsOf(r.Context(), w, query.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(sessions, query.PageQuery))
}

type KnownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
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
	   or ` + sessionRecorded + `
	order by asked.position`

const sessionRecorded = `exists (select 1 from events e
	              where e.actor->>'kind' = 'session' and e.actor->>'id' = asked.id)
	   or exists (select 1 from comments c where c.direct_session_id = asked.id)
	   or exists (select 1 from comment_deliveries d where d.session_id = asked.id)
	   or exists (select 1 from artifacts a where a.session_id = asked.id)
	   or exists (select 1 from ` + askrows.FollowersUnchecked + ` f where f.session_id = asked.id)`

const recordedSessionsStatement = `
	select asked.id from unnest($1::text[]) as asked (id)
	where ` + sessionRecorded + `
	order by asked.id collate "C"`

func (s *Server) recordedSessions(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var recorded []string
	if err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerFindsKnownSessions, func(q store.Queryer) error {
		rows, err := q.Query(ctx, recordedSessionsStatement, ids)
		if err != nil {
			return err
		}
		recorded, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return nil, fmt.Errorf("read which sessions left a record: %w", err)
	}
	return recorded, nil
}

func knownSessionIDs(asked []string) ([]string, error) {
	switch {
	case len(asked) == 0:
		return nil, core.Errorf(apicode.InvalidQuery,
			"id is required: name each session id asked about in an id parameter of its own, 1 to %d of them",
			contracts.KnownSessionsMax)
	case len(asked) > contracts.KnownSessionsMax:
		return nil, core.Errorf(apicode.InvalidQuery,
			"id names at most %d session ids (%d named)", contracts.KnownSessionsMax, len(asked))
	}
	ids := make([]string, 0, len(asked))
	for _, id := range asked {
		if len(id) > core.KnownSessionIDMax {
			return nil, core.Errorf(apicode.InvalidQuery,
				"id names a session id of %d bytes, and no reference in text names one longer than %d",
				len(id), core.KnownSessionIDMax)
		}
		if !text.IsSessionID(id) {
			return nil, core.Errorf(apicode.InvalidQuery,
				"id %q is not a session id: one is not empty and holds no whitespace, no control "+
					"character and none of the characters that end a reference in text", id)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// KnownSessions reads the supplied IDs after their caller validates them. Its caller leaves out the sessions that the reader
// does not see.
func (s *Server) KnownSessions(ctx context.Context, ids []string) (sessions []KnownSession, err error) {
	err = store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerFindsKnownSessions, func(q store.Queryer) error {
		rows, err := q.Query(ctx, knownSessionsStatement, ids)
		if err != nil {
			return err
		}
		sessions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[KnownSession])
		return err
	})
	return sessions, err
}
