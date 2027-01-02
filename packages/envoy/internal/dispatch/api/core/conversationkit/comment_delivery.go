package conversationkit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ScanCommentDelivery(row pgx.Row, extra ...any) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	fields := []any{
		&attempt.CommentID, &attempt.Target, &attempt.Attempt, &attempt.Delivery, &attempt.SessionID,
		&attempt.EnvelopeID, &attempt.Duplicate, &attempt.State, &attempt.Error, &attempt.ResolveError,
		&attempt.ReplyID, &attempt.CreatedAt, &attempt.RequestedBy, &attempt.AcceptedAt, &attempt.AcceptedAs,
		&attempt.WithdrawnAt, &attempt.Urgency, &attempt.ConnectedOnly, &attempt.CommandOutcome,
		&attempt.QueuesUnknownSession, &attempt.WriteReceipt, &attempt.WriteReceiptAt,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.CommentDelivery{}, err
	}
	return attempt, nil
}

func AttemptIsFor(attemptSession, session string) bool {
	return attemptSession != "" && attemptSession == session
}

const CommentDeliverySelect = `select ` + inboxsql.CommentDeliveryColumns + `
	from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3`

func LoadCommentDelivery(ctx context.Context, q core.Queryer, commentID, target string, attemptNumber int) (model.CommentDelivery, error) {
	attempt, err := ScanCommentDelivery(q.QueryRow(ctx, CommentDeliverySelect, commentID, target, attemptNumber))
	if err != nil {
		return model.CommentDelivery{}, err
	}
	return TimedCommentAttempt(ctx, q, attempt)
}
