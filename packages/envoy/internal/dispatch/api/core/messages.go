package core

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
	NotifyAssignee bool                                               `json:"notify_assignee,omitempty" description:"Notify the issue assignee who can read the issue, or the project default assignee. Only the issue project's daemon can request this on a new unaddressed message."`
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
}

type MessageRecovery struct {
	MessageID      string `json:"message_id"`
	CommentID      string `json:"comment_id,omitempty"`
	Delivery       string `json:"delivery"`
	LiveView       bool   `json:"live_view,omitempty"`
	NotifyAssignee bool   `json:"notify_assignee,omitempty"`
}

// RefuseUnreadDirectMessage answers hidden where the admitted caller may not read the direct message id. A caller who sees every
// row may.
func RefuseUnreadDirectMessage(ctx context.Context, q Queryer, id string, hidden error) error {
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return err
	}
	var reads bool
	var reader []byte
	if err := q.QueryRow(ctx, directMessageReadableQuery, id, credential).Scan(&reads, &reader); err != nil {
		return fmt.Errorf("read whether the caller may read direct message %s: %w", id, err)
	}
	if err := access.KeepArgument(ctx, reader); err != nil {
		return err
	}
	if !reads {
		return hidden
	}
	return nil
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

const ReplyVisibility = `(select arg from reply_visibility)`

var directMessageReadableQuery = `
	with reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select ` + access.EveryRowSeen(ReplyVisibility) + ` or ` + access.MessageClause("m", ReplyVisibility) + `, ` + ReplyVisibility + `
	from messages m where m.id = $1`
