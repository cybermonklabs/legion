package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const inProcessPause = 50 * time.Millisecond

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

func earlierAttemptInProcess(err error) bool {
	return errors.Is(err, errEarlierAttemptInProcess)
}

func leavesStoreUnsettled(err error) bool {
	return mayHaveStored(err) || earlierAttemptInProcess(err)
}
