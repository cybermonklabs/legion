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
// once fill the pairs one after the other, and the second finds the marker written. No other
// first key of the two-key space is this one: the store's repoRenameLockNamespace and the keys its
// doc lists, and api's personMarksLockNamespace.
const sessionProjectsFillLockNamespace int32 = 0x53455350

// FillSessionProjects fills session_projects from the stored events, in tx, the caller's
// transaction on the system pool, and writes session_projects_filled's row, unless that row is
// written already, in which case it writes nothing and answers alreadyFilled. pairs is how many
// pairs it recorded. It takes a transaction advisory lock of its own first, so a second process
// that starts at once waits for the first to commit and then finds the marker.
//
// It empties both tables, then records one pair for each session and project a stored event
// shows the session acted in, with the earliest such event's created_at as first_at: an event
// whose actor is a session ("kind": "session") with a non-blank id, or whose actor's act names a
// session with a non-blank id ("act": {"session"}, a person's act made through an agent's
// credential, api's actingPerson), and whose owner's current project - its issue's, else its
// document's, else the project the event names - is the project. The rule is the architect's
// decision on R6 (dispatch://INFRA-6668/comment/12bbc378-fe86-4e13-9ba4-565521938c90): a session
// actor that carries the proven mark (model.Actor.Proven), or an act that carries it
// (model.ActorAct.SessionProven), both of which the server writes where a broker-issued token
// proved the session, records its pair, as the live writer records each new act (events'
// queueSessionProject). One without it is a session a request body or `?session=` named, an act
// stored before the mark existed, or one a build that did not yet write it stored while its
// release rolled out, which the row does not tell apart, so it records its pair wherever the fill
// cannot rule out a proved act: an event stored before the line, the first stored event whose
// actor carries the proven mark plus SessionActsMarkMargin. Both marks came with one release, so
// one line serves both. An unmarked act after the line was stored by a build that writes the
// mark, so a credential did not prove its session, and it records nothing. Where no event
// carries the mark, every unmarked session act records its pair.
//
// The marker is written after the pairs, in tx, and the reset, the pairs and the marker commit
// together, so it is safe in a deployment that may already hold a private project: until tx
// commits every reader reads the state before it, which holds no marker, and while a project is
// private and the marker is absent the session rule passes no session but the viewer's own
// (SessionClause), which fails closed. A pair a live write records while tx is open is in the
// committed table once it commits, or in the events the fill reads. The commit announces
// events.SessionAccessChannel once, so each process's sockets ask the session rules again.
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
	for _, reset := range []string{`delete from session_projects`, `delete from session_projects_filled`} {
		if _, err := tx.Exec(ctx, reset); err != nil {
			return 0, false, fmt.Errorf("reset the session projects (%s): %w", reset, err)
		}
	}
	if err := tx.QueryRow(ctx, `
		with line as (
			select min(created_at) + make_interval(secs => $1::float8) as at
			from events where actor->'proven' = 'true'::jsonb
		), acted as (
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
			where named.session_id ~ '\S'
				and (coalesce(named.marked, false)
					or e.created_at < coalesce((select at from line), 'infinity'::timestamptz))
		), written as (
			insert into session_projects (session_id, project_key, first_at)
			select session_id, project_key, min(created_at) from acted
			where project_key <> ''
			group by session_id, project_key
			returning 1
		)
		select count(*) from written
	`, SessionActsMarkMargin.Seconds()).Scan(&pairs); err != nil {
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
