package sessionlog

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// WaitStopOutcome listens before reading, so a completion between the read and the wait is not
// missed. A redial marker forces another read after a notification gap.
func (l *PG) WaitStopOutcome(ctx context.Context, sid uuid.UUID, deliveryID string) (StopOutcome, error) {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	notices, err := l.Follow(waitCtx, "stop-outcome-"+uuid.NewString())
	if err != nil {
		return StopOutcome{}, err
	}
	for {
		outcome, err := l.StopOutcome(waitCtx, sid, deliveryID)
		if err != nil || outcome.CompleteSeq != 0 {
			return outcome, err
		}
		if err := waitForSessionNotice(waitCtx, notices, sid); err != nil {
			return StopOutcome{}, err
		}
	}
}

// WaitStopSettled waits for a live completion. An imported completion is not a settlement.
func (l *PG) WaitStopSettled(ctx context.Context, sid uuid.UUID, deliveryID string) (StopSettlement, error) {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	notices, err := l.Follow(waitCtx, "stop-settled-"+uuid.NewString())
	if err != nil {
		return StopSettlement{}, err
	}
	for {
		settlement, err := l.StopSettlement(waitCtx, sid, deliveryID)
		if err != nil || settlement.Settled {
			return settlement, err
		}
		if err := waitForSessionNotice(waitCtx, notices, sid); err != nil {
			return StopSettlement{}, err
		}
	}
}

func waitForSessionNotice(ctx context.Context, notices <-chan Notice, sid uuid.UUID) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case notice, open := <-notices:
			if !open {
				if err := ctx.Err(); err != nil {
					return err
				}
				return errors.New("sessionlog: stop notification listener closed")
			}
			if notice.Session == sid || notice.Session == uuid.Nil {
				return nil
			}
		}
	}
}
