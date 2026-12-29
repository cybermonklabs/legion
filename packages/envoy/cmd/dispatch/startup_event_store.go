package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

const projectRepositoriesColumn = `
		array(
			select lower(p.default_repo) where p.default_repo is not null
			union
			select lower(i.repo) from issues i where i.project_key = p.key and i.repo is not null
			order by 1
		)`

const projectVisibilitiesStatement = `
	select p.key, p.visibility, coalesce(stated.id, 0),` + projectRepositoriesColumn + `
	from projects p
	left join (
		select coalesce(e.issue_key, e.artifact_id::text, e.project_key) as owner, max(e.id) as id
		from events e
		where e.type in ('project.created', 'project.access_changed')
		group by 1
	) stated on stated.owner = p.key
	order by p.key`

const currentProjectVisibilitiesStatement = `
	select p.key, p.visibility,
		greatest(
			coalesce((select max(e.id) from events e where e.project_key = p.key and e.type = 'project.created'), 0),
			coalesce((select max(c.event_id) from project_access_changes c join events e on e.id = c.event_id where e.project_key = p.key), 0)
		),` + projectRepositoriesColumn + `
	from projects p
	order by p.key`

func projectVisibilities(pool *store.Pool) func(context.Context) ([]telemetry.Visibility, error) {
	return readProjects(pool, projectVisibilitiesStatement)
}

func currentProjectVisibilities(pool *store.Pool) func(context.Context) ([]telemetry.Visibility, error) {
	return readProjects(pool, currentProjectVisibilitiesStatement)
}

func readProjects(pool *store.Pool, statement string) func(context.Context) ([]telemetry.Visibility, error) {
	return func(ctx context.Context) ([]telemetry.Visibility, error) {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, fmt.Errorf("begin the read of each project's visibility: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		rows, err := tx.Query(ctx, statement)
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

const (
	eventStoreProjectsGap         = 5 * time.Second
	eventStoreProjectsInterval    = time.Minute
	eventStoreProjectsPassTimeout = 15 * time.Second
)

const (
	eventStoreProjectsLine       = "dispatch: the ClickHouse event store holds each project's changed visibility and repositories"
	eventStoreProjectsFailedLine = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories is behind; Dispatch tries again"
	eventStoreProjectsCaughtUp   = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories is current again"
)

func runEventStore(ctx context.Context, cfg telemetry.Config, database *store.Store, wake <-chan struct{}) {
	stored := telemetry.Run(ctx, cfg, database.WithClickHouseMigrationKey, projectVisibilities(database.Pool), clock.Real(), telemetry.RetryInterval)
	if stored == nil {
		return
	}
	refresh := &projectsRefresh{read: currentProjectVisibilities(database.Pool), store: stored, timeout: eventStoreProjectsPassTimeout}
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   wake,
		MinGap: eventStoreProjectsGap,
		Pass: func(ctx context.Context) time.Time {
			next := time.Now().Add(eventStoreProjectsInterval)
			_ = refresh.pass(ctx)
			return next
		},
	})
}

type projectsStore interface {
	Update(ctx context.Context, current []telemetry.Visibility) (int, error)
}

type projectsRefresh struct {
	read    func(context.Context) ([]telemetry.Visibility, error)
	store   projectsStore
	timeout time.Duration
	behind  bool
}

func (r *projectsRefresh) pass(ctx context.Context) error {
	passCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	projects, err := r.read(passCtx)
	changed := 0
	if err == nil {
		changed, err = r.store.Update(passCtx, projects)
	}
	switch {
	case ctx.Err() != nil:
	case err != nil:
		if !r.behind {
			slog.Error(eventStoreProjectsFailedLine, "timeout", r.timeout.String(), "error", err)
		}
		r.behind = true
	default:
		if r.behind {
			slog.Info(eventStoreProjectsCaughtUp)
		}
		r.behind = false
		if changed > 0 {
			slog.Info(eventStoreProjectsLine, "projects", changed)
		}
	}
	return err
}
