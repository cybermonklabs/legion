package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

const ServerTransactionBound = 5 * time.Second

var ErrTransactionPastBound = errors.New("the transaction ran past the bound of one server transaction")

type TransactionBoundKey struct{}

// BoundedTransaction is ctx for one server transaction of its own: it ends at ServerTransactionBound, and a statement
// that the bound stops says so (ErrTransactionPastBound).
func BoundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeoutCause(ctx, ServerTransactionBound, ErrTransactionPastBound)
	return context.WithValue(bounded, TransactionBoundKey{}, struct{}{}), cancel
}

var (
	TransactionPastBoundRefusal = apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout}
	CommitPastBoundRefusal      = apicode.Refusal{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown}
)

// TransactionBound is ServerTransactionBound for the transaction of one write. A write that waits for
// its turn opens more than one transaction, and each has the whole bound from its start.
type TransactionBound struct {
	ends   time.Time
	passed bool
}

type turnBoundKey struct{}

// WithTransactionBound marks ctx as a write's whose transactions have a bound, which BeginInTurn sets.
func WithTransactionBound(ctx context.Context) (context.Context, *TransactionBound) {
	bound := &TransactionBound{}
	return context.WithValue(ctx, turnBoundKey{}, bound), bound
}

// Within gives ctx the end of the write's last transaction as its deadline.
func (b *TransactionBound) Within(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithDeadlineCause(ctx, b.ends, ErrTransactionPastBound)
}

func (b *TransactionBound) start(ctx context.Context, tx pgx.Tx) (context.Context, func(), error) {
	b.ends = time.Now().Add(ServerTransactionBound)
	bounded, cancel := b.Within(ctx)
	release := func() {
		b.passed = errors.Is(context.Cause(bounded), ErrTransactionPastBound)
		cancel()
	}
	if err := setTransactionLimits(bounded, tx, ServerTransactionBound); err != nil {
		release()
		return nil, nil, fmt.Errorf("set the transaction's bound: %w", err)
	}
	return bounded, release, nil
}

func underTransactionBound(ctx context.Context) bool {
	return ctx.Value(TransactionBoundKey{}) != nil || ctx.Value(turnBoundKey{}) != nil
}

func limitToTransactionBound(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Deadline()
	if !ok || !underTransactionBound(ctx) {
		return nil
	}
	return setTransactionLimits(ctx, tx, max(time.Until(deadline), time.Millisecond))
}

func setTransactionLimits(ctx context.Context, tx pgx.Tx, left time.Duration) error {
	limit := strconv.FormatInt(int64((left+time.Millisecond-1)/time.Millisecond), 10) + "ms"
	_, err := tx.Exec(ctx, `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`, limit)
	return err
}

type Committer interface {
	Commit(ctx context.Context) error
}

type CommitPastBoundError struct {
	Err error `json:"-" dispatch:"private"`
}

func (e *CommitPastBoundError) Error() string {
	return "the bound of one server transaction ended while its commit ran: " + e.Err.Error()
}

func (e *CommitPastBoundError) Unwrap() error { return e.Err }

type CommitUnknownError struct {
	Err error `json:"-" dispatch:"private"`
}

func (e *CommitUnknownError) Error() string {
	return "the commit was sent and may have been applied: " + e.Err.Error()
}

func (e *CommitUnknownError) Unwrap() error { return e.Err }

func CommitMarkingUnknown(ctx context.Context, tx Committer) error {
	err := tx.Commit(ctx)
	if err == nil || store.CommitStoredNothing(err) {
		return err
	}
	return &CommitUnknownError{Err: err}
}

func EndedAtBound(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) &&
		(errors.Is(context.Cause(ctx), ErrTransactionPastBound) || errors.Is(err, ErrTransactionPastBound))
}

func stoppedBeforeCommit(ctx context.Context, err error) bool {
	if state := store.ReadSQLState(err); state.PgError() != nil {
		return state.Is(pgerrcode.LockNotAvailable, sqlstate.TransactionTimeout) || store.ReadCancellation(ctx, err) == store.TimedOut
	}
	return EndedAtBound(ctx, err)
}

func valueLockRefusal(err error) error {
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return err
	}
	return Errorf(apicode.TransactionTimeout,
		"a pull request that names what the request stores was being written for longer than %s, so the request was stopped before its commit, nothing was written, and sending it again is safe",
		store.SaveLockWait)
}

func transactionTimeoutError(r *http.Request, err error) error {
	if r == nil || !underTransactionBound(r.Context()) {
		return nil
	}
	var commit *CommitPastBoundError
	switch {
	case errors.As(err, &commit):
		return Errorf(apicode.TransactionOutcomeUnknown,
			"the %s bound of one server transaction ended while the request's commit ran, so it may have been applied: a read shows whether it was, and sending it again is safe, since a second send makes no second change",
			ServerTransactionBound)
	case stoppedBeforeCommit(r.Context(), err):
		return Errorf(apicode.TransactionTimeout,
			"the request ran past the %s bound of one server transaction and was stopped before its commit, so nothing was written, and sending it again is safe",
			ServerTransactionBound)
	}
	return nil
}
