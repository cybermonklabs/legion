package documents

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
)

func commitUnderBound(ctx context.Context, tx documentkit.Committer) error {
	err := documentkit.CommitMarkingUnknown(ctx, tx)
	var unknown *documentkit.CommitUnknownError
	switch {
	case !errors.As(err, &unknown):
		return err
	case !core.EndedAtBound(ctx, unknown.Err):
		return unknown.Err
	}
	return &core.CommitPastBoundError{Err: unknown.Err}
}
