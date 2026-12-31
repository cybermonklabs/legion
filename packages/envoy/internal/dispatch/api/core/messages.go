package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
}

type MessageRecovery struct {
	MessageID string `json:"message_id"`
	CommentID string `json:"comment_id,omitempty"`
	Delivery  string `json:"delivery"`
	LiveView  bool   `json:"live_view,omitempty"`
}

const MessageThreadCTE = `
		with recursive thread as (
			select id, target, in_reply_to from messages where id = $1
			union all
			select m.id, m.target, m.in_reply_to from messages m join thread t on m.id = t.in_reply_to
		)`

func (s *Server) RefuseNamedConversationSession(ctx context.Context, q Queryer, caller model.Actor, session string) error {
	if CredentialProvesSession(caller) && caller.ID == session {
		return nil
	}
	return refuseSessionOfAnotherPerson(ctx, q, caller.Owner, session)
}
