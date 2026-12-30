package documents

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func boundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeoutCause(ctx, core.ServerTransactionBound, core.ErrTransactionPastBound)
	return context.WithValue(bounded, core.TransactionBoundKey{}, struct{}{}), cancel
}

func commitUnderBound(ctx context.Context, tx core.Committer) error {
	err := core.CommitMarkingUnknown(ctx, tx)
	var unknown *core.CommitUnknownError
	switch {
	case !errors.As(err, &unknown):
		return err
	case !core.EndedAtBound(ctx, unknown.Err):
		return unknown.Err
	}
	return &core.CommitPastBoundError{Err: unknown.Err}
}
