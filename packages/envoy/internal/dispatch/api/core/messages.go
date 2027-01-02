package core

import (
	"context"

	"net/http"
	"slices"

<<<<<<< HEAD
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
=======
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

<<<<<<< HEAD
type CreateMessageInput struct {
	Body           string                                             `json:"body" required:"true"`
	InReplyTo      *string                                            `json:"in_reply_to"`
	InReplyToBlock *string                                            `json:"in_reply_to_block"`
	Quote          *string                                            `json:"quote"`
	Occurrence     *int                                               `json:"occurrence"`
	Target         *string                                            `json:"target"`
	InheritTarget  bool                                               `json:"inherit_target,omitempty"`
	Delivery       *string                                            `json:"delivery"`
	Urgency        *string                                            `json:"urgency" closedset:"urgency"`
	Actor          *model.Actor                                       `json:"actor"`
	SendRequestKey *string                                            `json:"-" dispatch:"private"`
	LiveView       bool                                               `json:"-" dispatch:"private"`
	ReturnPending  bool                                               `json:"-" dispatch:"private"`
	SearchIntake   bool                                               `json:"-" dispatch:"private"`
	MentionPeople  *[]string                                          `json:"-" dispatch:"private"`
	RecordWith     func(b *store.WriteBatch, messageID string)        `json:"-" dispatch:"private"`
	BeforeCommit   func(context.Context, pgx.Tx, model.Message) error `json:"-" dispatch:"private"`
	// Committed runs once the transaction that stores the message has committed, before its first
	// delivery attempt, and on no other path.
	Committed func() `json:"-" dispatch:"private"`
=======
var ErrMessageMissing = Errorf(apicode.MessageNotFound, "message not found")

func HasLiveViewMessageSource(r *http.Request) bool {
	return slices.Equal(r.Header.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchLiveViewMessageSource})
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
