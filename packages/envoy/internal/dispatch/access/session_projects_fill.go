package access

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const (
	// An earlier server can write an event without a mark while the release that adds it rolls.
	sessionActsMarkMargin                  = 24 * time.Hour
	sessionProjectsFillLockNamespace int32 = 0x53455350 // SESP
)

// FillSessionProjects writes the historical pairs and then the marker in the caller's
// read-committed transaction. A boot that waited for the lock sees the previous boot's marker;
// the event trigger does not take this lock and keeps recording live acts during the fill.
func FillSessionProjects(ctx context.Context, tx pgx.Tx) (int64, error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, sessionProjectsFillLockNamespace); err != nil {
		return 0, fmt.Errorf("lock the session projects fill: %w", err)
	}
	var filled bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from public.session_projects_filled)`).Scan(&filled); err != nil {
		return 0, fmt.Errorf("read whether session projects are filled: %w", err)
	}
	if filled {
		return 0, nil
	}

	var through int64
	if err := tx.QueryRow(ctx, `select through_event from public.session_projects_backfill where singleton`).Scan(&through); err != nil {
		return 0, fmt.Errorf("read the last event before the live writer: %w", err)
	}
	var pairs int64
	if err := tx.QueryRow(ctx, `
		with line as (
			select min(created_at) + make_interval(secs => $1::float8) as at
			from public.events where id <= $2 and actor->'proven' = 'true'::jsonb
		), acted as (
			select named.session_id,
				coalesce(i.project_key, a.project_key, e.project_key) as project_key,
				e.created_at
			from public.events e
			cross join lateral (values
				(case when e.actor->>'kind' = 'session' then e.actor->>'id' end, e.actor->'proven' = 'true'::jsonb),
				(e.actor->'act'->>'session', e.actor->'act'->'session_proven' = 'true'::jsonb)
			) as named (session_id, marked)
			left join public.issues i on i.key = e.issue_key
			left join public.artifacts a on a.id = e.artifact_id
			where e.id <= $2 and named.session_id ~ '\S'
				and (coalesce(named.marked, false)
					or e.created_at < coalesce((select at from line), 'infinity'::timestamptz))
		), historical_pairs as (
			select session_id, project_key, min(created_at) as first_at from acted
			where project_key <> ''
			group by session_id, project_key
		), corrected as (
			update public.session_projects held set first_at = h.first_at
			from historical_pairs h
			where held.session_id = h.session_id and held.project_key = h.project_key and held.first_at > h.first_at
		), written as (
			insert into public.session_projects (session_id, project_key, first_at)
			select h.session_id, h.project_key, h.first_at from historical_pairs h
			where not exists (
				select 1 from public.session_projects held
				where held.session_id = h.session_id and held.project_key = h.project_key)
			returning 1
		)
		select count(*) from written`, sessionActsMarkMargin.Seconds(), through).Scan(&pairs); err != nil {
		return 0, fmt.Errorf("fill session project pairs: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into public.session_projects_filled default values`); err != nil {
		return 0, fmt.Errorf("mark session projects filled: %w", err)
	}
	if _, err := tx.Exec(ctx, `select `+events.AnnounceSessionAccess); err != nil {
		return 0, fmt.Errorf("announce the filled session projects: %w", err)
	}
	return pairs, nil
}
