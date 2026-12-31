package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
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
	eventStoreProjectsLateAfter   = 5 * time.Minute
	eventStoreProjectsLooks       = 3
)

const (
	eventStoreProjectsLine       = "dispatch: the ClickHouse event store holds each project's changed visibility and repositories"
	eventStoreProjectsFailedLine = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories is behind; Dispatch tries again"
	eventStoreProjectsLateLine   = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories has stayed behind for minutes; public readers can see the rows of a repository a private project has just named"
	eventStoreProjectsCaughtUp   = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories is current again"
)

func runEventStore(ctx context.Context, cfg telemetry.Config, database *store.Store, wake <-chan struct{}) {
	refresh := &projectsRefresh{
		read: currentProjectVisibilities(database.Pool), store: telemetry.NewSnapshot(cfg),
		timeout: eventStoreProjectsPassTimeout, current: time.Now(),
	}
	keepProjects(ctx, refresh, wake, func(ctx context.Context) {
		telemetry.Run(ctx, cfg, database.WithClickHouseMigrationKey, projectVisibilities(database.Pool), clock.Real(), telemetry.RetryInterval)
	})
}

func keepProjects(ctx context.Context, refresh *projectsRefresh, wake <-chan struct{}, migrate func(context.Context)) {
	migrated := make(chan struct{}, 1)
	var migrations sync.WaitGroup
	defer migrations.Wait()
	startMigrations := sync.OnceFunc(func() {
		migrations.Go(func() {
			migrate(ctx)
			migrated <- struct{}{}
		})
	})
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   duty.MergeWakes(ctx, wake, migrated),
		MinGap: eventStoreProjectsGap,
		Pass: func(ctx context.Context) time.Time {
			next := time.Now().Add(eventStoreProjectsInterval)
			_ = refresh.pass(ctx)
			startMigrations()
			migrations.Wait()
			return next
		},
	})
}

type projectsStore interface {
	Update(ctx context.Context, read func(context.Context) ([]telemetry.Visibility, error)) (int, error)
}

type projectsRefresh struct {
	read    func(context.Context) ([]telemetry.Visibility, error)
	store   projectsStore
	timeout time.Duration
	current time.Time
	behind  bool
	late    bool
}

func (r *projectsRefresh) pass(ctx context.Context) error {
	passCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	changed, err := r.update(passCtx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		if !r.behind && !telemetry.IsUnmigrated(err) {
			slog.Error(eventStoreProjectsFailedLine, "timeout", r.timeout.String(), "error", err)
			r.behind = true
		}
		if behind := time.Since(r.current); !r.late && behind >= eventStoreProjectsLateAfter {
			slog.Error(eventStoreProjectsLateLine, "behind", behind.Round(time.Second).String(), "error", err)
			r.late = true
		}
	default:
		if r.behind || r.late {
			slog.Info(eventStoreProjectsCaughtUp, "behind", time.Since(r.current).Round(time.Second).String())
		}
		r.behind, r.late, r.current = false, false, time.Now()
		if changed > 0 {
			slog.Info(eventStoreProjectsLine, "projects", changed)
		}
	}
	return err
}

func (r *projectsRefresh) update(ctx context.Context) (int, error) {
	stored := 0
	for range eventStoreProjectsLooks {
		changed, err := r.store.Update(ctx, r.read)
		stored = max(stored, changed)
		if err != nil || changed == 0 {
			return stored, err
		}
	}
	return stored, nil
}
