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

func HasLiveViewMessageSource(headers http.Header) bool {
	return slices.Equal(headers.Values(contracts.DispatchMessageSourceHeader), []string{contracts.DispatchLiveViewMessageSource})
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
