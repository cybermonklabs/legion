package wirekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CreateMessageInput struct {
	Body           string       `json:"body" required:"true"`
	InReplyTo      *string      `json:"in_reply_to"`
	InReplyToBlock *string      `json:"in_reply_to_block"`
	Quote          *string      `json:"quote"`
	Occurrence     *int         `json:"occurrence"`
	Target         *string      `json:"target"`
	Delivery       *string      `json:"delivery"`
	Urgency        *string      `json:"urgency" closedset:"urgency"`
	Actor          *model.Actor `json:"actor"`
}

type MessageRecovery struct {
	CommentID string `json:"comment_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Delivery  string `json:"delivery"`
	LiveView  bool   `json:"live_view,omitempty"`
}

func (point MessageRecovery) Post() string {
	if point.CommentID != "" {
		return point.CommentID
	}
	return point.MessageID
}
