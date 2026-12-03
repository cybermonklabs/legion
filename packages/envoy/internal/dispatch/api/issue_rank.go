package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
)

type rankInput struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

func (s *server) rankForInput(ctx context.Context, q queryer, held rankorder.Held, issueKey string, input rankInput) (string, error) {
	key, err := rankorder.Allocate(ctx, q, held, issueKey, rankorder.Place(input))
	return key, refuseBoardRank(err)
}

func refuseBoardRank(err error) error {
	switch {
	case errors.Is(err, rankorder.ErrNeighbourIsSelf):
		return errorf(apicode.RankInput, "rank neighbor must name another issue")
	case errors.Is(err, rankorder.ErrNoNeighbour):
		return errorf(apicode.RankInput, "rank neighbor does not exist")
	case errors.Is(err, rankorder.ErrNeighbourOutside):
		return errorf(apicode.RankInput, "rank neighbor must be in the same project")
	case errors.Is(err, rankorder.ErrNotOrdered):
		return errorf(apicode.RankInput, "rank neighbors are not ordered")
	default:
		return err
	}
}

func (s *server) newIssueRank(ctx context.Context, tx pgx.Tx, held rankorder.Held, boardParent, parent string) (string, error) {
	var queueReads func(*store.WriteBatch)
	if parent != "" && s.deps.ParentStatusRule.On() {
		// The FOR SHARE read orders the create against a close of its parent. If the close
		// updated first, this read waits and sees done. If it updates after this read, it
		// waits for the create, and its second read sees the new child (openChildrenOfAClose).
		queueReads = func(b *store.WriteBatch) {
			b.Queue("", `
				select title, status from issues where key = $1 for share
			`, parent).QueryRow(func(row pgx.Row) error {
				var title, status string
				if err := row.Scan(&title, &status); err != nil {
					return err
				}
				if conflict := createParentConflict(parent, title, status); conflict != nil {
					return conflict
				}
				return nil
			})
		}
	} else if boardParent == "" {
		return rankorder.Allocate(ctx, tx, held, "", rankorder.Place{})
	}
	return rankorder.AllocateNewIssue(ctx, tx, held, boardParent, queueReads)
}
