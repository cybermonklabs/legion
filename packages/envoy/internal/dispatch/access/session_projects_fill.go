package access

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// SessionActsMarkMargin is how long after the first stored event that carries the proven mark
// (model.Actor.Proven) an act without it may still be a proved one: a release rolls out over a
// deploy, and while it does, a pod of the build before the mark still serves and stores the acts
// a broker-issued token proved without the mark, beside the new build's marked ones; a rollback
// does the same. A day holds a rollout and its rollback with room to spare. FillSessionProjects
// records a pair for every unmarked session act stored before that line.
const SessionActsMarkMargin = 24 * time.Hour

// sessionProjectsFillLockNamespace is the first key of the transaction advisory lock
// FillSessionProjects takes ("SESP"), with 0 as its second key, so two processes that start at
// once fill the pairs one after the other, and the second finds the marker written.
const sessionProjectsFillLockNamespace int32 = 0x53455350

// sessionActsSQL is the acts of the stored events whose ids are above $1 that place a session in a
// project, as (session_id, project_key, created_at): an event whose actor is a session ("kind":
// "session") with a non-blank id, or whose actor's act names a session with a non-blank id ("act":
// {"session"}, a person's act made through an agent's credential, api's actingPerson), and whose
// owner's current project - its issue's, else its document's, else the project the event names -
// is the project. A session actor that carries the proven mark (model.Actor.Proven), or an act
// that carries it (model.ActorAct.SessionProven), both of which the server writes where a
// broker-issued token proved the session, places its session, as the live writer places each new
// act (events' queueSessionProject). One without it is a session a request body or `?session=`
// named, an act stored before the mark existed, or one a build that did not yet write it stored
// while its release rolled out, which the row does not tell apart, so it places its session
// wherever the fill cannot rule out a proved act: an event stored before the line $2, the first
// stored event whose actor carries the proven mark plus SessionActsMarkMargin, and anywhere where
// $2 is null, which no event carries the mark for. An unmarked act after the line was stored by a
// build that writes the mark, so a credential did not prove its session, and it places nothing.
const sessionActsSQL = `
			select named.session_id,
				coalesce(i.project_key, a.project_key, e.project_key) as project_key,
				e.created_at
			from events e
			cross join lateral (values
				(case when e.actor->>'kind' = 'session' then e.actor->>'id' end, e.actor->'proven' = 'true'::jsonb),
				(e.actor->'act'->>'session', e.actor->'act'->'session_proven' = 'true'::jsonb)
			) as named (session_id, marked)
			left join issues i on i.key = e.issue_key
			left join artifacts a on a.id = e.artifact_id
			where e.id > $1
				and named.session_id ~ '\S'
				and (coalesce(named.marked, false)
					or e.created_at < coalesce($2::timestamptz, 'infinity'::timestamptz))`

// FillSessionProjects places, in tx, the caller's transaction, each session of the stored events
// in the projects it acted in (session_projects, sessionActsSQL), where no row holds the pair
// already, with the earliest such act's created_at as first_at. through is the event log's safe
// horizon, which the caller read before tx began: every event at or below it was final then, so
// tx's reads see it. It takes a transaction advisory lock of its own first, so two processes that
// start at once fill one after the other. pairs is how many pairs it recorded, and full whether it
// ran the first fill.
//
// Where session_projects_filled holds no row, it runs the first fill: it empties both tables,
// places the sessions of every stored event, and writes the marker after the pairs, in tx. The
// reset, the pairs and the marker commit together, so it is safe in a deployment that may already
// hold a private project: until tx commits every reader reads the state before it, which holds no
// marker, and while a project is private and the marker is absent the session rule passes no
// session but the viewer's own (SessionClause), which fails closed. A pair a live write records
// while tx is open is in the committed table once it commits, or in the events the fill reads.
//
// Where the marker is written, it catches up instead: it places the sessions of the events above
// session_projects_fill_cursor's through_event_id. A build that predates the live write stores
// proven acts with no pair, while a release rolls out over one of its processes or after a
// rollback to it, and the next boot of this build places them. Every such event was stored after
// the first fill, by a build that writes the proven mark, so the catch-up places marked acts
// alone. A cursor above the event log's newest event is one the log restarted below (as the e2e
// harness restarts it), and the catch-up then reads the log from its first event.
//
// Either way it moves the cursor to through, never below where the events it read began, and
// announces events.SessionAccessChannel where it wrote the marker or a pair.
func FillSessionProjects(ctx context.Context, tx pgx.Tx, through int64) (pairs int64, full bool, err error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, 0)`, sessionProjectsFillLockNamespace); err != nil {
		return 0, false, fmt.Errorf("take the session projects fill's lock: %w", err)
	}
	var filled bool
	var after int64
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from session_projects_filled),
			coalesce((select case when fill_cursor.through_event_id > coalesce((select max(id) from events), 0) then 0
					else fill_cursor.through_event_id end
				from session_projects_fill_cursor fill_cursor), 0)
	`).Scan(&filled, &after); err != nil {
		return 0, false, fmt.Errorf("read how far session_projects is filled: %w", err)
	}
	// line is the line of the proven mark (sessionActsSQL). The catch-up's is the earliest time,
	// before which no event is stored, so an unmarked act places nothing there.
	line := &time.Time{}
	if !filled {
		after = 0
		for _, reset := range []string{`delete from session_projects`, `delete from session_projects_filled`} {
			if _, err := tx.Exec(ctx, reset); err != nil {
				return 0, false, fmt.Errorf("reset the session projects (%s): %w", reset, err)
			}
		}
		if err := tx.QueryRow(ctx, `
			select min(created_at) + make_interval(secs => $1::float8) from events where actor->'proven' = 'true'::jsonb
		`, SessionActsMarkMargin.Seconds()).Scan(&line); err != nil {
			return 0, false, fmt.Errorf("read the line of the proven mark: %w", err)
		}
	}
	if err := tx.QueryRow(ctx, `
		with acted as (`+sessionActsSQL+`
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
	`, after, line).Scan(&pairs); err != nil {
		return 0, false, fmt.Errorf("record the projects the stored session acts acted in: %w", err)
	}
	if !filled {
		if _, err := tx.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
			return 0, false, fmt.Errorf("mark session_projects filled: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into session_projects_fill_cursor (id, through_event_id) values (true, $1)
		on conflict (id) do update set through_event_id = excluded.through_event_id
	`, max(through, after)); err != nil {
		return 0, false, fmt.Errorf("move the session projects fill's cursor: %w", err)
	}
	if !filled || pairs > 0 {
		if _, err := tx.Exec(ctx, `select `+events.AnnounceSessionAccess); err != nil {
			return 0, false, fmt.Errorf("announce the filled session projects: %w", err)
		}
	}
	return pairs, !filled, nil
}
