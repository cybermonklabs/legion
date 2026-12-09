package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/clock"
)

// WriteAuditMark attempts one period mark on a connection from st.WorkPool. It first captures
// clock_timestamp() in a completed read-only autocommit statement, then begins a fresh READ
// COMMITTED transaction. A nonblocking transaction advisory lock elects that transaction; an
// unelected call returns false, nil and inserts nothing. The elected transaction reads the active
// generation through audit_source_generation(), holding its FOR SHARE lock until transaction end,
// then stores its own pg_current_xact_id() with that generation and the earlier clock reading.
// Rotation cannot seal that generation before the marker transaction ends.
//
// True, nil means the mark committed. An error returns false; a lost COMMIT answer may still have
// committed the mark. There is no retry. Cancellation rolls back an open transaction or discards
// its connection if rollback fails. Marks are disposable closure proofs, not audit or facts rows.
func WriteAuditMark(ctx context.Context, st *Store) (bool, error) {
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return false, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	var markedAt time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp()`).Scan(&markedAt); err != nil {
		return false, fmt.Errorf("store: read the audit mark's clock: %w", err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	elected, err := advisory.TryXact(ctx, tx, advisory.AuditMark())
	if err != nil {
		return false, fmt.Errorf("store: elect the audit mark transaction: %w", err)
	}
	if !elected {
		return false, nil
	}
	var generation uuid.UUID
	if err := tx.QueryRow(ctx, `select audit_source_generation()`).Scan(&generation); err != nil {
		return false, fmt.Errorf("store: lock the audit mark's active generation: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values ($1, pg_current_xact_id(), $2)`, markedAt, generation); err != nil {
		return false, fmt.Errorf("store: insert the audit mark: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		if commitOutcomeUnknown(err) {
			return false, fmt.Errorf("store: the audit mark's COMMIT outcome is unknown; the mark may have committed: %w", err)
		}
		return false, fmt.Errorf("store: the audit mark's COMMIT failed: %w", err)
	}
	return true, nil
}

// PruneAuditMarks deletes disposable marks older than 24 hours at the statement's database time,
// across all generations, but always retains the newest marked_at (all ties included). It uses
// one autocommit statement on st.WorkPool and returns the number actually deleted, not the number
// that qualified in its snapshot. It never changes audit rows, frozen facts or generations. An
// error returns zero; a lost statement answer may still have committed the deletion. No retry is
// made, and a later call still preserves the newest mark.
func PruneAuditMarks(ctx context.Context, st *Store) (int64, error) {
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return 0, err
	}
	tag, err := pool.Exec(ctx, `delete from audit_marks
		where marked_at < statement_timestamp() - interval '24 hours'
		and marked_at < (select max(marked_at) from audit_marks)`)
	if err != nil {
		return 0, fmt.Errorf("store: prune disposable audit marks: %w", err)
	}
	return tag.RowsAffected(), nil
}

// AuditPeriodClosed reads closure in one short autocommit statement on st.WorkPool, which ends
// before the page's read (ReadGrantLog) starts. In that statement's snapshot, some committed mark of the
// active generation must have marked_at > until and marker_xid <= the snapshot's xmin. The active
// generation is read from audit_generations, not the protected registry, and neither the time nor
// the generation is cached. Copied predecessor marks cannot prove closure after rotation. No
// transaction or generation lock is left open, and an error never reports closure.
func AuditPeriodClosed(ctx context.Context, st *Store, until time.Time) (bool, error) {
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return false, err
	}
	var closed bool
	if err := pool.QueryRow(ctx, `select exists (select from audit_marks
		where source_generation = (select id from audit_generations where state = 'active')
		and marked_at > $1 and marker_xid <= pg_snapshot_xmin(pg_current_snapshot()))`, until).Scan(&closed); err != nil {
		return false, fmt.Errorf("store: read audit period closure: %w", err)
	}
	return closed, nil
}

// AuditMarkInterval is how often each broker process ticks its period marks (AuditMarker), in
// production seconds: while every transaction takes at most 10 seconds, a mark that follows a
// period's end passes the snapshot horizon, and so closes the period, within 30 seconds of it.
const AuditMarkInterval = 10 * time.Second

