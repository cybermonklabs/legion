//go:build testhooks

package recoverykit

import (
	pgx "github.com/jackc/pgx/v5"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const MarksBesideTheInboxForTest = MarksBesideTheInbox

type PersonMarksLockForTest = PersonMarksLock

type WriteConflictHookForTest = WriteConflictHook

var ErrSweepCutoffForTest = ErrSweepCutoff

var OwnTimeErrorForTest = func(err error) error { return ownTimeError{err} }

type SettlementTxFieldsForTest struct {
	Tx     pgx.Tx
	Cutoff SweepCutoff
}

const SweepCutOffLineForTest = sweepCutOffLine

var SweepPassErrorForTest = SweepPassError

var WithSweepCutoffForTest = WithSweepCutoff
