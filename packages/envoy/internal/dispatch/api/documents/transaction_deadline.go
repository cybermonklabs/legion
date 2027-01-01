package documents

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

func commitUnderBound(ctx context.Context, tx documentkit.Committer) error {
	return boundedCommitError(ctx, tx.Commit(ctx))
}

func boundedCommitError(ctx context.Context, err error) error {
	err = documentkit.MarkCommitUnknown(err)
	var unknown *documentkit.CommitUnknownError
	switch {
	case !errors.As(err, &unknown):
		return err
	case !core.EndedAtBound(ctx, unknown.Err):
		return unknown.Err
	}
	return &core.CommitPastBoundError{Err: unknown.Err}
}

type boundedCommitTx struct{ pgx.Tx }

func (tx boundedCommitTx) Commit(ctx context.Context) error {
	return commitUnderBound(ctx, tx.Tx)
}

func (tx boundedCommitTx) Unwrapped() pgx.Tx { return tx.Tx }
