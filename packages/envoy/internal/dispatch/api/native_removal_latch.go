package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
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
// the setting it saw on, and where it wrote it deletes the turn-off record in the same
// transaction. A record already there wins: the insert does nothing on a conflict of the one key,
// so it never fires the record's trigger, processes that write at once leave one, and a write that
// found the record leaves the turn-off record that a process whose setting is off wrote beside it.
func WriteTurnOnRecord(ctx context.Context, tx pgx.Tx, commit string) error {
	written, err := tx.Exec(ctx, `insert into native_removal_latch (build_commit, setting_seen) values ($1, 'on') on conflict (id) do nothing`, commit)
	if err != nil || written.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `delete from native_removal_turn_off`)
	return err
}

// RecordRead is the reads of the turn-on record and of the turn-off record that a caller made for
// one answer. Read is true only for a read of the turn-on record that returned no error, and
// TurnOffRead likewise for the turn-off record's, so the zero value is two reads that failed or
// never ran.
type RecordRead struct {
	State       TurnOnState
	Read        bool
	TurnOff     bool
	TurnOffRead bool
}

// The classes of NativeRemovalState.Record and TurnOffRecord. turnOnRecordReadFailed names a failed
// read alone, since /healthz needs no sign-in and its error goes to the log.
const (
	turnOnRecordPresent    = "present"
	turnOnRecordAbsent     = "absent"
	turnOnRecordReadFailed = "read_failed"
)

// NativeRemovalState is /healthz's native_removal object. Setting is the configured value, which
// only the latch holds. TurnedOnAt, Record and Step come from one read of the turn-on record, so
// Step is true exactly when that read found the record, and false where it failed. Pending is the
// list of the turn-on's facts that do not hold, as the latch's minute tick last tried the record's
// write (TurnOn): empty where the setting is off, before the first try, and in every answer whose
// read found the record, so no answer reports the step on beside a pending fact.
// UnprovenSessionRemovals is the copy of the record of unproven session removals that the latch's
// minute tick last read. TurnOffRecord comes from the caller's read of the turn-off record.
// ServedRead is the latch's last read of catch-up's served key (repair) where the setting is on and
// the answer's own read of the turn-on record found none, and nil otherwise, also before any read.
type NativeRemovalState struct {
	Setting                 bool                    `json:"setting"`
	TurnedOnAt              *time.Time              `json:"turned_on_at"`
	Record                  string                  `json:"record"`
	Step                    bool                    `json:"step"`
	Pending                 TurnOnPending           `json:"pending"`
	UnprovenSessionRemovals UnprovenSessionRemovals `json:"unproven_session_removals"`
	TurnOffRecord           string                  `json:"turn_off_record"`
	ServedRead              *ServedRead             `json:"served_read"`
}

// The facts of the native removal step's turn-on, each as TurnOnFact.Fact names it where it does
// not hold, and the two fixed classes of a failed try, which name it without the database's text,
// since /healthz needs no sign-in.
const (
	turnOnFactInboxPrefix     = "inbox_prefix"
	turnOnFactUnprovenRemoval = "unproven_session_removal"
	turnOnFactStartTime       = "start_time"
	turnOnFactSpan            = "span"
	turnOnFactBelowProtocol   = "process_below_protocol"
	turnOnReadFailed          = "read_failed"
	turnOnWriteFailed         = "write_failed"
)

