package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const projectVisibilitiesStatement = `
	select p.key, p.visibility,
		greatest(
			coalesce((select max(e.id) from events e where e.project_key = p.key and e.type = 'project.created'), 0),
			coalesce((select max(c.event_id) from project_access_changes c join events e on e.id = c.event_id where e.project_key = p.key), 0)
		),
		array(
			select lower(p.default_repo) where p.default_repo is not null
			union
			select lower(i.repo) from issues i where i.project_key = p.key and i.repo is not null
			order by 1
		)
	from projects p
	order by p.key`

func projectVisibilities(pool *store.Pool) func(context.Context) ([]telemetry.Visibility, error) {
	return func(ctx context.Context) ([]telemetry.Visibility, error) {
		tx, err := pool.Snapshot(ctx)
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

const (
	eventStoreProjectsGap         = 5 * time.Second
	eventStoreProjectsInterval    = time.Minute
	eventStoreProjectsPassTimeout = 15 * time.Second
	eventStoreProjectsLateAfter   = 5 * time.Minute
)

const (
	eventStoreProjectsBootLine   = "dispatch: the ClickHouse event store holds each project's visibility as of this boot"
	eventStoreProjectsLine       = "dispatch: the ClickHouse event store holds each project's changed visibility and repositories"
	eventStoreProjectsFailedLine = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories is behind; Dispatch tries again"
	eventStoreProjectsLateLine   = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories has stayed behind for minutes; public readers can see the rows of a repository a private project has just named"
	eventStoreProjectsCaughtUp   = "dispatch: the ClickHouse event store's copy of each project's visibility and repositories is current again"
)

// eventStoreCheckNotStartedLine is logged with the error of the embedded files the check reads,
// which holds no store data.
const eventStoreCheckNotStartedLine = "dispatch: the check of the event store's copies did not start; its gauges stay missing"

// runEventStore applies the event store's migrations and keeps each project's visibility in it.
// With gauges, it also runs the store check (event_store_check.go) in a goroutine of its own, which
// nothing here waits for until ctx ends.
func runEventStore(ctx context.Context, cfg telemetry.Config, database *store.Store, wake <-chan struct{}, gauges *storeCheckGauges) {
	refresh := &projectsRefresh{
		read: projectVisibilities(database.Pool), store: telemetry.NewSnapshot(cfg),
		timeout: eventStoreProjectsPassTimeout, current: time.Now(),
	}
	var checks sync.WaitGroup
	defer checks.Wait()
	if gauges != nil {
		if check, err := telemetry.NewStoreCheck(cfg); err != nil {
			slog.Error(eventStoreCheckNotStartedLine, "error", err)
		} else {
			refresh.signals = newStoreCheckSignals()
			run := newStoreCheckRun(check, gauges, refresh.read, refresh.signals)
			checks.Go(func() { run.run(ctx) })
		}
	}
	keepProjects(ctx, refresh, wake, func(ctx context.Context) bool {
		return telemetry.Run(ctx, cfg, database.WithClickHouseMigrationKey, clock.Real(), telemetry.RetryInterval)
	})
}

func keepProjects(ctx context.Context, refresh *projectsRefresh, wake <-chan struct{}, migrate func(context.Context) bool) {
	migrated := make(chan struct{}, 1)
	var migrations sync.WaitGroup
	defer migrations.Wait()
	startMigrations := sync.OnceFunc(func() {
		migrations.Go(func() {
			if migrate(ctx) {
				refresh.migrated.Store(true)
				refresh.signals.markMigrated()
				migrated <- struct{}{}
			}
		})
	})
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   duty.MergeWakes(ctx, wake, migrated),
		MinGap: eventStoreProjectsGap,
		Pass: func(ctx context.Context) time.Time {
			next := time.Now().Add(eventStoreProjectsInterval)
			stored, _ := refresh.pass(ctx)
			startMigrations()
			if stored > 0 {
				return time.Now()
			}
			return next
		},
	})
}

type projectsStore interface {
	Update(ctx context.Context, read func(context.Context) ([]telemetry.Visibility, error), open bool) (int, error)
}

type projectsRefresh struct {
	read     func(context.Context) ([]telemetry.Visibility, error)
	store    projectsStore
	timeout  time.Duration
	migrated atomic.Bool
	// signals, where set, hear the migrations' end and the first successful pass after it.
	signals  *storeCheckSignals
	current  time.Time
	failed   error
	late     bool
	answered bool
	booted   bool
}

func (r *projectsRefresh) pass(ctx context.Context) (int, error) {
	passCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	migrated := r.migrated.Load()
	stored, err := r.store.Update(passCtx, r.read, migrated)
	if ctx.Err() != nil {
		return stored, err
	}
	if !migrated && !r.answered && telemetry.IsUnmigrated(err) {
		r.current = time.Now()
		return stored, err
	}
	if err != nil {
		if r.failed == nil {
			slog.Error(eventStoreProjectsFailedLine, "timeout", r.timeout.String(), "error", err)
		}
		r.failed = err
	}
	if behind := time.Since(r.current); r.failed != nil && !r.late && behind >= eventStoreProjectsLateAfter {
		slog.Error(eventStoreProjectsLateLine, "behind", behind.Round(time.Second).String(), "error", r.failed)
		r.late = true
	}
	if err != nil {
		return stored, err
	}
	if r.failed != nil {
		slog.Info(eventStoreProjectsCaughtUp, "behind", time.Since(r.current).Round(time.Second).String())
	}
	r.current, r.failed, r.late, r.answered = time.Now(), nil, false, true
	switch {
	case migrated && !r.booted:
		slog.Info(eventStoreProjectsBootLine, "stored", stored)
		r.booted = true
		r.signals.markBooted()
	case stored > 0:
		slog.Info(eventStoreProjectsLine, "projects", stored)
	}
	return stored, nil
}
