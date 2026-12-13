package intake

import (
	"context"
	"encoding/json"
	"errors"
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
// it is longer (boundUnreadableRun). The search reads no further than searchMargin ids past the
// newest Dispatch event the stream holds past the gap (newestPastGap, which reads it on from where
// progress got), and a read of that event that fails fails the pass with its error. A log no read
// of which past `after` answers, that far, is down as far as the repair can tell, however reads
// below `after` answer (its first event's, say), and keeps the gap. A run only an empty page ends
// past that newest event keeps it too: an honest log ends there only for events the outbox has not
// published yet, which it waits for, and a wrong empty answer would otherwise make the outage a
// run. So does a run boundUnreadableRun gives up no part of. Each is a heldGapError, which answers
// the first read's error.
func (c *Consumers) readLogPage(ctx context.Context, scope repairScope, progress *repairProgress, after, until int64) ([]json.RawMessage, bool, error) {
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
	newest, err := c.newestPastGap(ctx, scope.epoch, progress)
	if err != nil {
		return nil, false, fmt.Errorf("%w; and the run's end cannot be judged: %w", failed, err)
	}
	through, pastEnd, found := c.unreadableThrough(ctx, after, newest)
	if !found {
		return nil, false, heldGapError{held: record.IntakeGapHeldLogDown,
			cause: fmt.Errorf("%w; no read of the log past that event answers, so the log is taken as down", failed)}
	}
	if pastEnd && newest > 0 && through > newest {
		return nil, false, heldGapError{held: record.IntakeGapHeldPastNewest,
			cause: fmt.Errorf("%w; the events whose reads fail run through event %d, past event %d, the newest Dispatch event the stream holds past the gap, and only an empty page marks their end: waiting for the outbox to publish an event past them",
				failed, through, newest)}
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

// searchMargin is how far past the newest Dispatch event the stream holds past the gap, or past
// the read's start when that is further, the search for a run's end reads: 2^20 ids, past which an
// honest log answers with events or an empty page, since no run of the log's last events the outbox
// has not published yet is that long.
const searchMargin = int64(1) << 20

// unreadableThrough finds the last event of the run after `after` that no read answers: the least
// id above `after` for which a read of the one event after it answers. A read of the one event
// after an id answers the first event above it, so every read after an id below that one fails,
// and every event above `after` through it is one whose read fails. It first reads past every
// event, after an id it draws above pastEveryEvent each time, so no one cached answer stands in for
// it: a log that fails that read is down, and answers false at the cost of that one read.
// Otherwise it searches up from `after`, doubling and then halving, up to searchMargin past newest,
// the newest Dispatch event the stream holds past the gap, or past `after` when that is further: a
// log no read of which answers that far is down too. It answers too whether the read that marks the
// run's end answered an empty page (pastEnd): a read past the log's end, where the run may end at
// ids the log never held, which readLogPage believes only up to newest. An empty answer while
// doubling does not show that the run's end is one: a read below it can still answer an event, so it
// halves down to the exact end either way.
func (c *Consumers) unreadableThrough(ctx context.Context, after, newest int64) (through int64, pastEnd, found bool) {
	reads := func(id int64) (answered, empty bool) {
		page, err := c.spec.ReadDispatchLog(ctx, id, 1)
		return err == nil, len(page) == 0
	}
	if answered, _ := reads(pastEveryEvent + rand.Int64N(pastEveryEvent)); !answered {
		return 0, false, false
	}
	bound := min(max(newest, after)+searchMargin, pastEveryEvent)
	below, above := after, after+1
	answered, empty := reads(above)
	for !answered {
		if ctx.Err() != nil || above >= bound {
			return 0, false, false
		}
		step := above - after
		below = above
		if step >= bound-above {
			above = bound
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

// newestPastGap is the largest Dispatch event id among the messages the stream holds past epoch's
// gap, of every project (0 for none). Dispatch publishes out of id order, so the last message's id
// can be below an earlier one's; the largest is the log's newest event the stream is known to hold,
// which the log therefore holds. Dispatch publishes two events out of their id order only within
// dispatchReorderWindow of each other, the repair's own assumption. So take the last message past
// the gap that names an event. Every message stored after it names none; a message stored before
// it whose event is larger came first although later in id order, so out of order, and was stored
// at most a window earlier. The largest therefore lies among the messages stored from one window
// before that message, and the read reads only those, from where dispatchStoredFrom finds they
// start through the stream's last: a window of messages whatever the gap's age and however often a
// restart forgets the progress. Dispatch also publishes messages that name no event, its
// announcements of a fleet start (startup.Subject); for each that ends the stream, the read finds
// the message before it (dispatchBefore), about log2 of the messages past the gap in reads. A
// later call reads only the messages stored since the last (progress.newestSeq), the largest
// before them being the one it found. It is read only when a run is measured (readLogPage). A read
// that fails is an error, never none: none would turn off the check of a run's end against it.
func (c *Consumers) newestPastGap(ctx context.Context, epoch record.IntakeEpoch, progress *repairProgress) (int64, error) {
	newest, err := c.readNewestPastGap(ctx, epoch, progress)
	if err != nil {
		return 0, fmt.Errorf("read the Dispatch messages the stream holds past the gap: %w", err)
	}
	return newest, nil
}

func (c *Consumers) readNewestPastGap(ctx context.Context, epoch record.IntakeEpoch, progress *repairProgress) (int64, error) {
	last, err := c.stream.GetLastMsgForSubject(ctx, dispatchSubjects)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return progress.newest, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the stream's last Dispatch message: %w", err)
	}
	from := max(progress.newestSeq+1, epoch.StartSeq)
	if last.Sequence < from {
		return progress.newest, nil
	}
	named := last
	for {
		if _, ok := dispatchEnvelopeEventID(named.Data); ok {
			break
		}
		before, err := c.dispatchBefore(ctx, from, named.Sequence)
		if err != nil {
			return 0, err
		}
		if before == nil {
			// No message from `from` on names an event, so none raises newest.
			progress.newestSeq = last.Sequence
			return progress.newest, nil
		}
		named = before
	}
	first, err := c.dispatchStoredFrom(ctx, named.Time.Add(-dispatchReorderWindow), from, last.Sequence)
	if err != nil {
		return 0, err
	}
	if err := c.readDispatchIDs(ctx, first, last.Sequence, progress); err != nil {
		return 0, err
	}
	progress.newestSeq = last.Sequence
	return progress.newest, nil
}

// dispatchSubjects is the subject filter of every Dispatch message the stream holds.
const dispatchSubjects = "notifications.dispatch.>"

// nextDispatchMessage is the first Dispatch message the stream holds at or after stream sequence
// seq, through `through`; nil for none. Asking by subject passes over the sequences of other
// messages and of messages the stream no longer holds.
func (c *Consumers) nextDispatchMessage(ctx context.Context, seq, through uint64) (*jetstream.RawStreamMsg, error) {
	message, err := c.stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(dispatchSubjects))
	if errors.Is(err, jetstream.ErrMsgNotFound) || (err == nil && message.Sequence > through) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch message at or after stream sequence %d: %w", seq, err)
	}
	return message, nil
}

// dispatchStoredFrom is the first Dispatch message the stream holds from stream sequence from
// through `through` that it stored at or after at; nil for none. It reads the first from `from`,
// and when that one is older, halves the sequences between it and `through`: the stream's stored
// times rise with its sequence, as NATS's own lookup of a consumer's start time takes them to. So it
// costs a read and about log2 of the sequences more.
func (c *Consumers) dispatchStoredFrom(ctx context.Context, at time.Time, from, through uint64) (*jetstream.RawStreamMsg, error) {
	first, err := c.nextDispatchMessage(ctx, from, through)
	if err != nil || first == nil || !first.Time.Before(at) {
		return first, err
	}
	// Every message below low is stored before at; the first message at or after high is not, or
	// there is none through `through` (found).
	low, high := first.Sequence+1, through+1
	var found *jetstream.RawStreamMsg
	for low < high {
		mid := low + (high-low)/2
		message, err := c.nextDispatchMessage(ctx, mid, through)
		if err != nil {
			return nil, err
		}
		if message == nil || !message.Time.Before(at) {
			high, found = mid, message
		} else {
			low = message.Sequence + 1
		}
	}
	return found, nil
}

// dispatchBefore is the last Dispatch message the stream holds from stream sequence from up to, not
// at, seq; nil for none. It halves the sequences between: about log2 of them in reads.
func (c *Consumers) dispatchBefore(ctx context.Context, from, seq uint64) (*jetstream.RawStreamMsg, error) {
	// found is a Dispatch message below low, and the stream holds none from high up to seq.
	low, high := from, seq
	var found *jetstream.RawStreamMsg
	for low < high {
		mid := low + (high-low)/2
		message, err := c.nextDispatchMessage(ctx, mid, seq-1)
		if err != nil {
			return nil, err
		}
		if message == nil {
			high = mid
		} else {
			low, found = message.Sequence+1, message
		}
	}
	return found, nil
}

// readDispatchIDs reads the Dispatch messages from first through `through` and raises
// progress.newest to the largest event id among them.
func (c *Consumers) readDispatchIDs(ctx context.Context, first *jetstream.RawStreamMsg, through uint64, progress *repairProgress) error {
	for message := first; message != nil && message.Sequence <= through; {
		if id, ok := dispatchEnvelopeEventID(message.Data); ok {
			progress.newest = max(progress.newest, id)
		}
		if message.Sequence == through {
			return nil
		}
		var err error
		if message, err = c.nextDispatchMessage(ctx, message.Sequence+1, through); err != nil {
			return err
		}
	}
	return nil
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
