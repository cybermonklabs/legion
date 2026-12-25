package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.store.ClearGeneration(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.rereadLinks(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the generation of %s: %w", issue.Key, err)
	}
	return nil
}

func (e *Engine) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64) error {
	if err := e.store.ClearTreeGeneration(ctx, tx, tree, generation); err != nil {
		return err
	}
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
	}
	for _, member := range members {
		if err := e.rereadLinks(ctx, tx, member.Key); err != nil {
			return fmt.Errorf("clear the generation of tree %s: %w", tree, err)
		}
	}
	return nil
}

func (e *Engine) rereadLinks(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused.OutOfSet() {
			continue
		}
		if err := e.enqueue(ctx, tx, issue, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number, Cleared: true}); err != nil {
			return err
		}
	}
	return nil
}
