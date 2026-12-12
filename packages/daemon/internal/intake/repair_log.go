package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// readLogPage reads the page of Dispatch's global log after `after`, through until at most (0 for
// no bound), and answers whether it is the log's last (fewer events than the read asked for). A
// read that fails is made again for half as many events, down to one, so the events before one
// whose read fails are still read; when the read of the one event after `after` fails,
// unreadableThrough finds where the run of events that cannot be read ends, at a read past it that
// answers, and the run, cut at until, is answered as an unreadableRunError, a page at a time when
// it is longer (boundUnreadableRun). A log no read of which past `after` answers is down as far as
// the repair can tell, however reads below `after` answer (its first event's, say), and keeps the
// gap. So is one whose only answer past `after` is an empty page after an id past the newest
// Dispatch event the stream holds: the log holds that event, so a log that answers no read of it
// and then that nothing follows a later id is not one the repair believes, and one wrong answer
// past every event would otherwise make the whole outage a run. A run boundUnreadableRun gives up
// no part of keeps the gap too. Each is a heldGapError, which answers the first read's error.
func (c *Consumers) readLogPage(ctx context.Context, scope repairScope, after, until int64) ([]json.RawMessage, bool, error) {
	var failed error
	first := repairPage
	if until != 0 {
		first = int(min(int64(repairPage), until-after))
	}
	for limit := first; limit >= 1; limit /= 2 {
		page, err := c.spec.ReadDispatchLog(ctx, after, limit)
		if err == nil {
			return page, len(page) < limit, nil
		}
		if failed == nil {
			failed = fmt.Errorf("read Dispatch's global log after event %d: %w", after, err)
		}
		if ctx.Err() != nil {
			return nil, false, failed
		}
	}
	through, pastEnd, found := c.unreadableThrough(ctx, after)
	if !found {
		return nil, false, heldGapError{held: record.IntakeGapHeldLogDown,
			cause: fmt.Errorf("%w; no read of the log past that event answers, so the log is taken as down", failed)}
	}
	if pastEnd && scope.newest > 0 && through > scope.newest {
		return nil, false, heldGapError{held: record.IntakeGapHeldLogDown,
			cause: fmt.Errorf("%w; no read of the log past that event returns an event, and its one answer, that no event follows event %d, comes past event %d, the newest Dispatch event the stream holds, so the log is taken as down",
				failed, through, scope.newest)}
	}
	if until != 0 {
		through = min(through, until)
	}
	bounded, given := boundUnreadableRun(after, through, scope.gapEnd, pastEnd)
	if !given {
		held, bound := record.IntakeGapHeldNoGapEnd, "the stream holds no Dispatch event past the gap"
		if scope.gapEnd != 0 {
			held, bound = record.IntakeGapHeldPastGapEnd, fmt.Sprintf("event %d is the first event the stream holds past the gap", scope.gapEnd)
		}
		return nil, false, heldGapError{held: held, cause: fmt.Errorf("%w; the events whose reads fail run through event %d, more than a page, which only an empty page past the log's end marks, and no part of them that starts past the gap's end is given up: %s",
			failed, through, bound)}
	}
	return nil, false, unreadableRunError{run: unreadableRun{after: after, through: bounded}, cause: failed}
}

// boundUnreadableRun is how much of the run after `after` through `through`, which unreadableThrough
// measured, a record takes, and whether any of it is given up. A run longer than a page is given up
// a page at a time, since a replay reads its run in one read and Dispatch serves at most a page
// (replayUnreadableRun). A run a read past it answered with an event is real, and its parts are
// given up wherever they start. One only an empty page past it marks (pastEnd), a read past the
// log's end, may run on through ids the log never held, so none of it that starts past gapEnd, the
// first Dispatch event the stream holds after the gap (0 for none), is given up: past it the repair
// reads only for an event Dispatch published late, and gives up no page of ids it cannot show
// exist.
func boundUnreadableRun(after, through, gapEnd int64, pastEnd bool) (int64, bool) {
	switch {
	case through-after <= repairPage:
		return through, true
	case pastEnd && after >= gapEnd:
		return 0, false
	}
	return after + repairPage, true
}

