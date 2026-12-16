package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// firstControllerTick is how soon after the runtime starts it applies its first ControllerTick:
// a daemon restarted more often than the interval would otherwise never tick at all. A runtime's
// controllerFirstWake, set only by a test, replaces it.
const firstControllerTick = time.Minute

// tickController applies a ControllerTick fact once shortly after the runtime starts
// (firstControllerTick, or the interval when that is shorter) and then every controllerWake, so
// admission wakes the controller even when no event arrives: the last tree finishing, a tree
// waiting on a refused root claim, or a quiet day would otherwise leave the controller idle and the
// daily report unposted until the next wake. Each tick's event id is its
// own (the project, this boot, and the tick's time), since processed_events is shared by every
// project's daemon. A failed apply is logged, and the next tick tries again. A test's
// controllerTicks, when set, is the one source of ticks.
func (w *workflowRuntime) tickController(ctx context.Context) {
	if w.controllerTicks != nil {
		for {
			select {
			case <-ctx.Done():
				return
			case at := <-w.controllerTicks:
				w.applyControllerTick(ctx, at)
			}
		}
	}
	interval := w.controllerWake
	if interval <= 0 {
		interval = time.Hour
	}
	delay := firstControllerTick
	if w.controllerFirstWake > 0 {
		delay = w.controllerFirstWake
	}
	first := time.NewTimer(min(delay, interval))
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case at := <-first.C:
		w.applyControllerTick(ctx, at)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-ticker.C:
			w.applyControllerTick(ctx, at)
		}
	}
}

// entrySweepInterval is how often the daemon converges the phase entries with no fact of its
// project arriving (tickEntrySweep). The difference a sweep closes is a role waiting for work
// its record already names, so a minute is short enough that no worker waits long for it, and
// each run is one admission read of the project's issues, slots and line facts, which every pass
// already makes (the pass rule on admit's Admission.Apply).
const entrySweepInterval = time.Minute

// entrySweepPeriod is the period tickEntrySweep runs at: override, the runtime's own entrySweep
// that a test shortens, where one is set, and entrySweepInterval where none is, which is what
// the shipped binary runs. It is a function of its own so a test reads the period a daemon with
// no override sweeps at, and not the constant alone.
func entrySweepPeriod(override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	return entrySweepInterval
}

// tickEntrySweep applies an intake.EntrySweep fact every entrySweepPeriod (entrySweepInterval,
// or the runtime's own entrySweep, which a test shortens), so a role behind the entry its phases
// row names is sent that entry's work, and the controller is woken for a stalled root architect,
// even where nothing else happens in the project: an admission pass runs on the facts the pass
// rule names (admit's Admission.Apply), and a quiet project raises none. Each run's event id is
// its own — the word, the project, this boot and the run's time — since processed_events is
// shared by every project's daemon. A failed apply is logged, and the next run tries again, as
// applyControllerTick does.
//
// The same tick queues the reconcile of each tree's news of its approved design that
// record.OwedNews owes and no queued row will reconcile (queueOwedDesignNews): the backstop for
// news no fact queued a row for, which queues nothing while the project is paused, as the gate of
// the entry sweep's fact answers no then. A failed pass is logged, and the next tick tries again.
//
// The same tick sweeps the workflow core (sweepCore), so each deadline and obligation point that
// falls due while the daemon runs fires within a period of it: entrySweepInterval's minute is
// within the smallest work limit of the composed step (coredaemon.DefaultLimits, the deliver
// limit's two minutes). A failed sweep is logged, and the next tick sweeps again.
func (w *workflowRuntime) tickEntrySweep(ctx context.Context) {
	ticker := time.NewTicker(entrySweepPeriod(w.entrySweep))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-ticker.C:
			w.applyEntrySweep(ctx, at)
			if err := w.queueOwedDesignNews(ctx); err != nil {
				w.log.Warn("queue the reconcile of the news each tree is owed failed", "error", err)
			}
			w.sweepCore(ctx)
		}
	}
}

// applyEntrySweep applies one sweep, when one is owed. The fact itself reads nothing before it:
// every handler decides inside the fact's own transaction, and what the sweep judges is the
// daemon's own record. What runs before it is the gate — the very selections the sweep's pass
// acts on, asked as the one question this package has of them (admit's OwesEntryWork), in a
// read-only transaction of its own and outside the fact lock: whether any role of this project is
// owed the work of the entry its phases row names (the selection admit's resumeSlottedWorkers
// sends the work of), or, where none is, whether an arm of the stall reading holds for a slotted
// root's architect that no wake has told the controller yet (the wakes that pass sends after its
// sends). So a stall alone runs a sweep within a period of the arm holding, in a project where no
// other fact arrives, and once its wake is told the gate is shut again. The fact takes the one
// lock every fact takes and writes a row of processed_events. The gate asks admission whether
// work is due and workflow whether a technical review's merge-state wait expired.
// A read that fails is logged. The next run asks again.
func (w *workflowRuntime) applyEntrySweep(ctx context.Context, at time.Time) {
	owed, err := w.owesEntryWork(ctx)
	if err != nil {
		w.log.Warn("read whether any role is owed the work of its phase entry failed", "error", err)
		return
	}
	if !owed {
		return
	}
	eventID := fmt.Sprintf("entry-sweep:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	if _, err := intake.ApplyFact(ctx, w.pool, "entry-sweep", eventID, intake.EntrySweep{}, w.handlers...); err != nil {
		w.log.Warn("apply the entry sweep failed", "error", err)
	}
}

// owesEntryWork reads both reasons for applying the sweep in one read-only transaction.
func (w *workflowRuntime) owesEntryWork(ctx context.Context) (bool, error) {
	var owed bool
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		owed, err = w.admission.OwesEntryWork(ctx, tx)
		if err != nil || owed {
			return err
		}
		owed, err = workflow.HasDeferredReviewDue(ctx, tx, w.records, w.dispatchProject, time.Now().UTC())
		return err
	})
	return owed, err
}
