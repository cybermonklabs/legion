package core

import (
	"context"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var ErrMessageMissing = Errorf(apicode.MessageNotFound, "message not found")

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

func HasLiveViewMessageSource(r *http.Request) bool {
	return slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchLiveViewMessageSource})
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

func MessageListedSQL(row string) string {
	return `(` + row + `.moved or exists (
		    select 1 from comment_deliveries sent where sent.comment_id = ` + row + `.id and sent.queues_unknown_session))`
}

func (s *Server) RefuseNamedConversationSession(ctx context.Context, q Queryer, caller model.Actor, session string) error {
	if CredentialProvesSession(caller) && caller.ID == session {
		return nil
	}
	return refuseSessionOfAnotherPerson(ctx, q, caller.Owner, session)
}
