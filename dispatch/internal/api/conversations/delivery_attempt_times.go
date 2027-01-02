package conversations

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func timedCommentAttempt(ctx context.Context, q core.Queryer, attempt model.CommentDelivery) (model.CommentDelivery, error) {
	attempts := []model.CommentDelivery{attempt}
	err := conversationkit.LoadCommentAttemptTimes(ctx, q, conversationkit.AppendFailedCommentAttempts(nil, attempts))
	return attempts[0], err
}
