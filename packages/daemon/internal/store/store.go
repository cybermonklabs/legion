package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type Store struct {
	pool               *Pool
	roleHoldersQueued  atomic.Pointer[func(issue string)]
	controllerPublish  atomic.Pointer[controllerPublication]
	leftSessionsQueued atomic.Pointer[func(issue string)]
	workerEvents       atomic.Pointer[func(context.Context, pgx.Tx, workerevent.Event) error]
	architectFailures  atomic.Pointer[architectFailurePublication]
	releasing          sync.Map
	// plannedAgents holds, by issue, the slots of the open tasks of its selected plan (ExpectPlanAgents).
	plannedAgents sync.Map
}

type architectFailurePublication struct {
	limit int
	queue func(ctx context.Context, tx pgx.Tx, c supervise.Claim, deaths bool) error
}

// PublishArchitectFailures queues a notice in the transaction that records a crossing of the launch failure limit
// by an architect's failed launches, or by its deaths with work outstanding (deaths), once per crossing.
func (s *Store) PublishArchitectFailures(limit int, queue func(ctx context.Context, tx pgx.Tx, c supervise.Claim, deaths bool) error) {
	s.architectFailures.Store(&architectFailurePublication{limit: limit, queue: queue})
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	return OpenGated(ctx, dsn, pg.Gate{}, nil)
}

func OpenGated(ctx context.Context, dsn string, gate pg.Gate, tracer pgx.QueryTracer) (*Store, error) {
	pool, err := pg.Open(ctx, dsn, pg.WithTracer(tracer), pg.WithGate(gate))
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	return &Store{pool: wrapPool(pool)}, nil
}

const DSNSetting = "postgres_dsn (or LEGION_POSTGRES_DSN)"

func (s *Store) Close() {
	s.pool.Close()
}

func (s *Store) Pool() *Pool {
	return s.pool
}

const (
	admissionTimerNoticesDroppedVersion = 20261228153529
	quietTreeNoticeRecoveryVersion      = 20261229215009
)

func (s *Store) Migrate(ctx context.Context) (int, error) {
	all, err := Migrations()
	if err != nil {
		return 0, err
	}
	return s.pool.pg.Migrate(ctx, all)
}

// Migrations are the migrations as Migrate runs them. A program that rehearses or judges the daemon's
// migration takes them from here: Migrate changes the SQL of one, which migrations.All does not show.
func Migrations() ([]migrations.Migration, error) {
	all, err := migrations.All()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Version == admissionTimerNoticesDroppedVersion {
			all[i].SQL = preserveQuietTreeNoticesBeforeRetirement + all[i].SQL + restoreQuietTreeNoticesAfterRetirement
			all[i].SatisfiesVersion = quietTreeNoticeRecoveryVersion
			break
		}
	}
	return all, nil
}

const preserveQuietTreeNoticesBeforeRetirement = `
lock table outbox in share row exclusive mode;
create temporary table preserved_quiet_tree_notices on commit drop as
  with hidden as (
    update outbox set payload = payload - 'kind'
      where kind = 'controller_notice' and payload->>'kind' = 'tree-stalled'
      returning id
  )
  select id from hidden;
`

const restoreQuietTreeNoticesAfterRetirement = `
update outbox o set payload = o.payload || '{"kind":"tree-stalled"}'::jsonb
  from pg_temp.preserved_quiet_tree_notices p where o.id = p.id;
`

func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return ReadOnly(ctx, s.pool, "read schema_version", schemaVersion)
}

func (s *Store) SchemaVersionTx(ctx context.Context, tx pgx.Tx) (int, error) {
	return schemaVersion(ctx, tx)
}

func schemaVersion(ctx context.Context, tx pgx.Tx) (int, error) {
	recorded, err := pg.SchemaVersionExists(ctx, tx)
	if err != nil {
		return 0, err
	}
	if !recorded {
		return 0, nil
	}
	var version int
	if err := tx.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	return version, nil
}

func (s *Store) RecordBoot(ctx context.Context, project string, at time.Time) (int64, error) {
	var id int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = insertBoot(ctx, tx, project, at)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("record the boot of %s: %w", project, err)
	}
	return id, nil
}

func (s *Store) RecordWorkflowBoot(ctx context.Context, project string, at time.Time, first func(context.Context, pgx.Tx) error) (int64, error) {
	var id int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := first(ctx, tx); err != nil {
			return err
		}
		var err error
		if id, err = insertBoot(ctx, tx, project, at); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "insert into design_gate_verdict_boots (boot) values ($1)", id)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("record the boot of %s: %w", project, err)
	}
	return id, nil
}

func insertBoot(ctx context.Context, tx pgx.Tx, project string, at time.Time) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, "insert into daemon_boot (project, started_at) values ($1, $2) returning id", project, at).Scan(&id); err != nil {
		return 0, err
	}
	_, err := tx.Exec(ctx, "update leader set boot = $1 where project = $2", id, project)
	return id, err
}

func RecordBootRelease(ctx context.Context, tx pgx.Tx, id int64, release string) error {
	tag, err := tx.Exec(ctx, "update daemon_boot set release = nullif($2, '') where id = $1", id, release)
	if err != nil {
		return fmt.Errorf("record the release of boot %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the release of boot %d: no such boot", id)
	}
	return nil
}

func PreviousBootRelease(ctx context.Context, tx pgx.Tx, project string, boot int64) (release string, known bool, err error) {
	var stored *string
	err = tx.QueryRow(ctx, "select release from daemon_boot where project = $1 and id < $2 order by id desc limit 1", project, boot).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the release of the boot of %s before boot %d: %w", project, boot, err)
	}
	if stored == nil {
		return "", false, nil
	}
	return *stored, true, nil
}

func (s *Store) StopBoot(ctx context.Context, id int64, at time.Time) error {
	var found bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "update daemon_boot set stopped_at = $2 where id = $1", id, at)
		found = tag.RowsAffected() != 0
		return err
	})
	if err != nil {
		return fmt.Errorf("stop boot %d: %w", id, err)
	}
	if !found {
		return fmt.Errorf("stop boot %d: no boot has that id", id)
	}
	return nil
}

func (s *Store) Boots(ctx context.Context, project string) (int, time.Time, error) {
	type counted struct {
		count int
		first time.Time
	}
	read, err := ReadOnly(ctx, s.pool, "read the boots of "+project, func(ctx context.Context, tx pgx.Tx) (counted, error) {
		count, first, err := boots(ctx, tx, project)
		return counted{count: count, first: first}, err
	})
	return read.count, read.first, err
}

func (s *Store) BootsTx(ctx context.Context, tx pgx.Tx, project string) (int, time.Time, error) {
	return boots(ctx, tx, project)
}

func boots(ctx context.Context, tx pgx.Tx, project string) (int, time.Time, error) {
	var count int
	var firstBootAt *time.Time
	err := tx.QueryRow(ctx,
		"select count(*), min(started_at) from daemon_boot where project = $1", project,
	).Scan(&count, &firstBootAt)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read the boots of %s: %w", project, err)
	}
	if firstBootAt == nil {
		return count, time.Time{}, nil
	}
	return count, *firstBootAt, nil
}