// heldGapError is a failed pass of a Dispatch repair in one of the cases that keep its gap with no
// bound (record.IntakeGapHeld), which the state shows (noteRepairError).
type heldGapError struct {
	held  record.IntakeGapHeld
	cause error
}

func (e heldGapError) Error() string { return e.cause.Error() }
func (e heldGapError) Unwrap() error { return e.cause }

// pastEveryEvent is an id no Dispatch event reaches. A read after it, or after any id above it, is
// past the log's end, which a log that is up answers with an empty page: Dispatch answered [] after
// 2^62 and after 2^63-2, each in under 0.3 s, when this was measured on 2026-12-12.
const pastEveryEvent = int64(1) << 62

// unreadableThrough finds the last event of the run after `after` that no read answers: the least
// id above `after` for which a read of the one event after it answers. A read of the one event
// after an id answers the first event above it, so every read after an id below that one fails,
// and every event above `after` through it is one whose read fails. It first reads past every
// event, after an id it draws above pastEveryEvent each time, so no one cached answer stands in for
// it: a log that fails that read is down, and answers false at the cost of that one read.
// Otherwise it searches up from `after`, doubling and then halving, up to pastEveryEvent at most,
// and answers too whether the read that marks the run's end answered an empty page (pastEnd): a
// read past the log's end, where the run may end at ids the log never held, which readLogPage
// believes only up to the newest Dispatch event the stream holds. An empty answer while doubling
// does not show that the run's end is one: a read below it can still answer an event, so it halves
// down to the exact end either way.
func (c *Consumers) unreadableThrough(ctx context.Context, after int64) (through int64, pastEnd, found bool) {
	reads := func(id int64) (answered, empty bool) {
		page, err := c.spec.ReadDispatchLog(ctx, id, 1)
		return err == nil, len(page) == 0
	}
	if answered, _ := reads(pastEveryEvent + rand.Int64N(pastEveryEvent)); !answered {
		return 0, false, false
	}
	below, above := after, after+1
	answered, empty := reads(above)
	for !answered {
		if ctx.Err() != nil || above >= pastEveryEvent {
			return 0, false, false
		}
		step := above - after
		below = above
		if step >= pastEveryEvent-above {
			above = pastEveryEvent
		} else {
			above += step
		}
		answered, empty = reads(above)
	}
	for below+1 < above {
		mid := below + (above-below)/2
		if answered, midEmpty := reads(mid); answered {
			above, empty = mid, midEmpty
		} else {
			below = mid
		}
	}
	return above, empty, true
}

