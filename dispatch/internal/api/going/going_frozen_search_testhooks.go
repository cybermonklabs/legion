//go:build testhooks

package going

import (
	"context"

	"errors"

	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/going"
)

var errGoingQuestionNotFrozen = errors.New("the frozen search holds no answer for this question")

func (s *Server) goingSeed(requestID, project, words string, local func(context.Context, string) (going.Found, error)) func(context.Context, string) (going.Found, error) {
	frozen := s.Deps.TestHooks.FrozenSearch
	if frozen == nil {
		return local
	}
	var seeded atomic.Bool
	return func(ctx context.Context, q string) (going.Found, error) {
		if q != words || !seeded.CompareAndSwap(false, true) {
			return local(ctx, q)
		}
		found, number, took, held := frozen.Next(project, words)
		if !held {
			return going.Found{}, errGoingQuestionNotFrozen
		}
		if err := s.Clock().Sleep(ctx, took); err != nil {
			return going.Found{}, err
		}
		s.Log().Info("dispatch going: the frozen seed", "run", requestID, "read", number, "took_ms", took.Milliseconds())
		return going.Found{Hits: goingHits(found)}, nil
	}
}
