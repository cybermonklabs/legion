package documents

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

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
