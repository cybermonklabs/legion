package conversations

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func timedCommentAttempt(ctx context.Context, q core.Queryer, attempt model.CommentDelivery) (model.CommentDelivery, error) {
	attempts := []model.CommentDelivery{attempt}
	err := core.LoadCommentAttemptTimes(ctx, q, core.AppendFailedCommentAttempts(nil, attempts))
	return attempts[0], err
}
