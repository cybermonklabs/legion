package core

import (
	"context"
	"errors"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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
	for range ResolutionAttempts {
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

func HasCapability(capabilities []string, value string) bool {
	for _, capability := range capabilities {
		if capability == value {
			return true
		}
	}
	return false
}

func AdvertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	if target.State == dispatchenvoy.StateStopped && len(target.Capabilities) == 0 {
		return true
	}
	return HasCapability(target.Capabilities, delivery)
}
