package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type CreateMessageInput struct {
	Body           string                                      `json:"body" required:"true"`
	InReplyTo      *string                                     `json:"in_reply_to"`
	InReplyToBlock *string                                     `json:"in_reply_to_block"`
	Quote          *string                                     `json:"quote"`
	Occurrence     *int                                        `json:"occurrence"`
	Target         *string                                     `json:"target"`
	Delivery       *string                                     `json:"delivery"`
	Urgency        *string                                     `json:"urgency" closedset:"urgency"`
	Actor          *model.Actor                                `json:"actor"`
	SendRequestKey *string                                     `json:"-" dispatch:"private"`
	LiveView       bool                                        `json:"-" dispatch:"private"`
	ReturnPending  bool                                        `json:"-" dispatch:"private"`
	MentionPeople  *[]string                                   `json:"-" dispatch:"private"`
	RecordWith     func(b *store.WriteBatch, messageID string) `json:"-" dispatch:"private"`
	// Committed runs once the transaction that stores the message has committed, before its first
	// delivery attempt, and on no other path.
	Committed func() `json:"-" dispatch:"private"`
}

type MessageRecovery struct {
	MessageID string `json:"message_id"`
	CommentID string `json:"comment_id,omitempty"`
	Delivery  string `json:"delivery"`
	LiveView  bool   `json:"live_view,omitempty"`
}
