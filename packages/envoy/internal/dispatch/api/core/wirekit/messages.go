package wirekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CreateMessageInput struct {
	Body           string       `json:"body" required:"true"`
	InReplyTo      *string      `json:"in_reply_to"`
	InReplyToBlock *string      `json:"in_reply_to_block"`
	Quote          *string      `json:"quote"`
	Occurrence     *int         `json:"occurrence"`
	Target         *string      `json:"target"`
	InheritTarget  bool         `json:"inherit_target,omitempty"`
	Delivery       *string      `json:"delivery"`
	Urgency        *string      `json:"urgency" closedset:"urgency"`
	Actor          *model.Actor `json:"actor"`
	// SearchIntake marks the automatic first message of a Search capture: its one intent has the
	// reason model.IntentReasonSearchIntake, which the relay does not send to a controller.
	SearchIntake bool `json:"-" dispatch:"private"`
	// BeforeCommit runs inside the transaction that stores the message, just before its commit, and
	// its error refuses the write.
	BeforeCommit func(context.Context, pgx.Tx) error `json:"-" dispatch:"private"`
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
