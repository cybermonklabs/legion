package wirekit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// TransactionBound is ServerTransactionBound for the transaction of one write. A write that waits for
// its turn opens more than one transaction, and each has the whole bound from its start.
type TransactionBound struct {
	ends   time.Time
	Passed bool `json:"-" dispatch:"private"`
}

type TurnBoundKey struct{}

// WithTransactionBound marks ctx as a write's whose transactions have a bound, which BeginInTurn sets.
func WithTransactionBound(ctx context.Context) (context.Context, *TransactionBound) {
	bound := &TransactionBound{}
	return context.WithValue(ctx, TurnBoundKey{}, bound), bound
}

// Within gives ctx the end of the write's last transaction as its deadline.
func (b *TransactionBound) Within(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithDeadlineCause(ctx, b.ends, ErrTransactionPastBound)
}

func (b *TransactionBound) Start(ctx context.Context, tx pgx.Tx) (context.Context, func(), error) {
	b.ends = time.Now().Add(ServerTransactionBound)
	bounded, cancel := b.Within(ctx)
	release := func() {
		b.Passed = errors.Is(context.Cause(bounded), ErrTransactionPastBound)
		cancel()
	}
	if err := setTransactionLimits(bounded, tx, ServerTransactionBound); err != nil {
		release()
		return nil, nil, fmt.Errorf("set the transaction's bound: %w", err)
	}
	return bounded, release, nil
}

func UnderTransactionBound(ctx context.Context) bool {
	return ctx.Value(TransactionBoundKey{}) != nil || ctx.Value(TurnBoundKey{}) != nil
}

func LimitToTransactionBound(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Deadline()
	if !ok || !UnderTransactionBound(ctx) {
		return nil
	}
	return setTransactionLimits(ctx, tx, max(time.Until(deadline), time.Millisecond))
}

func setTransactionLimits(ctx context.Context, tx pgx.Tx, left time.Duration) error {
	limit := strconv.FormatInt(int64((left+time.Millisecond-1)/time.Millisecond), 10) + "ms"
	_, err := tx.Exec(ctx, `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`, limit)
	return err
}

type CommitPastBoundError struct {
	Err error `json:"-" dispatch:"private"`
}

func (e *CommitPastBoundError) Error() string {
	return "the bound of one server transaction ended while its commit ran: " + e.Err.Error()
}

func (e *CommitPastBoundError) Unwrap() error { return e.Err }

func EndedAtBound(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) &&
		(errors.Is(context.Cause(ctx), ErrTransactionPastBound) || errors.Is(err, ErrTransactionPastBound))
}

func StoppedBeforeCommit(ctx context.Context, err error) bool {
	if state := store.ReadSQLState(err); state.PgError() != nil {
		return state.Is(pgerrcode.LockNotAvailable, store.TransactionTimeout) || store.ReadCancellation(ctx, err) == store.TimedOut
	}
	return EndedAtBound(ctx, err)
}

// StoppedAtBoundError is the error of a write whose transaction its bound stopped, with the refusal that says so.
type StoppedAtBoundError struct {
	Refusal error `json:"-" dispatch:"private"`
	Err     error `json:"-" dispatch:"private"`
}

func (e *StoppedAtBoundError) Error() string { return e.Err.Error() }

func (e *StoppedAtBoundError) Unwrap() error { return e.Err }

// AtTransactionBound is err, an error of a write whose transaction ran on ctx, as the write's handler returns it: a
// StoppedAtBoundError where the transaction's bound stopped the write, since nothing behind the handler sees ctx.
func AtTransactionBound(ctx context.Context, err error) error {
	if !UnderTransactionBound(ctx) {
		return err
	}
	var commit *CommitPastBoundError
	switch {
	case errors.As(err, &commit):
		return &StoppedAtBoundError{Err: err, Refusal: Errorf(apicode.TransactionOutcomeUnknown,
			"the %s bound of one server transaction ended while the request's commit ran, so it may have been applied: a read shows whether it was, and sending it again is safe, since a second send makes no second change",
			ServerTransactionBound)}
	case StoppedBeforeCommit(ctx, err):
		return &StoppedAtBoundError{Err: err, Refusal: Errorf(apicode.TransactionTimeout,
			"the request ran past the %s bound of one server transaction and was stopped before its commit, so nothing was written, and sending it again is safe",
			ServerTransactionBound)}
	}
	return err
}
