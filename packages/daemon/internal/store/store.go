// Package store owns the Legion daemon's Postgres: its connection pool, its
// forward-only schema, and the durable facts the daemon keeps there. These
// tables are the daemon's alone — it reads no other component's, and none reads
// these.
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
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// Store is the daemon's handle on its database. The pool is the guarded one (Pool): the pgx pool
// it wraps is this package's alone, so no caller can ask for a connection past the refusal a
// caller holding one gets (ErrNestedAcquire).
type Store struct {
	pool *Pool
	// roleHoldersQueued is PublishRoleHolders' wake, read at each claim write. It is nil until the
	// daemon turns the publication on, and while it is nil no claim write queues one.
	roleHoldersQueued atomic.Pointer[func(issue string)]
	// controllerPublish is nil unless the daemon can publish to Dispatch with its broker credential.
	controllerPublish atomic.Pointer[controllerPublication]
	// idleRecords is the record's half of the idle view (IdleRecords), which ReadIdleRecordsWith
	// sets. It is nil until the daemon wires the idle release, and while it is nil the view reads
	// none of it.
	idleRecords atomic.Pointer[IdleRecords]
	// leftSessionsQueued is ReleaseLeftSessionClaims' wake, read at each claim write. It is nil
	// until the daemon turns the release on, and while it is nil no claim write queues one.
	leftSessionsQueued atomic.Pointer[func(issue string)]
	// stateQueued is PublishState's switch, read at each claim write. It is nil until the daemon
	// turns the state events on, and while it is nil no claim write queues one.
	stateQueued atomic.Pointer[statePublication]
	// workerEvents is PublishWorkerEvents' switch, the queue of the worker lane, read at each claim
	// write and release record. It is nil until the daemon turns the worker events on, and while it
	// is nil no write queues one. The queue's own write wakes the worker lane on commit (the
	// daemon's projectRecords.Enqueue), so the store wakes nothing.
	workerEvents atomic.Pointer[func(context.Context, pgx.Tx, workerevent.Event) error]
	// afterConfirmationClaims runs in ConfirmPodRelease's transaction right after its one read of
	// the issue's claims (confirmationClaims), on that transaction's context; nil, in production, is
	// nothing. It is the seam a test commits a claim's turn start at, on a connection of its own,
	// between that read and the record it writes.
	afterConfirmationClaims func(ctx context.Context)
	// releasing holds each tree whose reserved cleanup a caller runs now (CleanupReservedTree), by
	// releasingTree. A daemon keeps one store and holds its project alone (TakeProject), so these
	// are every cleanup of the project's trees that is running.
	releasing sync.Map
}

// Open connects to dsn and waits for the server to answer, with no leader gate.
// The Postgres layer sets the idle transaction bound and applies the store's text rule.
func Open(ctx context.Context, dsn string) (*Store, error) {
	return OpenGated(ctx, dsn, pg.Gate{}, nil)
}

// OpenGated is Open with gate, the leader gate of the daemon's project (pg.WithGate; the zero Gate
// is none), and tracer on every connection of the store's pool (pgx's ConnConfig.Tracer), nil for
// none: the daemon's own store opens with its project's gate and no tracer, and a test opens one
// to see each statement its callers send.
func OpenGated(ctx context.Context, dsn string, gate pg.Gate, tracer pgx.QueryTracer) (*Store, error) {
	pool, err := pg.Open(ctx, dsn, pg.WithTracer(tracer), pg.WithGate(gate))
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, dsn, err)
	}
	return &Store{pool: wrapPool(pool)}, nil
}

// DSNSetting names the setting the daemon's own DSN comes from, as Open's refusal of a DSN pgx
// cannot parse names it (pgdsn.ConnectError).
const DSNSetting = "postgres_dsn (or LEGION_POSTGRES_DSN)"

// Close releases the pool's connections.
func (s *Store) Close() {
	s.pool.Close()
}

// Pool exposes the caller-owned transaction source to components, such as workflow intake, that
// must make their whole operation atomic rather than asking Store to wrap a callback. What it
// hands out is the guarded pool, so a component that asks it for a second connection while it
// holds one is refused at the call that asked (ErrNestedAcquire) instead of waiting for a
// connection only it can give back.
func (s *Store) Pool() *Pool {
	return s.pool
}

