package core

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/boardrank"
)

type RankInput struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

// refuseBoardRank answers a boardrank refusal with the code and the text the issue board's move
func refuseBoardRank(err error) error {
	switch {
	case errors.Is(err, boardrank.ErrSelfNeighbour):
		return Errorf(apicode.RankInput, "rank neighbor must name another issue")
	case errors.Is(err, boardrank.ErrMissingNeighbour):
		return Errorf(apicode.RankInput, "rank neighbor does not exist")
	case errors.Is(err, boardrank.ErrUnordered):
		return Errorf(apicode.RankInput, "rank neighbors are not ordered")
	case errors.Is(err, boardrank.ErrOlderRelease):
		return Errorf(apicode.RankContended,
			"a move between equal neighbours waits while a process of an earlier release of Dispatch serves; nothing changed, so retry")
	}
	return err
}

func rankPlacementChanged() error {
	return Errorf(apicode.RankContended, "the issues around this move kept changing while it ran; nothing changed, so retry")
}
