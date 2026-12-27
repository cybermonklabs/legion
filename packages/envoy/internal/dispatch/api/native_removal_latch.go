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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TurnOnRecord is the native removal step's turn-on record, the one row of native_removal_latch
// (migration 20261224190900): when the step turned on, and the commit of the release that wrote it.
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
// Probe and TransferReadProbe are the process's last probes (SetProbes).
type NativeRemovalState struct {
	Setting                 bool                    `json:"setting"`
	TurnedOnAt              *time.Time              `json:"turned_on_at"`
	Record                  string                  `json:"record"`
	Step                    bool                    `json:"step"`
	Pending                 TurnOnPending           `json:"pending"`
	UnprovenSessionRemovals UnprovenSessionRemovals `json:"unproven_session_removals"`
	TurnOffRecord           string                  `json:"turn_off_record"`
	ServedRead              *ServedRead             `json:"served_read"`
	Probe                   NativeRemovalProbe      `json:"probe"`
	TransferReadProbe       NativeRemovalProbe      `json:"transfer_read_probe"`
}

const (
	probePermitted = "permitted"
	probeRefused   = "refused"
	probeUnknown   = "unknown"
	probeNotMade   = "not_probed"
	probeTimeout   = "timeout"
	probeFailed    = "failed"
)

const (
	// ProbeNATSDisabled is why a process with NATS disabled sends no probe.
	ProbeNATSDisabled = "nats_disabled"
	// ProbeInboxPrefixUnset is why a process with no inbox prefix of Dispatch's sends no probe.
	ProbeInboxPrefixUnset = "inbox_prefix_unset"
)

// NativeRemovalProbe is what one probe of a native removal's permissions read: Result is permitted,
// refused where NATS refused a request or its reply subject, or unknown. At is when the probe ended,
// nil where none was sent, and Reason is the fixed class of an unknown result, nil for the others:
// /healthz needs no sign-in, so the error goes to the log alone.
type NativeRemovalProbe struct {
	Result string     `json:"result"`
	At     *time.Time `json:"at"`
	Reason *string    `json:"reason"`
	err    error
}

// NativeRemovalProbes are a process's two probes at one connection to NATS: of catch-up's removal
// and of the transfer read (BusNativeRemoval.Probe).
type NativeRemovalProbes struct {
	Unfollow     NativeRemovalProbe
	TransferRead NativeRemovalProbe
}

// UnsentProbes are the probes of a process that sends none, for reason.
func UnsentProbes(reason string) NativeRemovalProbes {
	unsent := NativeRemovalProbe{Result: probeUnknown, Reason: &reason}
	return NativeRemovalProbes{Unfollow: unsent, TransferRead: unsent}
}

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
	pool             *store.Pool
	setting          bool
	inboxPrefixSet   bool
	commit           string
	clock            clock.Clock
	logger           *slog.Logger
	hooks            turnOnHooks
	factsAt          *time.Time
	unprovenRemovals atomic.Pointer[UnprovenSessionRemovals]
	pending          atomic.Pointer[TurnOnPending]
	served           ServedReader
	servedRead       atomic.Pointer[ServedRead]
	noServedReader   sync.Once
	probes           atomic.Pointer[NativeRemovalProbes]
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

// SetProbes keeps probes as the ones Healthz reports, and logs the error of each that read refused
// or unknown. The turn-on's write waits for no probe: a removal that NATS refuses answers 503 and
// stays pending.
func (l *Latch) SetProbes(probes NativeRemovalProbes) {
	l.probes.Store(&probes)
	l.logProbe("unfollow", probes.Unfollow)
	l.logProbe("transfer_read", probes.TransferRead)
}

func (l *Latch) logProbe(name string, probe NativeRemovalProbe) {
	if probe.err != nil {
		l.log().Warn("dispatch: a probe of the native removal's permissions did not read permitted",
			"probe", name, "result", probe.Result, "error", probe.err)
	}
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
// read found no record, and empty and null otherwise. The probes are the last SetProbes kept, each
// unknown before the first.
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
	probes := UnsentProbes(probeNotMade)
	if l != nil {
		if held := l.probes.Load(); held != nil {
			probes = *held
		}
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
	answer.Probe, answer.TransferReadProbe = probes.Unfollow, probes.TransferRead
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

const latchStatementTimeout = 5 * time.Second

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

const turnOnWriteBound = time.Second

const spanHeartbeatGap = 10 * time.Minute

func lastCompleteUTCDayStart(at time.Time) time.Time {
	year, month, day := at.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
}

// ReadTurnOnFacts judges, through q, the facts of the native removal step's turn-on, and answers
// each that does not hold (readTurnOnFactsAt), at the database's now() of its read.
func ReadTurnOnFacts(ctx context.Context, q store.Queryer, inboxPrefixSet bool) (TurnOnPending, error) {
	return readTurnOnFactsAt(ctx, q, inboxPrefixSet, nil)
}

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
// lock (processes.LockRegistry) and then the step's gate, the order in which an older build's
// registration takes them (its insert, then the trigger of migration
// 20261224190902_native_removal_protocol), reads the live processes below the step's protocol again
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

func takeTurnOnLocks(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('lock_timeout', '500ms', true), pg_catalog.set_config('statement_timeout', '500ms', true)`); err != nil {
		return err
	}
	if err := processes.LockRegistry(ctx, tx); err != nil {
		return err
	}
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock($1, $2)`, store.NativeRemovalGateNamespace, store.NativeRemovalGateKey); err != nil {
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
