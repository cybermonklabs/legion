package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// sessionProjectsFillLockNamespace is the first key of the transaction advisory lock
// FillSessionProjects takes ("SESP"), with 0 as its second key, so two processes that start at
// once fill the pairs one after the other, and the second finds the marker written.
const sessionProjectsFillLockNamespace int32 = 0x53455350

// FillSessionProjects fills session_projects from the stored events, in tx, the caller's
// transaction, and writes session_projects_filled's row, unless that row is written already, in
// which case it writes nothing and answers alreadyFilled. pairs is how many pairs it recorded. It
// takes a transaction advisory lock of its own first, so a second process that starts at once
// waits for the first to commit and then finds the marker. The trigger
// events_session_projects_inserted (migration 20261215094052) records the pair of every event
// inserted since it was made, whichever build inserts it; this fills the pairs of the events
// stored before it. It also places, as migration 20261216042556's triggers place each new one,
// the session each stored project record names (a controller binding, a role claim, a check
// result or its retraction, a spec or writing check, a delivered pull request) in that record's
// project.
//
// It removes nothing: every pair a trigger placed before it ran stays, as a record changed or
// removed since may no longer show it, and nothing else writes the table (migration
// 20261116081157_session_projects_proven emptied it). It records one pair, where no row holds it,
// for each session a credential proved and each project the stored events show it acted in, with
// the earliest such act's created_at as
// first_at, as the trigger records each new act: the session of an event whose actor is a session
// that carries the proven mark (model.Actor.Proven), and the session an actor's act names where
// the act carries it (model.ActorAct.SessionProven), both of which the server writes where a
// broker-issued token proved the session, in the project of the event's owner as it stands now:
// its issue's, else its document's, else the project the event names. An act without the mark
// places nothing, whether a request body or `?session=` named its session or it was stored before
// the mark existed: a pair decides who sees a session, and nothing proves such a session acted
// where its event says.
//
// The marker is written after the pairs, in tx, and the pairs and the marker commit
// together, so it is safe in a deployment that may already hold a private project: until tx
// commits every reader reads the state before it, which holds no marker, and while a project is
// private and the marker is absent the session rule passes no session but the viewer's own
// (SessionClause), which fails closed. A pair the trigger records while tx is open is in the
// committed table once it commits, or in the events the fill reads. The commit announces
// events.SessionAccessChannel once.
func FillSessionProjects(ctx context.Context, tx pgx.Tx) (pairs int64, alreadyFilled bool, err error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, sessionProjectsFillLockNamespace); err != nil {
		return 0, false, fmt.Errorf("take the session projects fill's lock: %w", err)
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from session_projects_filled)`).Scan(&alreadyFilled); err != nil {
		return 0, false, fmt.Errorf("read whether session_projects is filled: %w", err)
	}
	if alreadyFilled {
		return 0, true, nil
	}
	if err := tx.QueryRow(ctx, `
		with acted as (
			select named.session_id,
				coalesce(i.project_key, a.project_key, e.project_key) as project_key,
				e.created_at
			from events e
			cross join lateral (values
				(case when e.actor->>'kind' = 'session' and e.actor->'proven' = 'true'::jsonb then e.actor->>'id' end),
				(case when e.actor->'act'->'session_proven' = 'true'::jsonb then e.actor->'act'->>'session' end)
			) as named (session_id)
			left join issues i on i.key = e.issue_key
			left join artifacts a on a.id = e.artifact_id
			where named.session_id ~ '\S'
			union all
			select c.session, c.project_key, coalesce(c.written_at, now()) from project_controllers c where c.session ~ '\S'
			union all
			select c.published_session, c.project_key, coalesce(c.written_at, now()) from project_controllers c where c.published_session ~ '\S'
			union all
			select h.session, i.project_key, h.recorded_at from issue_role_holders h join issues i on i.key = h.issue_key
			union all
			select h.session, i.project_key, h.recorded_at from issue_role_session_holders h join issues i on i.key = h.issue_key
			union all
			select r.session, i.project_key, r.created_at from check_results r join issues i on i.key = r.issue_key where r.session ~ '\S'
			union all
			select x.session, i.project_key, x.created_at from check_result_retractions x
			join check_results r on r.id = x.result_id join issues i on i.key = r.issue_key where x.session ~ '\S'
			union all
			select s.session, s.project_key, s.recorded_at from spec_check_results s where s.session ~ '\S'
			union all
			select w.act_session, w.project, w.created_at from writing_check_events w where w.act_session ~ '\S'
			union all
			select named.session_id, i.project_key, p.updated_at from delivery_pull_requests p
			join issues i on i.key = p.issue_key cross join unnest(p.sessions) as named (session_id) where named.session_id ~ '\S'
		), written as (
			insert into session_projects (session_id, project_key, first_at)
			select acted.session_id, acted.project_key, min(acted.created_at) from acted
			where acted.project_key <> ''
				and not exists (
					select 1 from session_projects held
					where held.session_id = acted.session_id and held.project_key = acted.project_key)
			group by acted.session_id, acted.project_key
			returning 1
		)
		select count(*) from written
	`).Scan(&pairs); err != nil {
		return 0, false, fmt.Errorf("record the projects the stored session acts acted in: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		return 0, false, fmt.Errorf("mark session_projects filled: %w", err)
	}
	if _, err := tx.Exec(ctx, `select `+events.AnnounceSessionAccess); err != nil {
		return 0, false, fmt.Errorf("announce the filled session projects: %w", err)
	}
	return pairs, false, nil
}
