package driver

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/answerreply"
)

// Replier posts a message turn's reply, for session, to its Dispatch origin.
type Replier interface {
	Reply(ctx context.Context, session uuid.UUID, r answerreply.Reply) (answerreply.Posted, error)
}

// CredentialSource gives the Dispatch credential of a session's own identity, the original
// recipient's, which its replies present.
type CredentialSource interface {
	DispatchCredential(ctx context.Context, session uuid.UUID) (answerreply.Credential, error)
}

// DispatchReplies is the Replier of a harness: it posts through Client with the session's own
// credential from Credentials.
type DispatchReplies struct {
	Client      answerreply.Client
	Credentials CredentialSource
}

func (d DispatchReplies) Reply(ctx context.Context, session uuid.UUID, r answerreply.Reply) (answerreply.Posted, error) {
	if d.Credentials == nil {
		return answerreply.Posted{}, fmt.Errorf("no Dispatch credential source for session %s", session)
	}
	cred, err := d.Credentials.DispatchCredential(ctx, session)
	if err != nil {
		return answerreply.Posted{}, fmt.Errorf("the Dispatch credential of session %s: %w", session, err)
	}
	return d.Client.Post(ctx, cred, r)
}

// postedText is what the reply tool answers the model once Dispatch took the reply.
func postedText(p answerreply.Posted) string {
	id := p.ID
	if id == "" {
		id = "with no id in Dispatch's answer"
	}
	if p.Replayed {
		return fmt.Sprintf("The reply was already posted as %s; Dispatch kept that one answer.", id)
	}
	return fmt.Sprintf("Replied at the message's origin (post %s).", id)
}
