package conversationkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AttemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

func LoadCommentDelivery(ctx context.Context, q core.Queryer, commentID, target string, attemptNumber int) (model.CommentDelivery, error) {
	attempt, err := attempts.Scan(q.QueryRow(ctx, `
		select `+attempts.Columns+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attemptNumber))
	if err != nil {
		return model.CommentDelivery{}, err
	}
	return TimedCommentAttempt(ctx, q, attempt)
}
