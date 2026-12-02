package api

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

func (s *server) newIssueRank(ctx context.Context, q queryer, held rankorder.Held, parent string) (string, error) {
	if parent == "" {
		return rankorder.Allocate(ctx, q, held, "", rankorder.Place{})
	}
	return rankorder.AllocateBelowParent(ctx, q, held, parent)
}
