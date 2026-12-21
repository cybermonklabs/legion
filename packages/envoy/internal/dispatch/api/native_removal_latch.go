package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TurnOnRecord is the native removal step's turn-on record, the one row of native_removal_latch
// (migration 20261221091602): when the step turned on, and the commit of the release that wrote it.
type TurnOnRecord struct {
	TurnedOnAt time.Time
	Commit     string
}

// TurnOnState is one read of the turn-on record: the record, or its absence. The record is one
// pointer, so a state holds a whole record or none, never a commit without its time.
type TurnOnState struct {
	record *TurnOnRecord
}

// On is whether the native removal step is on: exactly when the read found the record, whatever
// the setting says.
func (s TurnOnState) On() bool { return s.record != nil }

// Record is the record the read found, and whether it found one.
func (s TurnOnState) Record() (TurnOnRecord, bool) {
	if s.record == nil {
		return TurnOnRecord{}, false
	}
	return *s.record, true
}

// ReadTurnOnRecord is the one read of the turn-on record, through q, which each subscriber DELETE,
// the start and /healthz make. Its error is the caller's to answer, as 503 ENVOY_UNAVAILABLE for a
// removal: a read that fails never stands for the configured setting.
func ReadTurnOnRecord(ctx context.Context, q store.Queryer) (TurnOnState, error) {
	var record TurnOnRecord
	err := q.QueryRow(ctx, `select turned_on_at, build_commit from native_removal_latch where id`).Scan(&record.TurnedOnAt, &record.Commit)
	if errors.Is(err, pgx.ErrNoRows) {
		return TurnOnState{}, nil
	}
	if err != nil {
		return TurnOnState{}, err
	}
	record.TurnedOnAt = record.TurnedOnAt.UTC()
	return TurnOnState{record: &record}, nil
}

// WriteTurnOnRecord writes the turn-on record in tx, the caller's transaction, naming commit, with
// the setting it saw on. A record already there wins: the insert does nothing on a conflict of the
// one key, so it never fires the record's trigger, and processes that write at once leave one.
func WriteTurnOnRecord(ctx context.Context, tx pgx.Tx, commit string) error {
	_, err := tx.Exec(ctx, `insert into native_removal_latch (build_commit, setting_seen) values ($1, 'on') on conflict (id) do nothing`, commit)
	return err
}

// RecordRead is a read of the turn-on record that a caller made for one answer. Read is true only
// for a read that returned no error, so the zero value is a read that failed or never ran.
type RecordRead struct {
	State TurnOnState
	Read  bool
}

// The classes of NativeRemovalState.Record. turnOnRecordReadFailed names a failed read alone, since
// /healthz needs no sign-in and its error goes to the log.
const (
	turnOnRecordPresent    = "present"
	turnOnRecordAbsent     = "absent"
	turnOnRecordReadFailed = "read_failed"
)

// NativeRemovalState is /healthz's native_removal object. Setting is the configured value, which
// only the latch holds. TurnedOnAt, Record and Step come from one read of the turn-on record, so
// Step is true exactly when that read found the record, and false where it failed.
// UnprovenSessionRemovals is the copy of the record of unproven session removals that the latch's
// minute tick last read.
type NativeRemovalState struct {
	Setting                 bool                    `json:"setting"`
	TurnedOnAt              *time.Time              `json:"turned_on_at"`
	Record                  string                  `json:"record"`
	Step                    bool                    `json:"step"`
	UnprovenSessionRemovals UnprovenSessionRemovals `json:"unproven_session_removals"`
}

// Latch is one process's latch of the native removal step: the only holder of the setting
// (DISPATCH_NATIVE_REMOVAL_STEP), the read of the turn-on record at start, and the minute tick. A
// nil *Latch is the latch of a process whose setting is off.
type Latch struct {
	pool           *store.Pool
	setting        bool
	inboxPrefixSet bool
	commit         string
	clock          clock.Clock
	// logger is where the minute tick writes its failures; nil is the default logger.
	logger *slog.Logger
	// unprovenRemovals is the copy of the record of unproven session removals that /healthz
	// reports: the minute tick's last read of it, and nil until a read succeeds and while the last
	// one failed, so /healthz adds no statement of its own for it.
	unprovenRemovals atomic.Pointer[UnprovenSessionRemovals]
}

// NewLatch is the latch of a process on pool whose setting is setting, whose DISPATCH_INBOX_PREFIX
// is set where inboxPrefixSet says, built from commit, whose tick waits on clk.
func NewLatch(pool *store.Pool, setting, inboxPrefixSet bool, commit string, clk clock.Clock) *Latch {
	return &Latch{pool: pool, setting: setting, inboxPrefixSet: inboxPrefixSet, commit: commit, clock: clk}
}