// gapEndID is the Dispatch event id of the first message the stream holds past the gap that names
// one, from first on, passing over a message that names none (the live path gives it up as
// undecodable); 0 is a stream that holds none.
func (c *Consumers) gapEndID(ctx context.Context, filters []string, first *jetstream.RawStreamMsg) (int64, error) {
	for first != nil {
		if id, ok := dispatchEnvelopeEventID(first.Data); ok {
			return id, nil
		}
		var err error
		if first, err = c.firstStoredAfter(ctx, filters, first.Sequence); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

// unreadableRun is a run of events of Dispatch's global log no read of which answers while the
// log's other reads do: those after `after` through `through`.
type unreadableRun struct{ after, through int64 }

// subject names the run's events as its record's subject: dispatch-log:<id> for one event,
// dispatch-log:<first>-<last> for more, the ids those of the run's bounds; the log may hold no
// event at some ids between them.
func (run unreadableRun) subject() string {
	if run.through == run.after+1 {
		return fmt.Sprintf("dispatch-log:%d", run.through)
	}
	return fmt.Sprintf("dispatch-log:%d-%d", run.after+1, run.through)
}

// unreadableRunError is a run of events whose reads fail (readLogPage). The repair notes it on its
// record, tries it again as a failing event is tried, and gives it up at that bound
// (noteUnreadableRun).
type unreadableRunError struct {
	run   unreadableRun
	cause error
}

func (e unreadableRunError) Error() string {
	return fmt.Sprintf("Dispatch's global log answers no read of its events after event %d through event %d: %v", e.run.after, e.run.through, e.cause)
}

func (e unreadableRunError) Unwrap() error { return e.cause }

// unreadAt is the creation time a record of a run no read of which answered carries: its events
// were never read, so their own are not known, and this one names its record.
var unreadAt = time.Unix(0, 0).UTC()

// unreadableRunMessage is the repair record of run: its stream sequence is the run's last event,
// and its payload names where the run starts ({"unreadable_after": <id>}), which a replay reads
// the run again from (unreadableRunOf, GiveUps.replayUnreadableRun).
func unreadableRunMessage(project, consumer string, run unreadableRun) record.IntakeMessage {
	return record.IntakeMessage{Project: project, Consumer: consumer, Origin: record.IntakeOriginRepair,
		Subject: run.subject(), StreamSeq: uint64(run.through), StoredAt: unreadAt,
		Payload: fmt.Appendf(nil, `{"unreadable_after":%d}`, run.after), EventSource: "dispatch", EventID: DispatchEventID(run.through)}
}

// unreadableRunOf is the run a repair record's payload names (unreadableRunMessage), through its
// stream sequence; false for a record of one event the repair read.
func unreadableRunOf(given record.IntakeFailure) (unreadableRun, bool) {
	var marker struct {
		After *int64 `json:"unreadable_after"`
	}
	if json.Unmarshal(given.Payload, &marker) != nil || marker.After == nil {
		return unreadableRun{}, false
	}
	return unreadableRun{after: *marker.After, through: int64(given.StreamSeq)}, true
}

// noteUnreadableRun notes a try of the run unreadable names on its record, which counts the tries,
// as a failing repaired event's record does (repairDispatchEvent), so a restart keeps them, and
// gives the run up at the bound a failed message is given up at (noteRepairFailure). It answers
// whether the run is given up, now or by an earlier try: the repair then goes on past it, and a
// replay reads it again.
func (c *Consumers) noteUnreadableRun(ctx context.Context, epoch record.IntakeEpoch, unreadable unreadableRunError) (bool, error) {
	attempt, givenUp, err := repairAttempt(ctx, c.pool, c.spec.Project, epoch.Consumer, uint64(unreadable.run.through), unreadAt)
	if err != nil {
		return false, err
	}
	if givenUp {
		return true, nil
	}
	gaveUp, err := noteRepairFailure(ctx, c.pool, c.spec, unreadableRunMessage(c.spec.Project, epoch.Consumer, unreadable.run), attempt, unreadable)
	if err != nil {
		return false, err
	}
	if gaveUp {
		c.spec.Logger.Error("intake: coverage repair gave up a run of Dispatch's global log that cannot be read; the repair goes on past it",
			"consumer", epoch.Consumer, "epoch", epoch.Epoch, "after", unreadable.run.after, "through", unreadable.run.through, "attempts", attempt, "error", unreadable)
	}
	return gaveUp, nil
}

// closeCoveredRuns closes every open record of a run of consumer's that ends after from and at or
// below through, the range a page read just read: the run's last event read, so the record counts
// the tries of a run that is no longer there. A given-up record stays: a replay of it is what reads
// its events again. It runs where a page is read alone: a pass notes a run and reads on past it
// (repairRange), so a close below a new run's start, where it ran before, would close the record
// of a run of the same pass that is still being tried.
func (c *Consumers) closeCoveredRuns(ctx context.Context, consumer string, from, through int64) error {
	if through <= from {
		return nil
	}
	var closed int64
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), c.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		closed, err = record.NewStore().ClearOpenIntakeRuns(ctx, tx, c.spec.Project, consumer, uint64(from), uint64(through), unreadAt)
		return err
	}); err != nil {
		return err
	}
	if closed != 0 {
		c.spec.Logger.Info("intake: the records of coverage-repair runs read again are closed", "consumer", consumer, "through", through, "records", closed)
	}
	return nil
}
