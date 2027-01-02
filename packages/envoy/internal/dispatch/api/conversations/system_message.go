package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *Server) PostSystemMessage(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
	if actor.Kind != "system" || actor.ID == "" {
		return "", fmt.Errorf("a system message's author must be a system actor, not %q %q", actor.Kind, actor.ID)
	}
	if message.ID == "" {
		return "", errors.New("a system message needs the id it is stored under")
	}
	if (message.IssueKey == "") == (message.Target == "") {
		return "", fmt.Errorf("a system message names an issue or a target, one of them: issue %q, target %q", message.IssueKey, message.Target)
	}
	input := core.CreateMessageInput{Body: message.Body}
	var issueKey *string
	if message.Target != "" {
		target, delivery := message.Target, "btw"
		input.Target, input.Delivery = &target, &delivery
	} else {
		issueKey = &message.IssueKey
	}
	delivery, err := conversationkit.ValidateCreateMessage(&input)
	if err != nil {
		return "", err
	}
	if input.Target != nil {
		message.Target = *input.Target
	}
	if posted, err := s.systemMessagePosted(ctx, actor, message); err != nil || posted {
		return message.ID, err
	}
	stored, err := docs.UnderTransactionSchema(poolguard.WithTransactionTracking(ctx), func(ctx context.Context) (model.Message, error) {
		stored, _, err := conversationkit.Of(s.Server).CreateStoredMessage(ctx, message.ID, issueKey, input, delivery, false, actor, nil)
		return stored, err
	})
	if issuekit.IsUniqueViolation(err) {
		if posted, readErr := s.systemMessagePosted(ctx, actor, message); readErr != nil || posted {
			return message.ID, readErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("post a message %s: %w", systemMessagePlace(message), err)
	}
	return stored.ID, nil
}

func systemMessagePlace(message model.SystemMessage) string {
	if message.Target != "" {
		return "to " + message.Target
	}
	return "on " + message.IssueKey
}

func (s *Server) systemMessagePosted(ctx context.Context, actor model.Actor, message model.SystemMessage) (bool, error) {
	var issue, target *string
	var kind, id string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select issue_key, target, coalesce(author ->> 'kind', ''), coalesce(author ->> 'id', '') from messages where id = $1::uuid
	`, message.ID).Scan(&issue, &target, &kind, &id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read message %s: %w", message.ID, err)
	case kind != actor.Kind || id != actor.ID,
		message.Target == "" && (issue == nil || *issue != message.IssueKey),
		message.Target != "" && (issue != nil || target == nil || *target != message.Target):
		return false, fmt.Errorf("message %s is not %s's post %s", message.ID, actor.ID, systemMessagePlace(message))
	}
	return true, nil
}
