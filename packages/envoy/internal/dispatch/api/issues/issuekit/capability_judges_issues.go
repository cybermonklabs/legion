package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func OriginalReferenceReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, of core.ProjectPathForAPI, path core.PathValues) error {
	found, sees, err := core.ReadCallerRow(ctx, q, of, path, caller.Viewer)
	if err != nil {
		return err
	}
	if found && !sees {
		return core.ErrStepTargetUnreadable
	}
	return nil
}
