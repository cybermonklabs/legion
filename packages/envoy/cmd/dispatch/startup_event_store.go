package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/fold"
)

// projectVisibilitiesStatement reads each project's key, its visibility, the id of the newest of
// its events that state its visibility (project.created, project.access_changed), 0 for none, and
// the GitHub repositories it maps (repo_projects), each under its name and, for a renamed one, the
// name GitHub sends today (renamed_to). An event is the project's where its owner, the expression
// the outbox orders an owner's events by (events_outbox_owner), is the project's key:
// project.created and project.access_changed name no issue and no document, so their owner is
// their project_key. It is one pass over the log's events of those two types, read once per boot.
const projectVisibilitiesStatement = `
	select p.key, p.visibility, coalesce(stated.id, 0),
		coalesce((
			select array_agg(name)
			from repo_projects r cross join lateral unnest(array[r.repo, r.renamed_to]) as name
			where r.project = p.key and name is not null
		), '{}')
	from projects p
	left join (
		select coalesce(e.issue_key, e.artifact_id::text, e.project_key) as owner, max(e.id) as id
		from events e
		where e.type in ('project.created', 'project.access_changed')
		group by 1
	) stated on stated.owner = p.key
	order by p.key`

// projectVisibilities is the boot snapshot the event store's runner stores (telemetry.Run): each
// project's visibility with the id of the newest of its visibility events, and its repositories,
// read in one REPEATABLE READ, READ ONLY transaction, so each visibility is the one its event id
// left. The id is the project's own, not the log's newest: event ids are not commit order, so a
// change of P's visibility in flight as the read runs can hold an id below one the read sees, and a
// snapshot stamped with the log's newest id would outrank that change when it lands. Each write of
// a project's visibility takes the project's lock (access.LockForAccessWrite) before it takes its
// event's id, so P's visibility events commit in id order, and every change of P the read did not
// see carries an id above P's. The repositories are folded to lower case (fold.ASCII, which folds
// as ClickHouse's lower does), since GitHub compares a repository's name in any case and the store
// holds each in lower case, and listed once each in order.
func projectVisibilities(pool *store.Pool) func(context.Context) ([]telemetry.Visibility, error) {
	return func(ctx context.Context) ([]telemetry.Visibility, error) {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, fmt.Errorf("begin the read of each project's visibility: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		rows, err := tx.Query(ctx, projectVisibilitiesStatement)
		if err != nil {
			return nil, fmt.Errorf("read each project's visibility: %w", err)
		}
		visibilities, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (telemetry.Visibility, error) {
			var visibility telemetry.Visibility
			var id int64
			if err := row.Scan(&visibility.Project, &visibility.Visibility, &id, &visibility.Repositories); err != nil {
				return telemetry.Visibility{}, err
			}
			visibility.EventID = uint64(id)
			for index, name := range visibility.Repositories {
				visibility.Repositories[index] = fold.ASCII(name)
			}
			slices.Sort(visibility.Repositories)
			visibility.Repositories = slices.Compact(visibility.Repositories)
			return visibility, nil
		})
		if err != nil {
			return nil, fmt.Errorf("read each project's visibility: %w", err)
		}
		return visibilities, tx.Commit(ctx)
	}
}
