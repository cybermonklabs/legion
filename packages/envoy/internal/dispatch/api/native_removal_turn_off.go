package api

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadTurnOffRecord reads, through q, whether the native removal step's turn-off record exists: the
// one row of native_removal_turn_off (migration 20261221091602), which a process whose setting is
// off writes while the turn-on record exists (Latch.writeTurnOffRecord), and which the write of a
// new turn-on record deletes (WriteTurnOnRecord).
func ReadTurnOffRecord(ctx context.Context, q store.Queryer) (bool, error) {
	var present bool
	if err := q.QueryRow(ctx, `select exists (select from native_removal_turn_off)`).Scan(&present); err != nil {
		return false, err
	}
	return present, nil
}

// writeTurnOffRecord writes the turn-off record, naming the latch's commit, where it is absent, in
// one statement that writes only where it finds the turn-on record, bounded by
// latchStatementTimeout. Only a latch whose setting is off calls it, at Start and in each tick.
func (l *Latch) writeTurnOffRecord(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, latchStatementTimeout)
	defer cancel()
	_, err := l.pool.Exec(ctx, `
		insert into native_removal_turn_off (build_commit)
		select $1 where exists (select from native_removal_latch)
		on conflict (id) do nothing`, l.commit)
	return err
}

// TurnOffApproval is the approval of a person that a turn-off acts on: who gave it, and the link to
// that person's answer.
type TurnOffApproval struct {
	By, Link string
}

// TurnOffRefusal is the turn-off command's refusal, which deleted nothing. It names each fact that
// does not hold: EmptyApproval each field of the approval that is empty, by and link; NoTurnOnRecord
// that no turn-on record exists; NoTurnOffRecord that no turn-off record exists; and NotOff each
// live process whose row reports the value on, or no value, as a build from before the value report
// does.
type TurnOffRefusal struct {
	EmptyApproval   []string
	NoTurnOnRecord  bool
	NoTurnOffRecord bool
	NotOff          []processes.ProcessSetting
}

// Facts are the refusal's unmet facts, one line each.
func (r *TurnOffRefusal) Facts() []string {
	var facts []string
	if len(r.EmptyApproval) > 0 {
		facts = append(facts, "the approval's "+strings.Join(r.EmptyApproval, " and ")+" is empty")
	}
	if r.NoTurnOnRecord {
		facts = append(facts, "no turn-on record exists, so the step is off")
	}
	if r.NoTurnOffRecord {
		facts = append(facts, "no turn-off record exists, which a server whose DISPATCH_NATIVE_REMOVAL_STEP is off writes, and which its /healthz reports as turn_off_record")
	}
	for _, process := range r.NotOff {
		value := "no value, as a build from before the value report does"
		if process.NativeRemovalSetting != nil {
			value = "the value " + *process.NativeRemovalSetting
		}
		facts = append(facts, fmt.Sprintf("live server process %s (commit %s) reports %s", process.ID, cmp.Or(process.Commit, "unstamped"), value))
	}
	return facts
}

func (r *TurnOffRefusal) Error() string {
	return "the native removal step's turn-off is refused: " + strings.Join(r.Facts(), "; ")
}

// refuses reports whether a fact the refusal names does not hold.
func (r *TurnOffRefusal) refuses() bool {
	return len(r.EmptyApproval) > 0 || r.NoTurnOnRecord || r.NoTurnOffRecord || len(r.NotOff) > 0
}

// TurnedOff is the row of native_removal_turn_offs that a turn-off appended: the approval it acted
// on, its time, and the time and commit of the turn-on record it deleted.
type TurnedOff struct {
	ID               int64
	ApprovedBy       string
	Approval         string
	TurnedOffAt      time.Time
	RecordTurnedOnAt time.Time
	RecordCommit     string
}

