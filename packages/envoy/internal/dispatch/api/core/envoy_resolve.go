package core

import (
	"context"
	"errors"
)

var ErrStaleResolution = errors.New("listener resolution is stale")

const ResolutionAttempts = 2

func ResolveThenLock[R, T any](
	ctx context.Context,
	resolve func(context.Context) (R, error),
	write func(context.Context, R) (T, error),
	stale error,
) (T, error) {
	var zero T
	for round := range ResolutionAttempts {
		ctx := context.WithValue(ctx, resolutionRoundKey{}, round)
		resolved, err := resolve(ctx)
		if err != nil {
			return zero, err
		}
		result, err := write(ctx, resolved)
		if !errors.Is(err, ErrStaleResolution) {
			return result, err
		}
	}
	return zero, stale
}

func WithClaimHolders[T any](
	ctx context.Context,
	s *Server,
	write func(context.Context, map[string]PlanHolder) (T, error),
	contended error,
) (T, error) {
	holders := make(map[string]PlanHolder)
	for attempt := range 3 {
		result, err := write(ctx, holders)
		var pending PlanClaimsUnjudged
		if !errors.As(err, &pending) {
			return result, err
		}
		if attempt == 2 {
			break
		}
		for _, claim := range pending.Claims {
			live, err := s.FetchHolderLiveness(ctx, s.Database(), claim.holder, claim.viewer)
			holders[claim.issue] = PlanHolder{judged: Judgement{Holder: &claim.holder, Live: live}, err: err}
			if err != nil {
				break
			}
		}
	}
	var zero T
	return zero, contended
}

func HasCapability(capabilities []string, value string) bool {
	for _, capability := range capabilities {
		if capability == value {
			return true
		}
	}
	return false
}
