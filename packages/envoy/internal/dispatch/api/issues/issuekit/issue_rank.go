package issuekit

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
)

// refuseBoardRank answers a boardrank refusal with the code and the text of a board move's or an
// issue create's answer.
func refuseBoardRank(err error) error {
	switch {
	case errors.Is(err, boardrank.ErrSelfNeighbour):
		return core.Errorf(apicode.RankInput, "rank neighbor must name another issue")
	case errors.Is(err, boardrank.ErrMissingNeighbour):
		return core.Errorf(apicode.RankInput, "rank neighbor does not exist")
	case errors.Is(err, boardrank.ErrUnordered):
		return core.Errorf(apicode.RankInput, "rank neighbors are not ordered")
	case errors.Is(err, boardrank.ErrMadeLater):
		return core.Errorf(apicode.RankContended,
			"on each of this create's three tries, an issue of its project and of the rank it would take was made after the try began; nothing changed, so retry")
	case errors.Is(err, boardrank.ErrOlderRelease):
		return core.Errorf(apicode.RankContended,
			"a move that gives other issues new ranks waits while a process of an earlier release of Dispatch serves; nothing changed, so retry")
	}
	return err
}

func renumberWindowSpent() error {
	return core.Errorf(apicode.RankContended,
		"this move gives other issues new ranks, and other writes held a lock or row it needs until 5 seconds after it first read that it must; nothing changed, so retry")
}

func rankPlacementChanged() error {
	return core.Errorf(apicode.RankContended, "the issues around this move kept changing while it ran; nothing changed, so retry")
}