// Start reads the turn-on record at the process's start, once the database is migrated, and
// writes nothing. Its caller judges from the answer what a start beside the record refuses.
func (l *Latch) Start(ctx context.Context) (TurnOnState, error) {
	return ReadTurnOnRecord(ctx, l.pool)
}

// ReadStep reads the turn-on record through q, as a removal decides its path; a nil latch reads it
// too.
func (l *Latch) ReadStep(ctx context.Context, q store.Queryer) (TurnOnState, error) {
	return ReadTurnOnRecord(ctx, q)
}

// Healthz is the native_removal object of one /healthz answer, built from read, the read of the
// turn-on record its caller made for that answer. A read that failed or never ran reports
// read_failed, the step off and no time, never a record absent that it did not read. The record of
// unproven session removals is the minute tick's copy, unread where it holds none.
func (l *Latch) Healthz(read RecordRead) NativeRemovalState {
	answer := NativeRemovalState{Setting: l != nil && l.setting, UnprovenSessionRemovals: UnprovenSessionRemovals{State: unprovenRemovalsUnread}}
	switch record, found := read.State.Record(); {
	case !read.Read:
		answer.Record = turnOnRecordReadFailed
	case found:
		answer.TurnedOnAt, answer.Record, answer.Step = &record.TurnedOnAt, turnOnRecordPresent, true
	default:
		answer.Record = turnOnRecordAbsent
	}
	if l != nil {
		if removals := l.unprovenRemovals.Load(); removals != nil {
			answer.UnprovenSessionRemovals = *removals
		}
	}
	return answer
}

// Run is the latch's minute tick until ctx ends. It makes no pass before serving closes, once the
// registry admits the process, and waits before each pass, the first included, up to a minute less
// a tenth of it, drawn afresh on the latch's clock (duty.JitteredWithin), so no wait passes a
// minute and the ticks of processes that started together drift apart.
func (l *Latch) Run(ctx context.Context, serving <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	for {
		if err := l.clock.Sleep(ctx, duty.JitteredWithin(time.Minute)); err != nil {
			return
		}
		l.tick(ctx)
	}
}

// latchStatementTimeout bounds each statement of the minute tick, so a database that stalls one,
// or a lock another transaction holds on the record's start row, holds the tick for no longer:
// the statement fails, its failure is logged, and the next tick tries again. It runs on the real
// clock, never the latch's, which only waits between ticks.
const latchStatementTimeout = 5 * time.Second

// tick is one pass of the minute tick: the heartbeat of the record of unproven session removals
// (writeUnprovenRemovalsHeartbeat), then the copy of that record that /healthz reports, read again.
// A failure of either is logged, and a failed read leaves the copy unread.
func (l *Latch) tick(ctx context.Context) {
	heartbeat, cancel := context.WithTimeout(ctx, latchStatementTimeout)
	err := writeUnprovenRemovalsHeartbeat(heartbeat, l.pool)
	cancel()
	if err != nil {
		l.log().Warn("dispatch: write the heartbeat of the record of unproven session removals", "error", err)
	}
	reading, cancel := context.WithTimeout(ctx, latchStatementTimeout)
	read, err := ReadUnprovenRemovals(reading, l.pool)
	cancel()
	if err != nil {
		l.unprovenRemovals.Store(nil)
		l.log().Warn("dispatch: read the record of unproven session removals for /healthz", "error", err)
		return
	}
	removals := unprovenSessionRemovalsOf(read)
	l.unprovenRemovals.Store(&removals)
}

// log is the logger the latch writes its lines to.
func (l *Latch) log() *slog.Logger {
	if l.logger != nil {
		return l.logger
	}
	return slog.Default()
}

// tickNativeRemovalLatch runs one pass of this process's latch's minute tick now, on the process
// the call reaches alone, so a test of a real process reads what a tick does without waiting out
// the minute. A server with no latch has no tick to run. Test-only: mounted only under
// Deps.TestHooksEnabled.
func (s *server) tickNativeRemovalLatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if s.deps.Latch == nil {
		status, body := testHookFailure(http.StatusServiceUnavailable, "LATCH_UNAVAILABLE", "this server runs no latch of the native removal step")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	s.deps.Latch.tick(r.Context())
	WriteJSON(w, http.StatusOK, testHookOK{OK: true})
}