// AuditMarker is one broker process's period mark tick. Run ticks at once and then every Interval
// on Clock, whether or not any page of the grant log is read: each tick writes a mark
// (WriteAuditMark), whose election a tick of another process may win instead, and then deletes
// the marks older than 24 hours (PruneAuditMarks). Each tick is bounded by half its Interval on
// Clock, so a tick held up on a lock or a dead connection ends, and its election and connection
// go back, before the next tick is due.
//
// A step that fails is tried again at the next tick and never sooner. Its failure is logged at
// WARN once, when a run of failures starts, and its next success once at INFO
// (AuditMarkRecoveredMessage), as the broker's sweeper logs its sweeps (requests.Sweeper), so a
// database that stays away for an hour is two lines for each step. A tick that fails because Run's
// context has ended, the broker shutting down, logs nothing.
type AuditMarker struct {
	Store    *Store
	Interval time.Duration
	// Clock is the time Run's ticks and each tick's bound run on: nil is the wall clock
	// (clock.Real), and a test hands it a clocktest.Fake and moves it to a tick or a bound.
	Clock clock.Clock
	// Log is the logger of the marker's lines: nil is slog.Default(), read at each line.
	Log *slog.Logger
	// failing is, for each step, whether its last run failed (settle): the whole of what the
	// marker remembers between ticks.
	failing [len(auditMarkSteps)]bool
}

// AuditMarkRecoveredMessage is logged at INFO, with step=<the step's name in auditMarkSteps>, by
// the first run of a tick's step that succeeds after one that failed.
const AuditMarkRecoveredMessage = "broker: a period mark step that failed succeeded again"

// auditMarkStep is one step of a tick, in the tick's order: an index into auditMarkSteps and into
// AuditMarker.failing.
type auditMarkStep int

const (
	auditMarkStepMark auditMarkStep = iota
	auditMarkStepPrune
)

// auditMarkSteps names each step: name is the step field of both of its lines, and failed the
// message of its failure line.
var auditMarkSteps = [...]struct{ name, failed string }{
	auditMarkStepMark:  {"mark", "broker: the period mark tick could not write a mark; the next tick tries again"},
	auditMarkStepPrune: {"prune", "broker: the period mark tick could not delete the marks older than 24 hours; the next tick tries again"},
}

// Run ticks at once, then at every Interval on Clock, until ctx ends. Its ticks fall on a grid
// one Interval apart (clock.Ticker), and a tick that overran the next is followed by one at once.
// Interval must be positive.
func (m *AuditMarker) Run(ctx context.Context) {
	timers := m.timers()
	ticks := clock.NewTicker(timers, m.Interval, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			m.tick(ctx, timers)
			ticks.Next()
		}
	}
}

// tick writes one mark and prunes the old ones, both under one bound of half the Interval on
// timers. The prune runs whatever became of the mark: the two share nothing but the bound.
func (m *AuditMarker) tick(ctx context.Context, timers clock.Clock) {
	bounded, cancel := timers.WithTimeout(ctx, m.Interval/2)
	defer cancel()
	_, err := WriteAuditMark(bounded, m.Store)
	m.settle(ctx, auditMarkStepMark, err)
	_, err = PruneAuditMarks(bounded, m.Store)
	m.settle(ctx, auditMarkStepPrune, err)
}

// settle logs a change in one step's state, keyed on whether its last run failed and never on an
// error's text: the step's failure line at the first failure of a run, AuditMarkRecoveredMessage at
// the first success after one, and nothing for a run that goes on as the one before it went. A
// run that ends once ctx has, the broker shutting down, logs nothing and leaves the state as it
// was.
func (m *AuditMarker) settle(ctx context.Context, step auditMarkStep, err error) {
	switch {
	case ctx.Err() != nil:
	case err != nil && !m.failing[step]:
		m.logger().Warn(auditMarkSteps[step].failed, "step", auditMarkSteps[step].name, "error", err)
		m.failing[step] = true
	case err == nil && m.failing[step]:
		m.logger().Info(AuditMarkRecoveredMessage, "step", auditMarkSteps[step].name)
		m.failing[step] = false
	}
}

// timers is the clock Run's ticks and each tick's bound run on: Clock, or the wall clock when it
// is nil.
func (m *AuditMarker) timers() clock.Clock {
	if m.Clock == nil {
		return clock.Real()
	}
	return m.Clock
}

// logger is the logger of the marker's lines (AuditMarker.Log): Log, or slog.Default() when nil,
// read at each call.
func (m *AuditMarker) logger() *slog.Logger {
	if m.Log == nil {
		return slog.Default()
	}
	return m.Log
}
