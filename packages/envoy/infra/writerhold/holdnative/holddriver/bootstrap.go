//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
)

// placementTry bounds one try of a create while the stack places its first stores. The answer to a
// create can be lost while nats-server closes doubled routes, so an unanswered try is made again:
// the server answers a create of a stream that has the same configuration with that stream.
const placementTry = 10 * time.Second

// qualifyBootstrapPlacement creates the first required bucket, not a readiness
// probe resource. It sends AddStream itself: CreateKeyValue can turn an
// already-in-use refusal into an update.
func (s *stack) qualifyBootstrapPlacement(ctx context.Context, js nats.JetStreamContext) error {
	bucket, _ := bus.CopiedBucketConfig(bus.InterestBucket, 3)
	config := streamset.BucketStreamConfig(&bucket)
	condition := "first required R3 copied bucket " + config.Name + " placement"
	// Preserve the copied-bucket open's existing 36-second hang guard as one
	// stage limit, not a fresh allowance for each try.
	placementEnds := time.Now().Add(36 * time.Second)
	if s.bootstrapEnds.Before(placementEnds) {
		placementEnds = s.bootstrapEnds
	}
	placementCtx, cancelPlacement := context.WithDeadline(ctx, placementEnds)
	defer cancelPlacement()
	placementEnds, _ = placementCtx.Deadline()
	var last error
	err := waitUntil(placementCtx, 150*time.Millisecond, condition, func() (bool, error) {
		if err := placementCtx.Err(); err != nil {
			return false, fmt.Errorf("%s: %w", condition, context.Cause(placementCtx))
		}
		// A context's timer callback may not have run at its absolute deadline.
		if !time.Now().Before(placementEnds) {
			return false, fmt.Errorf("%s: %w", condition, context.DeadlineExceeded)
		}
		requestCtx, cancelRequest := context.WithTimeout(placementCtx, placementTry)
		_, _, err := bus.Bounded(requestCtx, nil, func() (*nats.StreamInfo, error) {
			return js.AddStream(&config, nats.Context(requestCtx))
		})
		again := placementTriedAgain(requestCtx, err)
		cancelRequest()
		if err == nil {
			if err := placementCtx.Err(); err != nil {
				return false, fmt.Errorf("%s: %w", condition, context.Cause(placementCtx))
			}
			if !time.Now().Before(placementEnds) {
				return false, fmt.Errorf("%s: %w", condition, context.DeadlineExceeded)
			}
			return true, nil
		}
		if !again {
			return false, fmt.Errorf("%s: %w", condition, err)
		}
		last = err
		return false, nil
	})
	if err != nil && last != nil {
		err = fmt.Errorf("%w; the last try before: %w", err, last)
	}
	return s.bootstrapError(err)
}

// untilPlaced runs create again while a try draws no answer or the server refuses its placement
// because it counts a peer as offline, until bootstrapEnds. nats-server closes doubled routes after
// the metadata group has its leader, and counts a peer as offline until it hears it on a route that
// stays.
func (s *stack) untilPlaced(ctx context.Context, what string, create func(context.Context) error) error {
	placementCtx, cancel := context.WithDeadline(ctx, s.bootstrapEnds)
	defer cancel()
	var last error
	err := waitUntil(placementCtx, 150*time.Millisecond, "the placement of "+what, func() (bool, error) {
		tryCtx, cancelTry := context.WithTimeout(placementCtx, placementTry)
		defer cancelTry()
		err := create(tryCtx)
		if err == nil || !placementTriedAgain(tryCtx, err) {
			return err == nil, err
		}
		last = err
		return false, nil
	})
	if err != nil && last != nil {
		return fmt.Errorf("%w; the last try before: %w", err, last)
	}
	return err
}

// placementTriedAgain says whether a create that ended with err under tryCtx is made again: the
// server refused it because it counts a peer as offline, or the try ended with no answer.
func placementTriedAgain(tryCtx context.Context, err error) bool {
	return bootstrapPlacementOffline(err) || tryCtx.Err() != nil && errors.Is(err, context.DeadlineExceeded)
}

// bootstrapPlacementOffline accepts only the pre-assignment refusal observed on
// both pinned servers. A different 10005 reason may be a permanent configuration
// error. A joined error is not this single refusal: another cause may be ambiguous.
func bootstrapPlacementOffline(err error) bool {
	for err != nil {
		switch api := err.(type) {
		case *nats.APIError:
			return api != nil && api.Code == 400 && api.ErrorCode == 10005 && api.Description == "no suitable peers for placement, peer offline"
		case *jetstream.APIError:
			return api != nil && api.Code == 400 && api.ErrorCode == 10005 && api.Description == "no suitable peers for placement, peer offline"
		case interface{ Unwrap() error }:
			err = api.Unwrap()
		default:
			return false
		}
	}
	return false
}

// bootstrapFailure keeps the full cause for errors.Is/As without printing a
// credential from an API description or a monitor's bounded non-200 body.
type bootstrapFailure struct {
	cause  error
	detail string
}

func (e bootstrapFailure) Error() string { return e.detail }
func (e bootstrapFailure) Unwrap() error { return e.cause }

func (s *stack) bootstrapError(err error) error {
	if err == nil {
		return nil
	}
	return bootstrapFailure{cause: err, detail: cleanLine(err.Error(), s.secrets)}
}
