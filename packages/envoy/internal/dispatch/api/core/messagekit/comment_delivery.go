package messagekit

import (
	"time"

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
