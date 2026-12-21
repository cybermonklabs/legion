package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
)

// ClassifyForTest classifies context cid of session sid on s's pinned connection, as a tail check
// does.
func ClassifyForTest(ctx context.Context, s *Service, sid, cid string) (Class, error) {
	conn, err := s.pinned()
	if err != nil {
		return Class{}, err
	}
	result, err := s.classify(ctx, conn, sid, cid, landingTailCheck)
	return result.class, err
}

// ResolveForTest resolves the registration that the head key of context cid of session sid holds,
// on s's pinned connection. A head key that does not decode, or holds no registration, resolves
// unavailable, as the evidence read of it fails.
func ResolveForTest(ctx context.Context, s *Service, sid, cid string) (contextstate.Resolution, error) {
	if _, _, err := headSubjects(sid, cid); err != nil {
		return contextstate.Resolution{}, err
	}
	conn, err := s.pinned()
	if err != nil {
		return contextstate.Resolution{}, err
	}
	unavailable := contextstate.Resolution{CatchupResolutionResult: listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnavailable}}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		if ctx.Err() != nil {
			return contextstate.Resolution{}, ctx.Err()
		}
		unavailable.Cause = err.Error()
		return unavailable, nil
	}
	if h.value == nil {
		unavailable.Cause = "the head key holds no registration"
		return unavailable, nil
	}
	return s.resolve(ctx, conn, h, h.value.Registration, h.value.Registration.Identity)
}
