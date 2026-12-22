package api

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
)

type rankInput struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

// issueRankText is what the issue PATCH routes' descriptions say of a move (rank).
const issueRankText = "rank is {before, after}: the issues this one lands directly before and after in the one board " +
	"order across every project (rank in byte order, then creation time, then key), each an issue of any project the " +
	"caller may see; a move naming one lands directly next to it. A neighbour no issue holds, and one of another project " +
	"the caller may not see, are 400 RANK_INPUT 'rank neighbor does not exist'; the issue itself is 'rank neighbor must " +
	"name another issue'; and an after that does not come before before is 'rank neighbors are not ordered'. A move " +
	"between two neighbours of one rank gives each issue of that rank from before on a new rank that keeps every issue's " +
	"place, each with an issue.updated naming the moved issue as its cause; while a process of an earlier release still " +
	"serves, that move is 409 RANK_CONTENDED, and so is any move whose place changed three times under it; neither " +
	"changes anything."

// refuseBoardRank answers a boardrank refusal with the code and the text the issue board's move
// has always answered it with, and passes any other error through.
func refuseBoardRank(err error) error {
	switch {
	case errors.Is(err, boardrank.ErrSelfNeighbour):
		return errorf(apicode.RankInput, "rank neighbor must name another issue")
	case errors.Is(err, boardrank.ErrMissingNeighbour):
		return errorf(apicode.RankInput, "rank neighbor does not exist")
	case errors.Is(err, boardrank.ErrUnordered):
		return errorf(apicode.RankInput, "rank neighbors are not ordered")
	case errors.Is(err, boardrank.ErrOlderRelease):
		return errorf(apicode.RankContended,
			"a move between equal neighbours waits while a process of an earlier release of Dispatch serves; nothing changed, so retry")
	}
	return err
}

// rankPlacementChanged answers a move whose placement changed under it rankMoveAttempts times.
func rankPlacementChanged() error {
	return errorf(apicode.RankContended, "the issues around this move kept changing while it ran; nothing changed, so retry")
}
