package store

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	newsLooks          atomic.Pointer[func(context.Context, pgx.Tx, string) error]
	stoppedSteps       atomic.Pointer[func(context.Context, pgx.Tx, string, claim.Token) error]
	releasing          sync.Map
	// plannedAgents holds, by issue, the slots of the open tasks of its selected plan (ExpectPlanAgents).
	plannedAgents sync.Map
	plannedRoles  sync.Map
	// afterIssueHomeRead, set only by tests, runs inside ReadIssueHome after its read of the issue's home and
	// before its other reads.
	afterIssueHomeRead atomic.Pointer[func()]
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
	legacySuspensionRemovalVersion      = 20261225235259
	legacyStopRuleRemovalVersion        = 20261225235303
	workflowConversionStopsVersion      = 20270102131630
)

func (s *Store) Migrate(ctx context.Context) (int, error) {
	all, err := Migrations()
	if err != nil {
		return 0, err
	}
	return s.pool.pg.Migrate(ctx, all)
}

// Migrations are the migrations as Migrate runs them. A program that rehearses or judges the daemon's
// migration takes them from here: Migrate preserves records before older migrations erase them.
func Migrations() ([]migrations.Migration, error) {
	all, err := migrations.All()
	if err != nil {
		return nil, err
	}
	var conversionStopsSchema string
	for _, migration := range all {
		if migration.Version == workflowConversionStopsVersion {
			conversionStopsSchema = migration.SQL
			break
		}
	}
	for i := range all {
		switch all[i].Version {
		case legacySuspensionRemovalVersion:
			all[i].SQL = conversionStopsSchema + captureOperatorSuspensions + all[i].SQL
		case legacyStopRuleRemovalVersion:
			all[i].SQL = conversionStopsSchema + captureRetiredStarts + all[i].SQL
		case workflowConversionStopsVersion:
			all[i].SQL += installConvertedClaimStops
		case admissionTimerNoticesDroppedVersion:
			all[i].SQL = preserveQuietTreeNoticesBeforeRetirement + all[i].SQL + restoreQuietTreeNoticesAfterRetirement
			all[i].SatisfiesVersion = quietTreeNoticeRecoveryVersion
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

const captureOperatorSuspensions = `
lock table claims in share row exclusive mode;
insert into workflow_conversion_claim_stops (token, generation, project, issue, source, session, locator)
select token, generation, project, issue, suspended_by, session, locator
from claims where state = 'suspended' and suspended_by in ('operator', 'controller')
on conflict (token, generation) do nothing;
`

const captureRetiredStarts = `
lock table claims, outbox in share row exclusive mode;
insert into workflow_conversion_claim_stops (token, generation, project, issue, source, session, locator, retired_at_write_mark)
select token, generation, project, issue, 'retired', session, locator, retired_at_write_mark
from claims where state = 'retired' and retired_at_write_mark > 0
on conflict (token, generation) do nothing;

insert into workflow_conversion_start_writes (outbox_id, token, generation, write_mark, stopped, payload)
select o.id, c.token, c.generation, o.write_mark,
  c.source <> 'retired' or o.write_mark <= c.retired_at_write_mark, o.payload
from outbox o join workflow_conversion_claim_stops c on c.issue = o.issue and lower(c.project) = lower(o.project)
  and c.token = coalesce(nullif(o.payload->>'claim', ''), 'legion-' || lower(o.project) || '-' || lower(o.issue) || '-' || (o.payload->>'role'))
join claims held on held.token = c.token and held.generation = c.generation
where o.kind = 'supervise' and o.payload->>'op' = 'start'
on conflict (outbox_id) do nothing;
`

const installConvertedClaimStops = `
update claims c set stopped_start_row = greatest(c.last_start_row, 1), boot_relaunch_owed = false
from workflow_conversion_claim_stops s
where c.token = s.token and c.generation = s.generation and c.stopped_start_row = 0;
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
