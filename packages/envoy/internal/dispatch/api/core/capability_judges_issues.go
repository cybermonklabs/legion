package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// WriterOrPersonOf is IssueWriterOf for a call that decides later whether the caller's person writes
// instead, and refuses a session with too long an id where that session writes.
func WriterOrPersonOf(ctx context.Context, q Queryer, caller RuleCaller, supplied *model.Actor) (IssueWriter, error) {
	return WriterOf(ctx, q, caller, supplied, sessionActorOfAnyLength)
}

func WriterOf(
	ctx context.Context, q Queryer, caller RuleCaller, supplied *model.Actor,
	session func(context.Context, Queryer, model.Actor, *model.Actor) (model.Actor, error),
) (IssueWriter, error) {
	actor := caller.Actor
	if !caller.Human {
		var err error
		if actor, err = session(ctx, q, caller.Actor, supplied); err != nil {
			return IssueWriter{}, err
		}
	}
	return caller.Writing(actor.Recorded()), nil
}
