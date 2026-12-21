package api

import (
	"context"
	"errors"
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
type NativeRemovalState struct {
	Setting    bool       `json:"setting"`
	TurnedOnAt *time.Time `json:"turned_on_at"`
	Record     string     `json:"record"`
	Step       bool       `json:"step"`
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
// read_failed, the step off and no time, never a record absent that it did not read.
func (l *Latch) Healthz(read RecordRead) NativeRemovalState {
	answer := NativeRemovalState{Setting: l != nil && l.setting}
	switch record, found := read.State.Record(); {
	case !read.Read:
		answer.Record = turnOnRecordReadFailed
	case found:
		answer.TurnedOnAt, answer.Record, answer.Step = &record.TurnedOnAt, turnOnRecordPresent, true
	default:
		answer.Record = turnOnRecordAbsent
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
	}
}
