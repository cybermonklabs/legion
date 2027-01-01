package issuekit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func IssueWriterOf(ctx context.Context, q core.Queryer, caller core.RuleCaller, supplied *model.Actor) (core.IssueWriter, error) {
	return core.WriterOf(ctx, q, caller, supplied, core.SessionActorOf)
}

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