// TurnOnFact is one fact of the turn-on that does not hold, or a failed try: Fact names it, Kind is
// the kind of credential of an unproven removal, At the time that fails the fact, where it has one,
// and Process and Commit the live process below the step's protocol.
type TurnOnFact struct {
	Fact    string     `json:"fact"`
	Kind    string     `json:"kind,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	Process string     `json:"process,omitempty"`
	Commit  string     `json:"commit,omitempty"`
}

// TurnOnPending is the list of the turn-on's facts that do not hold, in the order ReadTurnOnFacts
// judges them, or the one class of a try that failed.
type TurnOnPending []TurnOnFact

// turnOnHooks let a test step the turn-on write's transaction against a registration it races, and
// the minute tick against the latch's clock: begun runs once the transaction has begun, before its
// first lock, with the process id of the backend it runs on; read runs once the transaction has
// read no live process below the step's protocol, before its insert, and the write waits for it to
// return; tickBegun runs first in each tick, after Run has read the tick's start, so a move of the
// latch's clock it makes counts in the tick's time. Each is nil in production.
type turnOnHooks struct {
	begun     func(pid uint32)
	read      func()
	tickBegun func()
}

// Latch is one process's latch of the native removal step: the only holder of the setting
// (DISPATCH_NATIVE_REMOVAL_STEP), the read of the turn-on record at start, and the minute tick,
// which writes the record once the turn-on's facts hold (TurnOn); where the setting is on, the
// start and each tick repair a restore that lost the record on catch-up's served key (repair), and
// where it is off they write the turn-off record (writeTurnOffRecord). A nil *Latch is the latch
// of a process whose setting is off.
type Latch struct {
	pool           *store.Pool
	setting        bool
	inboxPrefixSet bool
	commit         string
	clock          clock.Clock
	// logger is where the minute tick writes its failures; nil is the default logger.
	logger *slog.Logger
	hooks  turnOnHooks
	// factsAt, nil in production, is a test's time for the turn-on's facts and the tick's
	// heartbeat in place of the database's now(), which no test can set to the 12:00 UTC at which
	// each check row of the one complete UTC day makes its write.
	factsAt *time.Time
	// unprovenRemovals is the copy of the record of unproven session removals that /healthz
	// reports: the minute tick's last read of it, and nil until a read succeeds and while the last
	// one failed, so /healthz adds no statement of its own for it.
	unprovenRemovals atomic.Pointer[UnprovenSessionRemovals]
	// pending is the list TurnOn or the repair last answered, which /healthz reports: nil before
	// the first try.
	pending atomic.Pointer[TurnOnPending]
	// served is the read of catch-up's served key the repair makes, nil in a process with no NATS,
	// and servedRead its last answer, which /healthz reports: nil before the first read.
	served     ServedReader
	servedRead atomic.Pointer[ServedRead]
	// noServedReader logs once that a latch with no read repairs no restore.
	noServedReader sync.Once
}

// NewLatch is the latch of a process on pool whose setting is setting, whose DISPATCH_INBOX_PREFIX
// is set where inboxPrefixSet says, built from commit, whose tick waits on clk, and whose repair of
// a restore reads catch-up's served key through served, nil in a process with no NATS.
func NewLatch(pool *store.Pool, setting, inboxPrefixSet bool, commit string, clk clock.Clock, served ServedReader) *Latch {
	return &Latch{pool: pool, setting: setting, inboxPrefixSet: inboxPrefixSet, commit: commit, clock: clk, served: served}
}

// Start reads the turn-on record at the process's start, once the database is migrated, and
// answers that read. Where the setting is on and the read found no record, it runs the first pass
// of the repair of a restore (repair), and answers the record as that pass leaves it: openDatabase
// calls Start before the process serves, so the pass's bounded read of catch-up's served key
// comes before any removal. Where the setting is off it writes the turn-off record instead, which
// it writes only beside the turn-on record (writeTurnOffRecord), and logs a failed write, which
// refuses no start. Its caller judges from the answer what a start beside the record refuses.
func (l *Latch) Start(ctx context.Context) (TurnOnState, error) {
	state, err := ReadTurnOnRecord(ctx, l.pool)
	if !l.setting {
		if err := l.writeTurnOffRecord(ctx); err != nil {
			l.log().Warn("dispatch: write the native removal step's turn-off record at start", "error", err)
		}
		return state, err
	}
	if err == nil && !state.On() {
		if _, tried := l.repair(ctx); tried {
			state, err = ReadTurnOnRecord(ctx, l.pool)
		}
	}
	return state, err
}

// ReadStep reads the turn-on record through q, as a removal decides its path; a nil latch reads it
// too.
func (l *Latch) ReadStep(ctx context.Context, q store.Queryer) (TurnOnState, error) {
	return ReadTurnOnRecord(ctx, q)
}

// Healthz is the native_removal object of one /healthz answer, built from read, the reads of the
// turn-on record and of the turn-off record its caller made for that answer. A read that failed or
// never ran reports read_failed, and for the turn-on record the step off and no time, never a
// record absent that it did not read. The record of unproven session removals is the minute tick's
// copy, unread where it holds none. The pending list is the last answer of TurnOn or the repair, and
// served_read the repair's last read of catch-up's served key, each where the setting is on and
// read found no record, and empty and null otherwise.
func (l *Latch) Healthz(read RecordRead) NativeRemovalState {
	answer := NativeRemovalState{Setting: l != nil && l.setting, Pending: TurnOnPending{},
		UnprovenSessionRemovals: UnprovenSessionRemovals{State: unprovenRemovalsUnread}}
	switch record, found := read.State.Record(); {
	case !read.Read:
		answer.Record = turnOnRecordReadFailed
	case found:
		answer.TurnedOnAt, answer.Record, answer.Step = &record.TurnedOnAt, turnOnRecordPresent, true
	default:
		answer.Record = turnOnRecordAbsent
	}
	switch {
	case !read.TurnOffRead:
		answer.TurnOffRecord = turnOnRecordReadFailed
	case read.TurnOff:
		answer.TurnOffRecord = turnOnRecordPresent
	default:
		answer.TurnOffRecord = turnOnRecordAbsent
	}
	if l != nil {
		if removals := l.unprovenRemovals.Load(); removals != nil {
			answer.UnprovenSessionRemovals = *removals
		}
		if pending := l.pending.Load(); l.setting && !answer.Step && pending != nil && len(*pending) > 0 {
			answer.Pending = *pending
		}
		if l.setting && answer.Record == turnOnRecordAbsent {
			answer.ServedRead = l.servedRead.Load()
		}
	}
	return answer
}

// Run is the latch's minute tick until ctx ends. It makes no pass before serving closes, once the
// registry admits the process. Before each pass it waits a draw of up to a minute less a tenth of
// it, made afresh on the latch's clock (duty.JitteredWithin), less the time the pass before took on
// that clock, never below zero: so two passes start at most a minute apart, the turn-off record's
// write runs at least once in each MaintenanceSweepInterval, and the ticks of processes that
// started together drift apart.
func (l *Latch) Run(ctx context.Context, serving <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	var took time.Duration
	for {
		if err := l.clock.Sleep(ctx, max(duty.JitteredWithin(time.Minute)-took, 0)); err != nil {
			return
		}
		began := l.clock.Now()
		l.tick(ctx)
		took = l.clock.Now().Sub(began)
	}
}

// latchStatementTimeout bounds each statement of the minute tick, so a database that stalls one,
// or a lock another transaction holds on the record's start row, holds the tick for no longer:
// the statement fails, its failure is logged, and the next tick tries again. It runs on the real
// clock, never the latch's, which only waits between ticks.
const latchStatementTimeout = 5 * time.Second

// tick is one pass of the minute tick: the heartbeat of the record of unproven session removals
// (writeUnprovenRemovalsHeartbeat), then, where the setting is off, the turn-off record's write
// (writeTurnOffRecord), and where it is on, the repair of a restore (repair), then, unless the
// repair tried the record's write, a try of that write (TurnOn), which reads that heartbeat's span,
// then the copy of the record that /healthz reports, read again. A failure of any is logged, and a
// failed read leaves the copy unread.
func (l *Latch) tick(ctx context.Context) {
	if l.hooks.tickBegun != nil {
		l.hooks.tickBegun()
	}
	heartbeat, cancel := context.WithTimeout(ctx, latchStatementTimeout)
	err := writeUnprovenRemovalsHeartbeat(heartbeat, l.pool, l.factsAt)
	cancel()
	if err != nil {
		l.log().Warn("dispatch: write the heartbeat of the record of unproven session removals", "error", err)
	}
	if !l.setting {
		if err := l.writeTurnOffRecord(ctx); err != nil {
			l.log().Warn("dispatch: write the native removal step's turn-off record", "error", err)
		}
	}
	if _, tried := l.repair(ctx); !tried {
		if _, err := l.TurnOn(ctx); err != nil {
			l.log().Warn("dispatch: try the native removal step's turn-on", "error", err)
		}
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

// turnOnWriteBound bounds the transaction of the turn-on write and of the turn-off command
// (TurnOffNativeRemoval), all of it and a test hook's hold included, so each holds the registry's
// lock well inside each heartbeat's own 2-second bound. It runs on the wall clock, never the
// latch's, since it bounds the database's waits.
const turnOnWriteBound = time.Second

// spanHeartbeatGap is the age past which the newest heartbeat of the record of unproven session
// removals breaks its span: the gap after which the tick's heartbeat starts a new span
// (writeUnprovenRemovalsHeartbeat).
const spanHeartbeatGap = 10 * time.Minute

// lastCompleteUTCDayStart is 00:00 UTC of the last complete UTC day before at, the one boundary of
// the turn-on's facts. A day counted as 24 hours back from at would pass, at a write at 12:00 UTC, a
// DELETE made at 00:00 UTC of the day before.
func lastCompleteUTCDayStart(at time.Time) time.Time {
	year, month, day := at.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
}

// ReadTurnOnFacts judges, through q, the facts of the native removal step's turn-on, and answers
// each that does not hold (readTurnOnFactsAt), at the database's now() of its read.
func ReadTurnOnFacts(ctx context.Context, q store.Queryer, inboxPrefixSet bool) (TurnOnPending, error) {
	return readTurnOnFactsAt(ctx, q, inboxPrefixSet, nil)
}

// readTurnOnFactsAt answers each fact of the turn-on that does not hold, in this order:
// DISPATCH_INBOX_PREFIX unset (inboxPrefixSet false); the facts of the record of unproven session
// removals (judgeUnprovenRemovals), from its one read (ReadUnprovenRemovals), judged at at where a
// test sets it and otherwise at the read's now(); and each live process below the step's protocol
// (processes.LiveBelowNativeRemovalProtocol), with its id, commit and heartbeat. It writes nothing.
func readTurnOnFactsAt(ctx context.Context, q store.Queryer, inboxPrefixSet bool, at *time.Time) (TurnOnPending, error) {
	var pending TurnOnPending
	if !inboxPrefixSet {
		pending = append(pending, TurnOnFact{Fact: turnOnFactInboxPrefix})
	}
	read, err := ReadUnprovenRemovals(ctx, q)
	if err != nil {
		return nil, err
	}
	if at != nil {
		read.Now = *at
	}
	pending = append(pending, judgeUnprovenRemovals(read)...)
	below, err := processes.LiveBelowNativeRemovalProtocol(ctx, q)
	if err != nil {
		return nil, err
	}
	return append(pending, belowProtocolFacts(below)...), nil
}

// judgeUnprovenRemovals answers each fact of read that holds the turn-on back, against
// lastCompleteUTCDayStart of read.Now, the database's clock, on which the record's times are
// written: each kind of credential, transition, tmux and other, whose last subscriber DELETE naming
// a session it does not prove was made at the day's start or later, with that time; the start time
// of the record, after the day's start, with that time, or absent; and its span, with the span's
// start where that is after the day's start, and otherwise with the newest heartbeat where that is
// more than spanHeartbeatGap old, since only a tick's heartbeat starts the new span such a gap calls
// for, or absent with the start row.
func judgeUnprovenRemovals(read UnprovenRemovals) TurnOnPending {
	var pending TurnOnPending
	dayStart := lastCompleteUTCDayStart(read.Now)
	for _, kind := range []struct {
		name string
		at   *time.Time
	}{
		{unprovenRemovalTransition, read.Kinds.Transition},
		{unprovenRemovalTmux, read.Kinds.Tmux},
		{unprovenRemovalOther, read.Kinds.Other},
	} {
		if kind.at != nil && !kind.at.Before(dayStart) {
			pending = append(pending, TurnOnFact{Fact: turnOnFactUnprovenRemoval, Kind: kind.name, At: utcTime(*kind.at)})
		}
	}
	since := read.Since
	if since == nil {
		return append(pending, TurnOnFact{Fact: turnOnFactStartTime}, TurnOnFact{Fact: turnOnFactSpan})
	}
	if since.StartedAt.After(dayStart) {
		pending = append(pending, TurnOnFact{Fact: turnOnFactStartTime, At: utcTime(since.StartedAt)})
	}
	switch {
	case since.SpanStartedAt.After(dayStart):
		pending = append(pending, TurnOnFact{Fact: turnOnFactSpan, At: utcTime(since.SpanStartedAt)})
	case read.Now.Sub(since.HeartbeatAt) > spanHeartbeatGap:
		pending = append(pending, TurnOnFact{Fact: turnOnFactSpan, At: utcTime(since.HeartbeatAt)})
	}
	return pending
}

func utcTime(at time.Time) *time.Time {
	at = at.UTC()
	return &at
}

func belowProtocolFacts(below []processes.Process) TurnOnPending {
	facts := make(TurnOnPending, 0, len(below))
	for _, process := range below {
		facts = append(facts, TurnOnFact{Fact: turnOnFactBelowProtocol, Process: process.ID, Commit: process.Commit, At: utcTime(process.HeartbeatAt)})
	}
	return facts
}

// TurnOn tries the write of the turn-on record, on each tick of a latch whose setting is on, and
// keeps its answer, the pending list /healthz reports (Healthz); where the setting is off it
// writes nothing and keeps nothing. It reads the record, and where it exists writes nothing. It
// judges the facts (ReadTurnOnFacts), outside any transaction, and where one does not hold writes
// nothing and answers each. Where all hold, it writes in one transaction bounded at
// turnOnWriteBound, whose statements each wait at most 500 ms for a lock: it takes the registry's
// lock (processes.TakeRegistryLock) and then the step's gate, the order in which an older build's
// registration takes them (its insert, then the trigger of migration
// 20261221105739_native_removal_protocol), reads the live processes below the step's protocol again
// in a statement of its own, and inserts the record (WriteTurnOnRecord) only where it finds none,
// answering each it finds. The registry's lock keeps out of that window a renewal of an older
// process's row, which judges the row live under that lock and then stamps it with an update no
// trigger sees. A failed read answers read_failed and a failed write write_failed, each with its
// error, which the tick logs; the next tick tries again.
func (l *Latch) TurnOn(ctx context.Context) (TurnOnPending, error) {
	if !l.setting {
		l.pending.Store(nil)
		return nil, nil
	}
	pending, err := l.turnOn(ctx)
	l.pending.Store(&pending)
	return pending, err
}

// turnOn is TurnOn's try, with the setting on.
func (l *Latch) turnOn(ctx context.Context) (TurnOnPending, error) {
	reading, cancel := context.WithTimeout(ctx, latchStatementTimeout)
	defer cancel()
	state, err := ReadTurnOnRecord(reading, l.pool)
	if err != nil {
		return TurnOnPending{{Fact: turnOnReadFailed}}, fmt.Errorf("read the turn-on record: %w", err)
	}
	if state.On() {
		return nil, nil
	}
	pending, err := readTurnOnFactsAt(reading, l.pool, l.inboxPrefixSet, l.factsAt)
	if err != nil {
		return TurnOnPending{{Fact: turnOnReadFailed}}, fmt.Errorf("read the turn-on's facts: %w", err)
	}
	if len(pending) > 0 {
		return pending, nil
	}
	if pending, err = l.writeTurnOnRecord(ctx); err != nil {
		return TurnOnPending{{Fact: turnOnWriteFailed}}, fmt.Errorf("write the turn-on record: %w", err)
	}
	return pending, nil
}

// writeTurnOnRecord is TurnOn's transaction: nil once the record has committed, and the live
// processes below the step's protocol it found instead.
func (l *Latch) writeTurnOnRecord(ctx context.Context) (TurnOnPending, error) {
	ctx, cancel := context.WithTimeout(ctx, turnOnWriteBound)
	defer cancel()
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if l.hooks.begun != nil {
		l.hooks.begun(tx.Conn().PgConn().PID())
	}
	if err := takeTurnOnLocks(ctx, tx); err != nil {
		return nil, err
	}
	below, err := processes.LiveBelowNativeRemovalProtocol(ctx, tx)
	if err != nil {
		return nil, err
	}
	if len(below) > 0 {
		return belowProtocolFacts(below), nil
	}
	if l.hooks.read != nil {
		l.hooks.read()
	}
	if err := WriteTurnOnRecord(ctx, tx, l.commit); err != nil {
		return nil, err
	}
	return nil, tx.Commit(ctx)
}

// takeTurnOnLocks takes, in tx, the registry's lock (processes.TakeRegistryLock) and then the
// step's gate, the order in which an older build's registration takes them (its insert, then the
// trigger of migration 20261221105739_native_removal_protocol), with each statement of tx waiting at
// most 500 ms for a lock: the record's write and the turn-off command each hold the registry's
// lock, which every heartbeat takes within its 2-second bound.
func takeTurnOnLocks(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('lock_timeout', '500ms', true), pg_catalog.set_config('statement_timeout', '500ms', true)`); err != nil {
		return err
	}
	if err := processes.TakeRegistryLock(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, store.NativeRemovalGateNamespace, store.NativeRemovalGateKey); err != nil {
		return fmt.Errorf("take the native removal step's gate: %w", err)
	}
	return nil
}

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
