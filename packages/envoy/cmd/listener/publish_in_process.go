package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

const inProcessPause = 50 * time.Millisecond

const (
	fullStreamPause   = 250 * time.Millisecond
	fullStreamLastTry = 500 * time.Millisecond
)

var errEarlierAttemptInProcess = errors.New("the request ended while an earlier publish under its message id was still in process")

func publishPastInProcess(ctx context.Context, clk clock.Clock, publish func() (bus.StoredAck, error)) (bus.StoredAck, error) {
	var refusal error
	ownSend := false
	for {
		ack, err := publish()
		if errors.Is(err, bus.ErrDuplicateInProcess) {
			refusal = err
			ownSend = ownSend || mayHaveStored(err)
			if err = clk.Sleep(ctx, inProcessPause); err == nil {
				continue
			}
		}
		switch {
		case refusal == nil:
			return ack, err
		case err == nil:
			ack.Resent = ack.Resent || ownSend
			return ack, nil
		}
		ownSend = ownSend || mayHaveStored(err)
		if ctx.Err() != nil {
			cause := ctx.Err()
			if errors.Is(err, cause) {
				cause = err
			}
			err = fmt.Errorf("%w: %w (after %w)", errEarlierAttemptInProcess, cause, refusal)
		} else {
			err = fmt.Errorf("%w: %w", errEarlierAttemptInProcess, err)
		}
		if ownSend && !mayHaveStored(err) {
			err = fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
		}
		return bus.StoredAck{}, err
	}
}

func publishPastFull(ctx context.Context, clk clock.Clock, longerBy time.Duration, publish func(context.Context) (bus.StoredAck, error)) (bus.StoredAck, error) {
	longer, _, release := clock.Outlast(clock.Real(), ctx, longerBy)
	defer release()
	end := time.Now().Add(publishDeliveryWindow)
	if deadline, bounded := longer.Deadline(); bounded && deadline.Before(end) {
		end = deadline
	}
	ownSend := false
	for try := ctx; ; try = longer {
		ack, err := publishPastInProcess(try, clk, func() (bus.StoredAck, error) { return publish(try) })
		ownSend = ownSend || mayHaveStored(err)
		switch {
		case err == nil:
			ack.Resent = ack.Resent || ownSend
			return ack, nil
		case errors.Is(err, bus.ErrStreamFull) && time.Until(end) > fullStreamPause+fullStreamLastTry &&
			clock.Real().Sleep(longer, fullStreamPause) == nil:
			continue
		case ownSend && !mayHaveStored(err):
			err = fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
		}
		return bus.StoredAck{}, err
	}
}

func earlierAttemptInProcess(err error) bool {
	return errors.Is(err, errEarlierAttemptInProcess)
}

func leavesStoreUnsettled(err error) bool {
	return mayHaveStored(err) || earlierAttemptInProcess(err)
}
