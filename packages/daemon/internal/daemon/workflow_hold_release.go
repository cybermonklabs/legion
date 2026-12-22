package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// defaultHoldPollInterval is pollHoldRelease's production ticker period.
const defaultHoldPollInterval = 2 * time.Second

// defaultHoldWarnAfter and defaultHoldWarnEvery bound the watchdog log a hold that has not
// released gets: a Dispatch event whose transaction always fails (an unmet precondition, a
// programming bug) holds the ack floor below it until the intake gives the event up, no sooner
// than an hour after its first failure (intake's giveUpDue), and nothing else says why a labeled
// root waits that long.
const (
	defaultHoldWarnAfter = 2 * time.Minute
	defaultHoldWarnEvery = 5 * time.Minute
)

// positionReader is pollHoldRelease's only dependency on the Dispatch consumer: reading its
// current position. A test substitutes one that fails on demand to prove the poll logs and
// retries rather than silently ending the hold.
type positionReader interface {
	DispatchPosition(ctx context.Context) (intake.DispatchConsumerPosition, error)
}

// pollHoldRelease is the boot-owned release: while
// admission holds anything back, it re-reads the Dispatch consumer's own position on a ticker and
// applies each changed reading as a synthetic fact, independent of any message delivery. A quiet
// stream after its last backlog message delivers nothing further to trigger a release the old
// per-delivery hook depended on, and Ack() does not wait for the server: a position read taken
// immediately after a delivery's own ack can still see the previous one. This ticker is what
// eventually observes the ack once JetStream has applied it, bounded by its own period, and what
// closes a hold nothing will ever redeliver — the recreated-consumer and outbox-lag cases alike.
// A failed read or a failed apply is logged and retried on the next tick — last only adopts a
// position once ApplyFact for it has actually committed, so an unchanged reading after either
// kind of failure is retried rather than skipped as already seen; the hold never ends on the
// strength of an error.
// The event id folds in the project and this boot (bootID): processed_events is one table
// shared by every project's daemon, and a stream a later boot recreates would otherwise repeat an
// earlier boot's (ack floor, idle) pairs and have its own release swallowed as a duplicate of one
// that ran under the old boot. It folds in the hold too, admission's count of its holds and the
// target the hold waits for: a repository's recovery can hold again in the same boot (the boot's
// hold is not the only one), and its release can read the same (ack floor, idle) as an earlier
// hold's, which would otherwise be applied as that earlier release's duplicate, or skipped as
// the reading last applied, and the hold never released.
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
				// The hold just cleared: a record a held key's own recording put down between an
				// earlier release's commit and its commit hook (which cleared pending) may still be
				// sitting in the waiting line, held back by that same release's own promote, which
				// ran before pending was actually cleared. One more pass, now that pending is
				// provably empty, promotes it without waiting on an unrelated fact to notice. A
				// fresh, never-reused event id (a closing pass never repeats a boot's own position
				// reading) keeps ApplyFact from treating it as the duplicate of whatever position
				// last released the hold. A failure is retried on the poll's own schedule, same as
				// a failed position apply: wasHeld only clears once the pass actually succeeds.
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
		// This never releases on the strength of the timer — only a Reached position does that,
		// through the ApplyFact below — so a stuck hold stays stuck, but an operator now sees why:
		// the target it is waiting for and its current ack floor. Not the stream sequence stuck
		// behind that floor: the notification stream also carries GitHub subjects interleaved with
		// Dispatch's, so ack_floor+1 can name a message that has nothing to do with this hold.
		if waiting := time.Since(heldSince); waiting >= warnAfter && time.Since(warnedAt) >= warnEvery {
			warnedAt = time.Now()
			w.log.Warn("admission: a hold has not released", "waiting", waiting.Round(time.Second),
				"target", w.admission.Target(), "ack_floor", position.AckFloorStream)
		}
		hold, target := w.admission.Holds(), w.admission.Target()
		// A position short of the target releases nothing, yet admission's release runs a whole pass
		// on it (admit.operation.release). The ack floor moves at almost every tick while a backlog drains,
		// so applying each such reading would run one pass after another for the whole hold and
		// starve the consumer the hold waits for. Only a reached position is applied; the passes the
		// line owes meanwhile run as every other fact's do.
		if !position.Reached(target) {
			continue
		}
		if haveLast && position == last && hold == lastHold {
			continue
		}
		eventID := fmt.Sprintf("dispatch-position:%s:%s:%d:%d:%d:%t:%d:%d", w.dispatchProject, w.bootID, hold, target, position.AckFloorStream, position.Idle, position.Epoch, position.Generation)
		if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, position, w.handlers...); err != nil {
			w.log.Warn("apply Dispatch consumer position failed", "error", err)
			continue
		}
		last, lastHold, haveLast = position, hold, true
	}
}

// promoteAfterHoldClears applies one synthetic DispatchConsumerPosition fact, its event id never
// reused, once nothing is held: Admission.Apply routes any DispatchConsumerPosition straight to
// release, which — with pending now provably empty — promotes exactly as a normal promote() would,
// picking up any candidate a held key's own recording left waiting behind it. The position's
// own values do not matter here: caughtUp is false whenever pending is empty, so release only
// reaches its own promoteHolds call, never re-applies a summary.
func (w *workflowRuntime) promoteAfterHoldClears(ctx context.Context) error {
	eventID := fmt.Sprintf("dispatch-position:%s:%s:closing:%d", w.dispatchProject, w.bootID, time.Now().UnixNano())
	_, err := intake.ApplyFact(ctx, w.pool, "dispatch", eventID, intake.DispatchConsumerPosition{}, w.handlers...)
	return err
}
