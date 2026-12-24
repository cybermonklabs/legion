package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const projectVisibilitiesStatement = `
	select p.key, p.visibility, coalesce(stated.id, 0),
		array(
			select lower(p.default_repo) where p.default_repo is not null
			union
			select lower(i.repo) from issues i where i.project_key = p.key and i.repo is not null
			order by 1
		)
	from projects p
	left join (
		select coalesce(e.issue_key, e.artifact_id::text, e.project_key) as owner, max(e.id) as id
		from events e
		where e.type in ('project.created', 'project.access_changed')
		group by 1
	) stated on stated.owner = p.key
	order by p.key`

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
			return visibility, nil
		})
		if err != nil {
			return nil, fmt.Errorf("read each project's visibility: %w", err)
		}
		return visibilities, tx.Commit(ctx)
	}
}
