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
	NotifyAssignee bool         `json:"notify_assignee,omitempty" description:"Notify the issue assignee who can read the issue, or the project default assignee. Only the issue project's daemon can request this on a new unaddressed message."`
}

type MessageRecovery struct {
	CommentID      string `json:"comment_id,omitempty"`
	MessageID      string `json:"message_id,omitempty"`
	Delivery       string `json:"delivery"`
	LiveView       bool   `json:"live_view,omitempty"`
	NotifyAssignee bool   `json:"notify_assignee,omitempty"`
}

func (point MessageRecovery) Post() string {
	if point.CommentID != "" {
		return point.CommentID
	}
	return point.MessageID
}