// TurnOffNativeRemoval is the native removal step's turn-off command, the one deletion of the
// turn-on record, on the approval of a person. It refuses an approval whose giver or link is empty
// once trimmed, before any statement. Otherwise, in one transaction bounded at turnOnWriteBound,
// whose statements each wait at most 500 ms for a lock, it takes the registry's lock and then the
// step's gate, the order of the turn-on record's write (takeTurnOnLocks), and reads the turn-on
// record, the value of each live process (processes.LiveNativeRemovalSettings) and the turn-off
// record. Where no turn-on record or no turn-off record exists, or a live process reports any value
// but off, it answers a TurnOffRefusal that names each, and writes nothing. The registry's lock
// keeps a process from registering, or a lapsed row from returning, between that read and the
// delete. Otherwise it sets the transaction-local mark that the record's trigger admits a delete
// under, appends the approval with the record's time and commit to native_removal_turn_offs, deletes
// the turn-on record, which the trigger reads both facts again for, and commits.
func TurnOffNativeRemoval(ctx context.Context, pool *store.Pool, approval TurnOffApproval) (TurnedOff, error) {
	by, link := strings.TrimSpace(approval.By), strings.TrimSpace(approval.Link)
	var empty []string
	if by == "" {
		empty = append(empty, "by")
	}
	if link == "" {
		empty = append(empty, "link")
	}
	if len(empty) > 0 {
		return TurnedOff{}, &TurnOffRefusal{EmptyApproval: empty}
	}
	ctx, cancel := context.WithTimeout(ctx, turnOnWriteBound)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return TurnedOff{}, fmt.Errorf("begin the native removal step's turn-off: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := takeTurnOnLocks(ctx, tx); err != nil {
		return TurnedOff{}, err
	}
	state, err := ReadTurnOnRecord(ctx, tx)
	if err != nil {
		return TurnedOff{}, fmt.Errorf("read the turn-on record: %w", err)
	}
	settings, err := processes.LiveNativeRemovalSettings(ctx, tx)
	if err != nil {
		return TurnedOff{}, err
	}
	turnOff, err := ReadTurnOffRecord(ctx, tx)
	if err != nil {
		return TurnedOff{}, fmt.Errorf("read the turn-off record: %w", err)
	}
	record, on := state.Record()
	refusal := TurnOffRefusal{NoTurnOnRecord: !on, NoTurnOffRecord: !turnOff}
	for _, setting := range settings {
		if setting.NativeRemovalSetting == nil || *setting.NativeRemovalSetting != "off" {
			refusal.NotOff = append(refusal.NotOff, setting)
		}
	}
	if refusal.refuses() {
		return TurnedOff{}, &refusal
	}
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('dispatch.native_removal_turn_off', 'on', true)`); err != nil {
		return TurnedOff{}, fmt.Errorf("set the turn-off's mark: %w", err)
	}
	var turnedOff TurnedOff
	if err := tx.QueryRow(ctx, `
		insert into native_removal_turn_offs (approved_by, approval, record_turned_on_at, record_commit)
		values ($1, $2, $3, $4)
		returning id, approved_by, approval, turned_off_at, record_turned_on_at, record_commit`,
		by, link, record.TurnedOnAt, record.Commit).Scan(&turnedOff.ID, &turnedOff.ApprovedBy, &turnedOff.Approval,
		&turnedOff.TurnedOffAt, &turnedOff.RecordTurnedOnAt, &turnedOff.RecordCommit); err != nil {
		return TurnedOff{}, fmt.Errorf("record the turn-off's approval: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from native_removal_latch`); err != nil {
		return TurnedOff{}, fmt.Errorf("delete the turn-on record: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return TurnedOff{}, fmt.Errorf("commit the native removal step's turn-off: %w", err)
	}
	turnedOff.TurnedOffAt, turnedOff.RecordTurnedOnAt = turnedOff.TurnedOffAt.UTC(), turnedOff.RecordTurnedOnAt.UTC()
	return turnedOff, nil
}
