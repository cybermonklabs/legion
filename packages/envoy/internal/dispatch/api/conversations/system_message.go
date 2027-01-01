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
	if posted, err := s.systemCommentPosted(ctx, actor, message); err != nil || posted {
		return message.ID, err
	}
	_, err := docs.UnderTransactionSchema(poolguard.WithTransactionTracking(ctx), func(ctx context.Context) (struct{}, error) {
		return struct{}{}, s.writeSystemComment(ctx, actor, message)
	})
	if issuekit.IsUniqueViolation(err) {
		if posted, readErr := s.systemCommentPosted(ctx, actor, message); readErr != nil || posted {
			return message.ID, readErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("post a comment on %s: %w", message.IssueKey, err)
	}
	return message.ID, nil
}

func (s *Server) writeSystemComment(ctx context.Context, actor model.Actor, message model.SystemMessage) error {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.LockIssue(ctx, tx, message.IssueKey)
		return err
	})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	created, stored, err := conversationkit.Of(s.Server).QueueIssueCommentAs(ctx, tx, ledger, message.ID, core.IssueOwner(message.IssueKey), actor, message.Body)
	if err != nil {
		return err
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, core.AppendedEvents(created)...)
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, message.ID, stored)
	return nil
}

func (s *Server) systemCommentPosted(ctx context.Context, actor model.Actor, message model.SystemMessage) (bool, error) {
	var issue *string
	var kind, id string
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select issue_key, coalesce(author ->> 'kind', ''), coalesce(author ->> 'id', '') from comments where id = $1::uuid
	`, message.ID).Scan(&issue, &kind, &id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read comment %s: %w", message.ID, err)
	case issue == nil || *issue != message.IssueKey || kind != actor.Kind || id != actor.ID:
		return false, fmt.Errorf("comment %s is not %s's post on %s", message.ID, actor.ID, message.IssueKey)
	}
	return true, nil
}
