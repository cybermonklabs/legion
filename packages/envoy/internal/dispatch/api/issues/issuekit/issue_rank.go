package issuekit

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/boardrank"
)

// refuseBoardRank answers a boardrank refusal with the code and the text the issue board's move
func refuseBoardRank(err error) error {
	switch {
	case errors.Is(err, boardrank.ErrSelfNeighbour):
		return core.Errorf(apicode.RankInput, "rank neighbor must name another issue")
	case errors.Is(err, boardrank.ErrMissingNeighbour):
		return core.Errorf(apicode.RankInput, "rank neighbor does not exist")
	case errors.Is(err, boardrank.ErrUnordered):
		return core.Errorf(apicode.RankInput, "rank neighbors are not ordered")
	case errors.Is(err, boardrank.ErrOlderRelease):
		return core.Errorf(apicode.RankContended,
			"a move between equal neighbours waits while a process of an earlier release of Dispatch serves; nothing changed, so retry")
	}
	return err
}

func rankPlacementChanged() error {
	return core.Errorf(apicode.RankContended, "the issues around this move kept changing while it ran; nothing changed, so retry")
}
