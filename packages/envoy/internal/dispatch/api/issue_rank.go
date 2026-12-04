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

// newIssueRank allocates a new issue's board rank under held. queueReads, where it is not nil,
// queues reads of the create's own that go to the server in the rank read's round trip.
func (s *server) newIssueRank(ctx context.Context, tx pgx.Tx, held rankorder.Held, boardParent string, queueReads func(*store.WriteBatch)) (string, error) {
	if queueReads == nil && boardParent == "" {
		return rankorder.Allocate(ctx, tx, held, "", rankorder.Place{})
	}
	return rankorder.AllocateNewIssue(ctx, tx, held, boardParent, queueReads)
}
