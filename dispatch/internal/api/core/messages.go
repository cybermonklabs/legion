package core

import (
	"context"

	"fmt"

	"github.com/cybermonklabs/legion/dispatch/internal/access"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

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
