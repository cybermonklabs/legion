package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func (s *Server) PostSystemMessage(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
	if actor.Kind != "system" || actor.ID == "" {
		return "", fmt.Errorf("a system message's author must be a system actor, not %q %q", actor.Kind, actor.ID)
	}
	if message.ID == "" {
		return "", errors.New("a system message needs the id it is stored under")
	}
	if posted, err := s.systemMessagePosted(ctx, actor, message); err != nil || posted {
		return message.ID, err
	}
	issueKey := message.IssueKey
	stored, err := docs.UnderTransactionSchema(poolguard.WithTransactionTracking(ctx), func(ctx context.Context) (model.Message, error) {
		input := core.CreateMessageInput{Body: message.Body}
		delivery, err := conversationkit.ValidateCreateMessage(&input)
		if err != nil {
			return model.Message{}, err
		}
		stored, _, err := conversationkit.Of(s.Server).CreateStoredMessage(ctx, message.ID, &issueKey, input, delivery, false, actor, nil)
		return stored, err
	})
	if issuekit.IsUniqueViolation(err) {
		if posted, readErr := s.systemMessagePosted(ctx, actor, message); readErr != nil || posted {
			return message.ID, readErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("post a message on %s: %w", message.IssueKey, err)
	}
	return stored.ID, nil
}

func (s *Server) systemMessagePosted(ctx context.Context, actor model.Actor, message model.SystemMessage) (bool, error) {
	var issue *string
	var kind, id string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select issue_key, coalesce(author ->> 'kind', ''), coalesce(author ->> 'id', '') from messages where id = $1::uuid
	`, message.ID).Scan(&issue, &kind, &id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read message %s: %w", message.ID, err)
	case issue == nil || *issue != message.IssueKey || kind != actor.Kind || id != actor.ID:
		return false, fmt.Errorf("message %s is not %s's post on %s", message.ID, actor.ID, message.IssueKey)
	}
	return true, nil
}
