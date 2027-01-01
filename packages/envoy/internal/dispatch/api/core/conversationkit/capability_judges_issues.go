package conversationkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func IssueWriterOf(ctx context.Context, q core.Queryer, caller core.RuleCaller, supplied *model.Actor) (core.IssueWriter, error) {
	return core.WriterOf(ctx, q, caller, supplied, core.SessionActorOf)
}