// Migrate applies every embedded migration this database has not recorded, in
// version order, and reports how many it applied. A migration and its
// schema_version row commit together, so a half-applied schema is not a state
// the daemon can boot into.
func (s *Store) Migrate(ctx context.Context) (int, error) {
	all, err := migrations.All()
	if err != nil {
		return 0, err
	}
	return s.pool.pg.Migrate(ctx, all)
}

// SchemaVersion is the highest migration version this database has recorded —
// one of the numbered migrations, or the 14-digit UTC timestamp of a migration
// added since — and 0 for a database no daemon has migrated yet.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return ReadOnly(ctx, s.pool, "read schema_version", schemaVersion)
}

// SchemaVersionTx reads the schema version through the caller's transaction.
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
	// The cast holds this statement's result at bigint whichever type the column
	// has, so a connection that read the version before a timestamped migration
	// widened it is not left with a cached plan whose result type changed.
	var version int
	if err := tx.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema_version: %w", err)
	}
	return version, nil
}

// RecordBoot writes the row that says this daemon started and returns its id: the
// boot of a daemon without the workflow, which records it once it is ready. The
// daemon holds the id for the life of the process and stamps it on the way out
// (StopBoot), as it stamps a boot RecordWorkflowBoot recorded on each return
// after that record; a row with no stopped_at is a boot that never shut down.
// It writes no row of design_gate_verdict_boots: a daemon without the workflow
// runs no reset of its project's design gates, so the next boot with the
// workflow reads this one as it reads an earlier release's boot, and resets.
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

// RecordWorkflowBoot writes the boot of a daemon with the workflow, which
// records it before it applies any fact (the daemon's openWorkflow), and returns
// its id, as RecordBoot does. first runs first in the transaction, and its writes
// commit with the boot or not at all: the daemon's recordBoot runs there the
// boot's reset after an earlier release's boot
// (record.ResetGatesAfterEarlierRelease), which reads the newest daemon_boot row
// of the project before this boot's, and then queues the run's boot event and the
// design-gate answers that reset moved, so a boot that fails or stops after this
// leaves them queued, and one whose queue is refused leaves no reset either. Then
// the transaction writes the boot's daemon_boot row and its row of
// design_gate_verdict_boots, the marker, which says the boot ran that reset. So a
// daemon_boot row with no marker is a boot that ran none: an earlier release's,
// which knows nothing of the hash gate's columns, or a boot of this release
// without the workflow (RecordBoot).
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

// insertBoot writes the daemon_boot row of a boot of project that started at at, in tx, and
// returns its id. It names the boot in its project's leader row, where the epoch is still the
// boot's own: a write of a gated store reads the epoch in its opening batch and commits nothing
// on another, and a project with no row (an ungated store's) has nothing to name.
func insertBoot(ctx context.Context, tx pgx.Tx, project string, at time.Time) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, "insert into daemon_boot (project, started_at) values ($1, $2) returning id", project, at).Scan(&id); err != nil {
		return 0, err
	}
	_, err := tx.Exec(ctx, "update leader set boot = $1 where project = $2", id, project)
	return id, err
}

// RecordBootRelease writes release, the build a daemon with the workflow names itself by, on boot
// id's daemon_boot row in tx, "" writing none (a release not known). The boot's repair of the open
// production checks writes it in its own transaction, so a row carries a release only where that
// boot's repair pass committed, and the next boot reads it (PreviousBootRelease): a boot that
// stopped before its repair leaves the repair to the next boot of the same release. An id no row
// carries is refused.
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

// PreviousBootRelease is the release of project's newest boot before boot (daemon_boot's id order)
// as tx reads it, with known false where no such boot is recorded or its release is not: a boot of
// a release before the column, or one whose repair of the open production checks did not commit
// (RecordBootRelease).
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

// StopBoot stamps the end of one boot. An id no row carries is refused rather
// than ignored: the caller is stamping a boot that was never recorded.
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

// Boots counts a project's recorded boots and reads the earliest start among
// them — the two durable facts a restart is proved by. A project that never
// booted reads 0 and the zero time.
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

// BootsTx reads boot history through the caller's transaction.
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
