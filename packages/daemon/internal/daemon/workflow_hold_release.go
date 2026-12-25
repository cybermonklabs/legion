package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const defaultHoldPollInterval = 2 * time.Second

const (
	defaultHoldWarnAfter = 2 * time.Minute
	defaultHoldWarnEvery = 5 * time.Minute
)

type positionReader interface {
	DispatchPosition(ctx context.Context) (intake.DispatchConsumerPosition, error)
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
	for first := true; ctx.Err() == nil; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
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
		position, err := reader.DispatchPosition(ctx)
		if err != nil {
			w.log.Error("read Dispatch consumer position for a held release", "error", err)
			continue
		}
		if waiting := time.Since(heldSince); waiting >= warnAfter && time.Since(warnedAt) >= warnEvery {
			warnedAt = time.Now()
			w.log.Warn("admission: a hold has not released", "waiting", waiting.Round(time.Second),
				"target", w.admission.Target(), "ack_floor", position.AckFloorStream)
		}
		hold, target := w.admission.Holds(), w.admission.Target()
		if !position.Reached(target) {
			if err := w.releaseCaughtUpKeys(ctx, position); err != nil {
				w.log.Warn("release caught-up Dispatch issues failed", "error", err)
			}
			continue
		}
		if haveLast && position == last && hold == lastHold {
			continue
		}
		eventID := fmt.Sprintf("dispatch-position:%s:%s:%d:%d:%d:%t", w.dispatchProject, w.bootID, hold, target, position.AckFloorStream, position.Idle)
		if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, position, w.handlers...); err != nil {
			w.log.Warn("apply Dispatch consumer position failed", "error", err)
			continue
		}
		last, lastHold, haveLast = position, hold, true
	}
}

func (w *workflowRuntime) releaseCaughtUpKeys(ctx context.Context, position intake.DispatchConsumerPosition) error {
	if w.consumers == nil || w.dispatch == nil {
		return nil
	}
	var target int64
	var candidates map[string]intake.DispatchHold
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		target, candidates, err = w.admission.HoldCandidates(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	if len(candidates) == 0 {
		return nil
	}
	grantor, ok := w.dispatch.(interface {
		ConfirmAdmissionAt(context.Context, string, int64) (bool, error)
	})
	if !ok {
		return fmt.Errorf("the Dispatch client cannot confirm an admission grant")
	}
	confirmed, err := w.consumers.CheckDispatchHolds(ctx, position.AckFloorStream, target, candidates, w.dispatch.EventsPage, w.dispatch.IssueRow, grantor.ConfirmAdmissionAt)
	if err != nil {
		w.log.Debug("could not confirm admission for every held Dispatch issue", "error", err)
	}
	if len(confirmed.Keys) == 0 {
		return nil
	}
	position.HoldProof = &confirmed
	eventID := fmt.Sprintf("dispatch-position:%s:%s:caught-up:%d", w.dispatchProject, w.bootID, time.Now().UnixNano())
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", eventID, position, w.handlers...)
	return err
}

func (w *workflowRuntime) promoteAfterHoldClears(ctx context.Context) error {
	eventID := fmt.Sprintf("dispatch-position:%s:%s:closing:%d", w.dispatchProject, w.bootID, time.Now().UnixNano())
	_, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, intake.DispatchConsumerPosition{}, w.handlers...)
	return err
}
