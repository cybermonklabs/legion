package graphkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func answerConflictWith(ctx context.Context, message string) {
	if answered, ok := ctx.Value(core.AnsweredConflictKey{}).(*core.AnsweredConflict); ok {
		answered.Message = message
	}
}
