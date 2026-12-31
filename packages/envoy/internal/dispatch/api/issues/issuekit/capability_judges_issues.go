package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func IssueWriterOf(ctx context.Context, q core.Queryer, caller core.RuleCaller, supplied *model.Actor) (core.IssueWriter, error) {
	actor := caller.Actor
	if !caller.Human {
		var err error
		if actor, err = core.SessionActorOf(ctx, q, caller.Actor, supplied); err != nil {
			return core.IssueWriter{}, err
		}
	}
	return caller.Writing(actor.Recorded()), nil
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
