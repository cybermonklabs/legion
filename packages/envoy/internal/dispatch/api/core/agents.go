package core

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AgentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

// SessionRows says which of ids viewer sees, and which of those have no row that the viewer reads in agent_sessions. For
// a viewer who sees every row it reads nothing and names none as without a row.
func SessionRows(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (seen map[string]bool, unrecorded []string, err error) {
	seen = make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil, nil
	}
	rows, err := q.Query(ctx, access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var recorded bool
		if err := rows.Scan(&id, &recorded); err != nil {
			return nil, nil, fmt.Errorf("scan a session the caller sees: %w", err)
		}
		seen[id] = true
		if !recorded {
			unrecorded = append(unrecorded, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate the sessions the caller sees: %w", err)
	}
	return seen, unrecorded, nil
}

// VisibleSessionTitles gives the title of each of ids that ctx's reader is shown another title for than the listener's,
// empty where the reader is shown none. It names no session whose title stays as the listener gives it.
func (s *Server) VisibleSessionTitles(ctx context.Context, ids []string) (map[string]string, error) {
	return s.VisibleSessionTitlesOn(ctx, s.Deps.Store.Pool, ids)
}

// VisibleSessionTitlesOn is VisibleSessionTitles with its reads on q.
func (s *Server) VisibleSessionTitlesOn(ctx context.Context, q store.Queryer, ids []string) (map[string]string, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	_, copying := ctx.Value(contentProtectionKey{}).(*contentProtection)
	if access.SeesEveryRow(viewer) && !copying {
		return nil, nil
	}
	untitled, err := UntitledAgents(ctx, q, viewer, ids)
	if err != nil {
		return nil, err
	}
	selected := access.SessionContentClause("listed.id", "$2")
	if copying {
		selected += `, title_source.project_key, title_source.owner, title_source.parties,
			held.project_key, held.owner, held.parties, held.target_project_keys,
			(select entry->>'title' from public.route_roster roster,
				jsonb_array_elements(roster.sessions) entry where entry->>'session_id' = listed.id limit 1)`
	} else {
		selected = `(` + selected + ` or not exists (select from public.agent_sessions kept where kept.id = listed.id))`
	}
	selected += `
		from unnest($1::text[]) listed(id)
		left join lateral public.session_title_readable(listed.id, $2::jsonb) stored on true`
	if copying {
		selected += `
			left join public.session_titles title_source on title_source.session_id = listed.id
				and title_source.title = stored.title
			left join public.agent_sessions held on held.id = listed.id`
	}
	rows, err := q.Query(ctx, `
		select listed.id, stored.present, stored.title, `+selected, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := make(map[string]string, len(ids))
	for rows.Next() {
		var id string
		var present *bool
		var title *string
		var content bool
		var rosterTitle *string
		var titleSource, transcriptSource displaymodel.SearchProtection
		destinations := []any{&id, &present, &title, &content}
		if copying {
			destinations = append(destinations, &titleSource.Project, &titleSource.Owner, &titleSource.Parties,
				&transcriptSource.Project, &transcriptSource.Owner, &transcriptSource.Parties, &transcriptSource.TargetProjectKeys, &rosterTitle)
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		if access.SeesEveryRow(viewer) {
			titles[id] = Deref(rosterTitle)
			CollectContentProtection(ctx, store.SourceOf("agent_sessions", id, transcriptSource))
			continue
		}
		if title == nil && !copying && viewer.Session != "" && id == viewer.Session {
			continue
		}
		if untitled(id) {
			titles[id] = ""
			continue
		}
		if present != nil && *present {
			titles[id] = Deref(title)
			if title != nil && copying {
				CollectContentProtection(ctx, store.SourceOf("session_titles", id, titleSource))
			}
		} else if !content {
			titles[id] = ""
		} else if copying {
			titles[id] = Deref(rosterTitle)
			CollectContentProtection(ctx, store.SourceOf("agent_sessions", id, transcriptSource))
		}
	}
	return titles, rows.Err()
}
