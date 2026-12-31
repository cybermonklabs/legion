package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

const defaultHoldPollInterval = 2 * time.Second

const (
	defaultHoldWarnAfter = 2 * time.Minute
	defaultHoldWarnEvery = 5 * time.Minute
)

type positionReader interface {
	DispatchTarget(ctx context.Context) (intake.RecoveryBarrier, error)
	DispatchPosition(ctx context.Context, barrier intake.RecoveryBarrier) (intake.DispatchConsumerPosition, error)
}

func (w *workflowRuntime) pollHoldRelease(ctx context.Context) {
	w.pollHoldReleaseWith(ctx, w.consumers)
}

func (w *workflowRuntime) pollHoldReleaseWith(ctx context.Context, reader positionReader) {
	interval := w.holdPollInterval
	if interval <= 0 {
		interval = defaultHoldPollInterval
	}
	warnAfter, warnEvery := w.holdWarnAfter, w.holdWarnEvery
	if warnAfter <= 0 {
		warnAfter = defaultHoldWarnAfter
	}
	if warnEvery <= 0 {
		warnEvery = defaultHoldWarnEvery
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var last intake.DispatchConsumerPosition
	var lastHold uint64
	haveLast := false
	var heldSince, warnedAt time.Time
	wasHeld := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !w.admission.Held() {
			haveLast, heldSince, warnedAt = false, time.Time{}, time.Time{}
			if wasHeld {
				if err := w.promoteAfterHoldClears(ctx); err != nil {
					w.log.Warn("apply the post-release promote failed", "error", err)
					continue
				}
			}
			wasHeld = false
			continue
		}
		wasHeld = true
		if heldSince.IsZero() {
			heldSince = time.Now()
		}
		hold, target := w.admission.HoldBarrier()
		position, err := reader.DispatchPosition(ctx, target)
		if err != nil {
			w.log.Error("read Dispatch consumer position for a held release", "error", err)
			continue
		}
		if waiting := time.Since(heldSince); waiting >= warnAfter && time.Since(warnedAt) >= warnEvery {
			warnedAt = time.Now()
			w.log.Warn("admission: a hold has not released", "waiting", waiting.Round(time.Second),
				"target", target, "ack_floor", position.AckFloorStream, "covered_through", position.CoveredThrough)
		}
		if !target.ReadThrough(position.Source) {
			w.retargetHold(ctx, reader, hold, target)
			continue
		}
		if !position.Reached(target) {
			continue
		}
		position.HoldVersion = hold
		if haveLast && position == last && hold == lastHold {
			continue
		}
		eventID := fmt.Sprintf("dispatch-position:%s:%s:%d:%s:%d:%d:%t", w.dispatchProject, w.bootID, hold, target, position.AckFloorStream, position.CoveredThrough, position.Idle)
		if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, position, w.handlers...); err != nil {
			w.log.Warn("apply Dispatch consumer position failed", "error", err)
			continue
		}
		last, lastHold, haveLast = position, hold, true
	}
}

func (w *workflowRuntime) retargetHold(ctx context.Context, reader positionReader, hold uint64, target intake.RecoveryBarrier) {
	next, err := reader.DispatchTarget(ctx)
	if err != nil {
		w.log.Warn("admission: a hold has no Dispatch target of the consumer that runs, and none can be read yet", "target", target, "error", err)
		return
	}
	if w.admission.Retarget(hold, target, next) {
		w.log.Info("admission: a hold waits for a new Dispatch target, since its own is not of the consumer that runs", "target", target, "next", next)
	}
}

func (w *workflowRuntime) promoteAfterHoldClears(ctx context.Context) error {
	eventID := fmt.Sprintf("dispatch-position:%s:%s:closing:%d", w.dispatchProject, w.bootID, time.Now().UnixNano())
	_, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, intake.DispatchConsumerPosition{}, w.handlers...)
	return err
}
