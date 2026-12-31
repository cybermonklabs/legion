package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DirectPostPayload struct {
	ID              string                  `json:"id"`
	IssueKey        *string                 `json:"issue_key"`
	ArtifactID      *string                 `json:"artifact_id"`
	ArtifactName    string                  `json:"artifact_name"`
	DirectSessionID *string                 `json:"direct_session_id"`
	BroadcastID     *string                 `json:"broadcast_id"`
	Author          model.Actor             `json:"author"`
	Body            string                  `json:"body"`
	BodyTruncated   bool                    `json:"body_truncated,omitempty"`
	ReplyTo         *string                 `json:"reply_to"`
	Answers         *string                 `json:"answers"`
	AskID           *string                 `json:"ask_id"`
	ThreadRootID    string                  `json:"thread_root_id,omitempty"`
	CreatedAt       time.Time               `json:"created_at"`
	EditedAt        *string                 `json:"edited_at"`
	DeletedAt       *time.Time              `json:"deleted_at"`
	DeletedBy       *model.Actor            `json:"deleted_by"`
	Mentions        []model.Mention         `json:"mentions"`
	Deliveries      []model.CommentDelivery `json:"deliveries"`
	ReplyBlock      *model.ReplyBlock       `json:"reply_block"`
}

func ScanCommentDelivery(row pgx.Row, extra ...any) (model.CommentDelivery, error) {
	var attempt model.CommentDelivery
	fields := []any{
		&attempt.CommentID, &attempt.Target, &attempt.Attempt, &attempt.Delivery, &attempt.SessionID,
		&attempt.EnvelopeID, &attempt.Duplicate, &attempt.State, &attempt.Error, &attempt.ResolveError,
		&attempt.ReplyID, &attempt.CreatedAt, &attempt.RequestedBy, &attempt.AcceptedAt, &attempt.AcceptedAs,
		&attempt.WithdrawnAt, &attempt.Urgency, &attempt.ConnectedOnly, &attempt.CommandOutcome,
		&attempt.QueuesUnknownSession,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.CommentDelivery{}, err
	}
	return attempt, nil
}

func LoadCommentDelivery(ctx context.Context, q Queryer, commentID, target string, attemptNumber int) (model.CommentDelivery, error) {
	attempt, err := ScanCommentDelivery(q.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attemptNumber))
	if err != nil {
		return model.CommentDelivery{}, err
	}
	return TimedCommentAttempt(ctx, q, attempt)
}

type CommentReplyRead struct {
	model.Comment
	Duplicate bool `json:"duplicate,omitempty"`
}

func DirectPostDeliveries(deliveries []model.CommentDelivery) []model.CommentDelivery {
	if deliveries == nil {
		return []model.CommentDelivery{}
	}
	return deliveries
}

func DirectPostPayloadOf(comment model.Comment) DirectPostPayload {
	body, truncated := model.EventBody(comment.Body)
	payload := DirectPostPayload{
		ID: comment.ID, IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, DirectSessionID: comment.DirectSessionID,
		BroadcastID: comment.BroadcastID, Author: comment.Author, Body: body, BodyTruncated: truncated, ReplyTo: comment.ReplyTo,
		Answers: comment.Answers, AskID: comment.AskID, CreatedAt: comment.CreatedAt, EditedAt: comment.EditedAt,
		DeletedAt: comment.DeletedAt, DeletedBy: comment.DeletedBy, Mentions: comment.Mentions,
		Deliveries: DirectPostDeliveries(comment.Deliveries), ReplyBlock: comment.ReplyBlock,
	}
	if comment.ReplyTo != nil && comment.AskID == nil {
		payload.ThreadRootID = *comment.ReplyTo
	}
	return payload
}
