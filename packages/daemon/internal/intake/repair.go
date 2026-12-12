package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	// repairPage is the most events one read of Dispatch's global log answers.
	repairPage = 1000
	// dispatchReorderWindow is how far apart in time two events of different owners can be
	// published out of their id order. Dispatch's outbox keeps the order of one owner's events
	// (an issue's, a document's or a project's) and publishes owners side by side: an owner whose
	// send failed is retried with a back-off that grows to five minutes, so its events reach the
	// stream after later events of other owners, and after a consumer created in between. A
	// Dispatch repair therefore reads the global log from events created this long before its
	// checkpoint's message, or before the consumer's chain start if later, to events created this
	// long after the first message the stream still holds, and processed_events drops what applied
	// already. So a repair may apply an event created up to this long before the consumer existed,
	// which the boot's listing had covered, and an event held back longer than this is beyond it.
	dispatchReorderWindow = time.Hour
)

// dispatchEventKind is how an event of Dispatch's is decoded and marked: an issue event of the
// daemon's project, a project update, or an issue event of another project, which matters only as a
// rank cue (decodeForeignIssueEvent).
type dispatchEventKind int

const (
	issueKind dispatchEventKind = iota
	projectKind
	foreignKind
)

// storedDispatchFact decodes event, as Dispatch stores it, of key (an issue key, or the project of
// a project update), with the decoder of its kind, and gives it the mark a live delivery of it
// takes: its Dispatch event id, in the daemon's rank namespace for a rank cue (rankEventID). A
// stored event that does not decode is an error, whatever its kind.
func storedDispatchFact(spec ConsumerSpec, kind dispatchEventKind, key string, event json.RawMessage) (decodedMessage, error) {
	var stored dispatchDecoded
	var err error
	switch kind {
	case projectKind:
		stored, err = decodeProjectUpdate(projectUpdatedSubject(key), event)
	case foreignKind:
		stored, err = decodeForeignIssueEvent(key, event, spec.RankWatch)
	default:
		stored, err = decodeDispatchIssueEvent(key, spec.Project, event)
	}
	if err != nil {
		return decodedMessage{}, err
	}
	return decodedMessage{Source: "dispatch", EventID: dispatchMark(spec, kind, stored.id), EnvelopeID: DispatchEventID(stored.id),
		Fact: stored.fact, Unread: stored.unread}, nil
}

// dispatchMark is the processed_events id under which an event of kind, Dispatch's event id, is
// marked applied.
func dispatchMark(spec ConsumerSpec, kind dispatchEventKind, id int64) string {
	if kind == issueKind {
		return DispatchEventID(id)
	}
	return rankEventID(spec.Project, DispatchEventID(id))
}

// repairEvent is the part of an event of Dispatch's global log a repair routes it by. Seq is the
// event's sequence in its owner's log (an issue's, for an issue event).
type repairEvent struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue_key"`
	Project   string    `json:"project"`
	Seq       int64     `json:"seq"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
}

// kind is how event is decoded, and of which key (repairEvent).
func (e repairEvent) kind(project string) (dispatchEventKind, string) {
	switch {
	case e.Type == "project.updated":
		return projectKind, e.Project
	case projectIssueKey(e.Issue, project):
		return issueKind, e.Issue
	default:
		return foreignKind, e.Issue
	}
}

// heardBy says whether a durable filtering on filters heard event.
func (e repairEvent) heardBy(filters []string) bool {
	if e.Type == "project.updated" {
		return slices.Contains(filters, projectUpdatedSubject(e.Project))
	}
	return e.Issue != "" && slices.Contains(filters, "notifications.dispatch.issue.>")
}

// cursorlessGapError is a Dispatch gap whose epoch knows no Dispatch event cursor: no range of the
// global log is known to cover what was lost. Only the boot's listing and catch-up cover it
// (ResolveCursorlessDispatchGapsAfterBoot), so Run stops on it and the daemon's restart runs them.
type cursorlessGapError struct {
	consumer string
	gap      record.IntakeGap
}

func (e cursorlessGapError) Error() string {
	return fmt.Sprintf("the Dispatch consumer %s lost stream range %d-%d (%s) with no Dispatch event cursor: no range of Dispatch's global log is known to cover it, so intake stops for the daemon's restart, whose boot listing and catch-up cover it",
		e.consumer, e.gap.From, e.gap.To, e.gap.Reason)
}

// repairLoop repairs d's unresolved gaps, oldest first, and opens d's gate once none is left. A
// repair that fails is tried again after the delay a failed message waits (retryDelay), which
// grows to NakDelayCap, and its error is kept on the gap for the state (noteRepairError). A
// Dispatch gap is never given up: until Dispatch's log answers, the events it lost cannot be
// applied before the ones after them, and its fetch waits at the gate, as every read-back would
// fail while Dispatch is down anyway; an event of the gap that keeps failing is given up alone,
// with its own record (repairDispatchEvent), and so is a run of events whose reads fail while a
// read past them answers (unreadableRunError, noteUnreadableRun), each counted on its record. Each
// pass of a Dispatch gap reads on from where the last one stopped (repairProgress). A GitHub gap
// is given up at the bound a failed message is given up at (giveUpDue): it is then resolved as
// given up, at ERROR. A Dispatch gap with no cursor ends the loop with an error
// (cursorlessGapError).
func (c *Consumers) repairLoop(ctx context.Context, d *durable, handlers []Handler) error {
	ctx = pg.Worker(ctx, pg.ClassFacts)
	var attempts uint64
	var firstFailed time.Time
	var failing int64
	var progress repairProgress
	for {
		c.mu.Lock()
		// Read while holding the mutex that records and closes a new gap, so a gate opened here
		// was not closed by a gap recorded beside the read.
		gaps, err := c.unresolvedGaps(ctx, d.name)
		if err == nil && len(gaps) == 0 && d.gate.wait != nil {
			close(d.gate.wait)
			d.gate.wait = nil
		}
		c.mu.Unlock()
		if err != nil {
			if !c.warnAndWait(ctx, c.spec.NakDelay, "intake: unresolved coverage gaps could not be read", "consumer", d.name, "error", err) {
				return nil
			}
			continue
		}
		if len(gaps) == 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-d.gate.signal:
			}
			continue
		}
		gap := gaps[0]
		if gap.Epoch != failing {
			attempts, firstFailed, failing, progress = 0, time.Time{}, gap.Epoch, repairProgress{}
		}
		resolution, err := c.repairGap(ctx, d, gap, &progress, handlers)
		if ctx.Err() != nil {
			return nil
		}
		if errors.As(err, new(cursorlessGapError)) {
			return err
		}
		if err != nil {
			c.noteRepairError(ctx, d.name, gap.Epoch, err)
			attempts++
			now := c.spec.Now()
			if firstFailed.IsZero() {
				firstFailed = now
			}
			due := giveUpDue(attempts, firstFailed, now, c.spec)
			if d.kind == dispatchDurable || !due {
				delay, _ := retryDelay(attempts, c.spec, err)
				if !c.warnAndWait(ctx, delay, "intake: coverage repair failed; the gap remains open and the repair is tried again",
					"consumer", d.name, "epoch", gap.Epoch, "attempt", attempts, "retry_in", delay, "error", err) {
					return nil
				}
				continue
			}
			resolution = gapResolution{givenUp: true, note: fmt.Sprintf("gave up after %d attempts since %s: %v; the %d stream messages of the gap were not read again",
				attempts, firstFailed.UTC().Format(time.RFC3339), err, gap.Gap.To-gap.Gap.From+1)}
			c.spec.Logger.Error("intake: coverage repair gave up; the gap is closed with what it lost", "consumer", d.name,
				"epoch", gap.Epoch, "from", gap.Gap.From, "to", gap.Gap.To, "reason", gap.Gap.Reason, "attempts", attempts, "error", err)
		}
		if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			return record.ResolveIntakeGap(ctx, tx, d.name, gap.Epoch, resolution.note, resolution.givenUp)
		}); err != nil {
			if !c.warnAndWait(ctx, c.spec.NakDelay, "intake: the gap could not be resolved", "consumer", d.name, "epoch", gap.Epoch, "error", err) {
				return nil
			}
			continue
		}
		level := slog.LevelInfo
		if resolution.givenUp {
			level = slog.LevelWarn
		}
		c.spec.Logger.Log(ctx, level, "intake: a coverage gap is resolved", "consumer", d.name, "epoch", gap.Epoch,
			"given_up", resolution.givenUp, "note", resolution.note)
		attempts, firstFailed, progress = 0, time.Time{}, repairProgress{}
	}
}

// noteRepairError keeps err, a failed pass of the repair of consumer's gap at epoch, on the gap
// (record.NoteIntakeGapRepairError), with the case that keeps a Dispatch gap it names
// (heldGapError), so the state says why the gap stays open. A write that fails is logged; the
// failure's own warning follows it either way.
func (c *Consumers) noteRepairError(ctx context.Context, consumer string, epoch int64, err error) {
	var held heldGapError
	errors.As(err, &held)
	if write := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		return record.NoteIntakeGapRepairError(ctx, tx, consumer, epoch, held.held, err.Error())
	}); write != nil && ctx.Err() == nil {
		c.spec.Logger.Warn("intake: the coverage repair's error could not be kept on its gap", "consumer", consumer, "epoch", epoch, "error", write)
	}
}

// warnAndWait logs text at Warn with attributes, then waits delay before the repair loop's next
// pass; false is ctx's end, before or during the wait, which ends the loop.
func (c *Consumers) warnAndWait(ctx context.Context, delay time.Duration, text string, attributes ...any) bool {
	if ctx.Err() != nil {
		return false
	}
	c.spec.Logger.Warn(text, attributes...)
	return repairWait(ctx, delay)
}

func repairWait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// gapResolution is how a repaired gap closes: the note it keeps, and whether it gave its lost
// messages up (record.IntakeGap.GivenUp).
type gapResolution struct {
	note    string
	givenUp bool
}

// repairGap repairs one gap of d's. A Dispatch gap re-reads the global log (repairDispatch), on
// from where its last pass stopped (progress); a GitHub gap runs the daemon's start read, which
// reads the present of every pull request the workflow follows (ConsumerSpec.RepairGitHub); the
// reports a listener-wake gap lost cannot be read again, so it is noted and resolved as given up.
func (c *Consumers) repairGap(ctx context.Context, d *durable, gap record.IntakeEpoch, progress *repairProgress, handlers []Handler) (gapResolution, error) {
	switch d.kind {
	case dispatchDurable:
		if cursorlessDispatchGap(gap) {
			return gapResolution{}, cursorlessGapError{consumer: d.name, gap: *gap.Gap}
		}
		return c.repairDispatch(ctx, gap, progress, handlers)
	case githubDurable:
		note, err := c.spec.RepairGitHub(ctx)
		return gapResolution{note: note}, err
	default:
		c.spec.Logger.Warn("intake: listener wake reports in a lost stream range cannot be re-read", "consumer", d.name,
			"from", gap.Gap.From, "to", gap.Gap.To)
		return gapResolution{givenUp: true, note: fmt.Sprintf("the listener's wake reports in the %d lost stream messages cannot be read again",
			gap.Gap.To-gap.Gap.From+1)}, nil
	}
}

// cursorlessDispatchGap says whether epoch's gap has no Dispatch event cursor to repair from: an
// epoch carried from the position the release before kept, or the first epoch of a consumer
// created on a stream that held no Dispatch message, lost before it acknowledged one.
func cursorlessDispatchGap(epoch record.IntakeEpoch) bool {
	return epoch.Gap != nil && epoch.CheckpointDispatchID == 0
}

// repairDispatch makes one pass of the repair of the Dispatch durable's gap: it re-reads from
// Dispatch's global log the events the durable lost, and applies them through the live path's
// preparations. The passes read in id order from below the epoch's cursor (dispatchLogStart) to
// the first event created dispatchReorderWindow after the first message the stream still holds
// past the gap, or to the log's end when it holds none, each pass on from where the last stopped
// (progress), after it has tried again each run of events the last left (repairRange). They skip
// an event created before the window opens (dispatchReorderWindow before the checkpoint's message,
// or before the consumer's chain start if later), one the lost filters did not hear, and one
// marked applied already (Applied). An issue event older than the newest issue event of its issue
// the daemon applied (superseded) is skipped and counted. An event above the cursor created before
// the window, neither applied nor superseded, that the consumer would apply (wouldApply) is one
// Dispatch held back past the window, which the gap may have lost: it is not applied, and it is
// counted (heldBack). A page whose read fails is read again in smaller pages (readLogPage); a run
// of events no read of which answers, while a read past it does, is noted on its own record and
// passed, and tried again by later passes until it reads or is given up at a failed message's
// bound (noteUnreadableRun), so the bounds of the runs of a pass run at once; a log no read of
// which past the run answers keeps the gap (heldGapError). A pass that leaves a run not given up
// fails (pendingRunsError), and the gap stays open. The note names the range read, what the passes
// applied, skipped, gave up and held back; a gap that gave up or held back an event is resolved as
// given up.
func (c *Consumers) repairDispatch(ctx context.Context, epoch record.IntakeEpoch, progress *repairProgress, handlers []Handler) (gapResolution, error) {
	scope := repairScope{epoch: epoch, filters: epoch.Gap.Filters, handlers: handlers}
	if scope.filters == nil {
		scope.filters = epoch.Filters
		c.spec.Logger.Warn("intake: lost filters were not recorded; repair uses the new filters", "consumer", epoch.Consumer)
	}
	// The stream time of the first message the new durable is given; its payload is not read.
	first, err := c.firstStoredAfter(ctx, epoch.Filters, epoch.StartSeq-1)
	if err != nil {
		return gapResolution{}, fmt.Errorf("read the first message the stream holds after the gap: %w", err)
	}
	if first != nil {
		scope.end = first.Time.Add(dispatchReorderWindow)
		if scope.gapEnd, err = c.gapEndID(ctx, epoch.Filters, first); err != nil {
			return gapResolution{}, fmt.Errorf("read the first Dispatch event the stream holds after the gap: %w", err)
		}
	}
	scope.low = epoch.CheckpointTime
	if epoch.ChainStartedAt.After(scope.low) {
		scope.low = epoch.ChainStartedAt
	}
	scope.low = scope.low.Add(-dispatchReorderWindow)
	if !progress.started || progress.epoch != epoch.Epoch {
		after, err := c.dispatchLogStart(ctx, epoch, scope.low)
		if err != nil {
			return gapResolution{}, err
		}
		*progress = repairProgress{epoch: epoch.Epoch, started: true, from: after, after: after}
	}
	runs := progress.pending
	progress.pending = nil
	for i, run := range runs {
		_, left, _, err := c.repairRange(ctx, scope, progress, run.run.after, run.run.through)
		if err != nil {
			// The run is tried again whole, and so is every one after it.
			progress.pending = append(progress.pending, runs[i:]...)
			return gapResolution{}, err
		}
		progress.pending = append(progress.pending, left...)
	}
	if !progress.done {
		reached, left, done, err := c.repairRange(ctx, scope, progress, progress.after, 0)
		progress.after = reached
		progress.pending = append(progress.pending, left...)
		if err != nil {
			return gapResolution{}, err
		}
		progress.done = done
	}
	if len(progress.pending) != 0 {
		return gapResolution{}, pendingRunsError{runs: progress.pending}
	}
	note := fmt.Sprintf("re-read Dispatch's global log after event %d through event %d, created from %s: %d applied, %d applied already, %d given up",
		progress.from, progress.after, scope.low.UTC().Format(time.RFC3339), progress.applied, progress.already, progress.givenUp)
	if progress.older != 0 {
		note += fmt.Sprintf(", %d older than an applied event of their issue, skipped", progress.older)
	}
	if progress.heldBack != 0 {
		note += fmt.Sprintf(", %d created before the window, not applied", progress.heldBack)
	}
	return gapResolution{givenUp: progress.givenUp != 0 || progress.heldBack != 0, note: note}, nil
}

// repairProgress is how far the passes of one Dispatch gap's repair got, kept in memory between
// passes (repairLoop), so a pass reads on from where the last stopped rather than from the start:
// the gap's epoch; where the first pass began reading (from); how far the passes read (after),
// every event at or below it applied, skipped, held back, given up or in a run of pending, the runs
// noted and not given up yet, which the next pass tries again; whether a pass reached the window's
// end or the log's (done); and what the passes applied, found applied, skipped as older, gave up
// and held back, which the gap's note counts. A page a pass could not finish is read again, and
// what that pass applied of it counts as applied already. A restart forgets it: the next pass reads
// from the start again, and each run's record keeps its tries.
type repairProgress struct {
	epoch                                      int64
	started, done                              bool
	from, after                                int64
	pending                                    []unreadableRunError
	applied, already, older, givenUp, heldBack int
}

// repairScope is what a pass of a Dispatch repair reads its gap's events by: the gap's epoch, the
// filters the lost durable heard, the window's first and last creation times (end zero for the
// log's end), and the first Dispatch event the stream holds after the gap (gapEnd, 0 for none).
type repairScope struct {
	epoch    record.IntakeEpoch
	filters  []string
	low, end time.Time
	gapEnd   int64
	handlers []Handler
}

// pendingRunsError is a pass that left runs of events whose reads fail, not given up yet: the gap
// stays open, and the next pass tries each again.
type pendingRunsError struct{ runs []unreadableRunError }

func (e pendingRunsError) Error() string {
	if len(e.runs) == 1 {
		return e.runs[0].Error()
	}
	return fmt.Sprintf("%d runs of Dispatch's global log that cannot be read are not given up yet, the first: %v", len(e.runs), e.runs[0])
}

// repairRange reads Dispatch's global log after `after` through until (0 for no bound: to the
// first event created past the window's end, or the log's end) and applies its events as
// repairDispatch says, counting each on progress. A run of events whose reads fail is noted on its
// record (noteUnreadableRun) and passed: one given up is counted, and one not given up yet is
// answered among the runs left. It answers how far it read (on an error, where the page or run it
// could not finish starts), the runs left, and whether it reached the window's end or the log's.
func (c *Consumers) repairRange(ctx context.Context, scope repairScope, progress *repairProgress, after, until int64) (int64, []unreadableRunError, bool, error) {
	var left []unreadableRunError
	for until == 0 || after < until {
		page, last, err := c.readLogPage(ctx, after, until, scope.gapEnd)
		var unreadable unreadableRunError
		if errors.As(err, &unreadable) {
			given, err := c.noteUnreadableRun(ctx, scope.epoch, unreadable)
			if err != nil {
				return after, left, false, err
			}
			if given {
				progress.givenUp++
			} else {
				left = append(left, unreadable)
			}
			after = unreadable.run.through
			continue
		}
		if err != nil {
			return after, left, false, err
		}
		events, read, err := decodeLogPage(page, after)
		if err != nil {
			return after, left, false, err
		}
		var items, early []repairItem
		ended, done := false, false
		for i, event := range events {
			if until != 0 && event.ID > until {
				ended, read = true, until
				break
			}
			if !scope.end.IsZero() && event.CreatedAt.After(scope.end) {
				done, read = true, event.ID
				break
			}
			if !event.heardBy(scope.filters) {
				continue
			}
			item := repairItemOf(c.spec, event, page[i])
			switch {
			case !event.CreatedAt.Before(scope.low):
				items = append(items, item)
			case event.ID > scope.epoch.CheckpointDispatchID:
				early = append(early, item)
			}
		}
		if err := c.closeCoveredRuns(ctx, scope.epoch.Consumer, after, read); err != nil {
			return after, left, false, err
		}
		marked, appliedSeqs, err := c.appliedOf(ctx, slices.Concat(items, early))
		if err != nil {
			return after, left, false, err
		}
		for _, item := range early {
			if !marked[item.mark] && !item.superseded(appliedSeqs) && c.wouldApply(item) {
				progress.heldBack++
			}
		}
		for _, item := range items {
			if marked[item.mark] {
				progress.already++
				continue
			}
			if item.superseded(appliedSeqs) {
				progress.older++
				continue
			}
			outcome, err := c.repairDispatchEvent(ctx, scope.epoch.Consumer, item, scope.handlers)
			if err != nil {
				return after, left, false, err
			}
			switch outcome {
			case repairApplied:
				progress.applied++
			case repairAlready:
				progress.already++
			case repairGivenUp:
				progress.givenUp++
			}
		}
		after = read
		switch {
		case done || last && until == 0:
			return after, left, true, nil
		case ended || last:
			return after, left, false, nil
		}
	}
	return after, left, false, nil
}

// repairItem is an event of Dispatch's global log a repair read: the event, as the log holds it
// (raw), how it is decoded and of which key (repairEvent.kind), and the mark it is applied under
// (dispatchMark).
type repairItem struct {
	event repairEvent
	raw   json.RawMessage
	kind  dispatchEventKind
	key   string
	mark  string
}

// repairItemOf is event, as the log holds it (raw), as the daemon of spec decodes and marks it:
// the item a repair and a replay of a run read.
func repairItemOf(spec ConsumerSpec, event repairEvent, raw json.RawMessage) repairItem {
	kind, key := event.kind(spec.Project)
	return repairItem{event: event, raw: raw, kind: kind, key: key, mark: dispatchMark(spec, kind, event.ID)}
}

// issueKeysOf is the issue of each issue event of the daemon's project among items, once each, in
// order: the issues whose applied sequence a repair and a replay read (appliedIssueSeqs).
func issueKeysOf(items []repairItem) []string {
	var keys []string
	for _, item := range items {
		if item.kind == issueKind && isIssueEvent(item.event.Type) && !slices.Contains(keys, item.key) {
			keys = append(keys, item.key)
		}
	}
	return keys
}

// superseded says whether item is an issue event of the daemon's project older than the newest
// issue event of its issue the daemon applied (applied, from appliedIssueSeqs). A Dispatch fact
// applies its own event's payload, read back by id (readDispatchFact), so an older issue event
// applied after a newer one would set the issue back where no record fences it (an unrecorded
// issue; a recorded one's record.Issue.Outdates refuses it anyway). The applied sequence counts
// issue events alone (blockers.Mirror raises it for those), so it says nothing of any other event
// of the issue: an ask's answer or a document's approval below it may be news the daemon has not
// applied, and is never superseded.
func (item repairItem) superseded(applied map[string]int64) bool {
	return item.kind == issueKind && isIssueEvent(item.event.Type) && item.event.Seq > 0 && applied[item.key] > item.event.Seq
}

// repairFactOf decodes item as a repair and a replay of it decode it (storedDispatchFact), and
// says whether it is a fact here: another project's event that does not decode is no fact, as its
// live delivery would be (decodeWatchedForeignIssue), and so is one that decodes to none. An event
// of the daemon's own project that does not decode is an undecodableEvent error.
func repairFactOf(spec ConsumerSpec, item repairItem) (decodedMessage, bool, error) {
	decoded, err := storedDispatchFact(spec, item.kind, item.key, item.raw)
	if err != nil {
		if item.kind == foreignKind {
			return decodedMessage{}, false, nil
		}
		return decodedMessage{}, false, undecodableEvent{err: err}
	}
	return decoded, decoded.Fact != nil, nil
}

// undecodableEvent is an event of the daemon's own project, as Dispatch's global log holds it,
// that does not decode. Its bytes are all any try of it reads, so no later try decodes it: it is
// given up at once (noteRepairFailure), as the live path gives up a message that does not decode.
type undecodableEvent struct{ err error }

func (e undecodableEvent) Error() string { return e.err.Error() }
func (e undecodableEvent) Unwrap() error { return e.err }

// repairEventMessage is the repair record of item, an event of Dispatch's global log a repair or
// the replay of a run read: under its Dispatch event id, stored at its creation time, holding the
// event as the log holds it.
func repairEventMessage(project, consumer string, item repairItem) record.IntakeMessage {
	return record.IntakeMessage{Project: project, Consumer: consumer, Origin: record.IntakeOriginRepair,
		Subject: fmt.Sprintf("dispatch-log:%d", item.event.ID), StreamSeq: uint64(item.event.ID), StoredAt: item.event.CreatedAt,
		Payload: item.raw, EventSource: "dispatch", EventID: DispatchEventID(item.event.ID)}
}

// wouldApply says whether the consumer would apply item: whether it is a fact here (repairFactOf),
// or fails to decode as an event of the daemon's own, which its live delivery would fail on too.
func (c *Consumers) wouldApply(item repairItem) bool {
	_, fact, err := repairFactOf(c.spec, item)
	return fact || err != nil
}

// decodeLogPage decodes a page of Dispatch's global log read after `after`, in the order the log
// gives it, and answers the id of its last event. An event that does not decode, or that does not
// follow the one before it, is an error: the log's own order is what a repair reads it by.
func decodeLogPage(page []json.RawMessage, after int64) ([]repairEvent, int64, error) {
	events := make([]repairEvent, 0, len(page))
	for _, raw := range page {
		var event repairEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, after, fmt.Errorf("decode an event of Dispatch's global log after event %d: %w", after, err)
		}
		if event.ID <= after {
			return nil, after, fmt.Errorf("Dispatch's global log event %d does not follow event %d", event.ID, after)
		}
		events, after = append(events, event), event.ID
	}
	return events, after, nil
}

// repairAttempt reads the repair record of the event or run at streamSeq, stored at `at`, and
// answers which try of it comes next and whether it is given up already (noteRepairFailure counts
// each try on that record, so a restart keeps the count). A replay of a run reads the same records
// (GiveUps.replayUnreadableRun).
func repairAttempt(ctx context.Context, pool store.TxPool, project, consumer string, streamSeq uint64, at time.Time) (int, bool, error) {
	var previous record.IntakeFailure
	var found bool
	if err := readTyped(ctx, pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		previous, found, err = record.IntakeRepairFailure(ctx, tx, project, consumer, streamSeq, at)
		return err
	}); err != nil {
		return 0, false, err
	}
	if !found {
		return 1, false, nil
	}
	return previous.Deliveries + 1, previous.GivenUp(), nil
}

// appliedOf reads which of items are marked applied (Applied), and how far the daemon applied the
// issue events of their issues (appliedIssueSeqs).
func (c *Consumers) appliedOf(ctx context.Context, items []repairItem) (map[string]bool, map[string]int64, error) {
	marks := make([]string, 0, len(items))
	for _, item := range items {
		marks = append(marks, item.mark)
	}
	marked, err := Applied(ctx, c.pool, "dispatch", marks)
	if err != nil {
		return nil, nil, fmt.Errorf("read which repaired Dispatch events applied already: %w", err)
	}
	seqs, err := appliedIssueSeqs(ctx, c.pool, issueKeysOf(items))
	if err != nil {
		return nil, nil, fmt.Errorf("read how far the daemon applied the issues of repaired Dispatch events: %w", err)
	}
	return marked, seqs, nil
}

// appliedIssueSeqs reads, for each issue of keys, the sequence of the newest issue fact of it the
// daemon applied (record.Store.DispatchIssueApplied, which blockers.Mirror raises in every
// applied issue fact's own transaction), 0 for an issue none of whose facts applied. That read
// takes a raw transaction, so this one opens it as readTyped does, read-only in the facts class.
func appliedIssueSeqs(ctx context.Context, pool store.TxPool, keys []string) (map[string]int64, error) {
	applied := make(map[string]int64, len(keys))
	if len(keys) == 0 {
		return applied, nil
	}
	err := store.TransactWith(pg.InClass(ctx, pg.ClassFacts), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for _, key := range keys {
			seq, err := records.DispatchIssueApplied(ctx, tx, key)
			if err != nil {
				return err
			}
			applied[key] = seq
		}
		return nil
	})
	return applied, err
}

// readLogPage reads the page of Dispatch's global log after `after`, through until at most (0 for
// no bound), and answers whether it is the log's last (fewer events than the read asked for). A
// read that fails is made again for half as many events, down to one, so the events before one
// whose read fails are still read; when the read of the one event after `after` fails,
// unreadableThrough finds where the run of events that cannot be read ends, at a read past it that
// answers, and the run, cut at until, is answered as an unreadableRunError, a page at a time when
// it is longer (boundUnreadableRun). A log no read of which past `after` answers is down as far as
// the repair can tell, however reads below `after` answer (its first event's, say), and keeps the
// gap; so does a run boundUnreadableRun gives up no part of. Each is a heldGapError, which answers
// the first read's error.
func (c *Consumers) readLogPage(ctx context.Context, after, until, gapEnd int64) ([]json.RawMessage, bool, error) {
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
	if until != 0 {
		through = min(through, until)
	}
	bounded, given := boundUnreadableRun(after, through, gapEnd, pastEnd)
	if !given {
		held, bound := record.IntakeGapHeldNoGapEnd, "the stream holds no Dispatch event past the gap"
		if gapEnd != 0 {
			held, bound = record.IntakeGapHeldPastGapEnd, fmt.Sprintf("event %d is the first event the stream holds past the gap", gapEnd)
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

// pastEveryEvent is an id no Dispatch event reaches. A read after it is past the log's end, which a
// log that is up answers with an empty page: Dispatch answered [] after 2^62 and after 2^63-2, each
// in under 0.3 s, when this was measured on 2026-12-12.
const pastEveryEvent = int64(1) << 62

// unreadableThrough finds the last event of the run after `after` that no read answers: the least
// id above `after` for which a read of the one event after it answers. A read of the one event
// after an id answers the first event above it, so every read after an id below that one fails,
// and every event above `after` through it is one whose read fails. It reads past every event first
// (pastEveryEvent): a log that fails that read is down, and answers false at the cost of that one
// read. Otherwise it searches up from `after`, doubling and then halving, up to that id at most,
// and answers too whether the read that marks the run's end answered an empty page (pastEnd): a
// read past the log's end, where the run may end at ids the log never held.
func (c *Consumers) unreadableThrough(ctx context.Context, after int64) (through int64, pastEnd, found bool) {
	reads := func(id int64) (answered, empty bool) {
		page, err := c.spec.ReadDispatchLog(ctx, id, 1)
		return err == nil, len(page) == 0
	}
	if answered, _ := reads(pastEveryEvent); !answered {
		return 0, false, false
	}
	below, above := after, after+1
	answered, empty := reads(above)
	for !answered {
		if ctx.Err() != nil {
			return 0, false, false
		}
		step := above - after
		below = above
		if step >= (pastEveryEvent-after)/2 {
			// The read past every event answered, empty, so the run ends below it.
			above, empty = pastEveryEvent, true
			break
		}
		above = after + 2*step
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
// its events again. It runs where a page is read alone: a pass notes a run and goes on past it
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

// dispatchLogStart is the event id a Dispatch repair reads the global log after: below the
// epoch's cursor by a step that doubles, one single-event read each, until the event after it was
// created before low, or the log's start. A read that fails is passed over for the next step down;
// two that fail one after the other end the search with the second's error.
func (c *Consumers) dispatchLogStart(ctx context.Context, epoch record.IntakeEpoch, low time.Time) (int64, error) {
	var failed error
	for step := int64(repairPage); ; step *= 2 {
		after := max(0, epoch.CheckpointDispatchID-step)
		if after == 0 {
			return 0, nil
		}
		page, err := c.spec.ReadDispatchLog(ctx, after, 1)
		if err != nil {
			if failed != nil {
				return 0, fmt.Errorf("read Dispatch's global log after event %d: %w", after, err)
			}
			failed = err
			continue
		}
		failed = nil
		if len(page) == 0 {
			return after, nil
		}
		var event repairEvent
		if err := json.Unmarshal(page[0], &event); err != nil {
			return 0, fmt.Errorf("decode the event of Dispatch's global log after event %d: %w", after, err)
		}
		if event.CreatedAt.Before(low) {
			return after, nil
		}
	}
}

// repairOutcome is what became of one event a Dispatch repair re-read.
type repairOutcome int

const (
	// repairNoFact is an event that is no fact here: one that decodes to no fact, a foreign event
	// that does not decode, one the live path's preparation acknowledged untouched, or one
	// Dispatch does not store.
	repairNoFact repairOutcome = iota
	repairApplied
	// repairAlready is an event the apply found applied already.
	repairAlready
	// repairGivenUp is an event given up, now or by an earlier repair, with its own failure
	// record.
	repairGivenUp
)

// repairDispatchEvent applies item, an event a Dispatch repair re-read, and answers what became of
// it. Its failures are recorded with origin repair under its Dispatch event id, counted from what
// an earlier repair recorded (repairAttempt), retried after retryDelay and given up at the bound a
// failed message is given up at, or at once for an event of this project that does not decode
// (noteRepairFailure): a given-up event is skipped. An event that is no fact here (repairFactOf)
// applies nothing.
func (c *Consumers) repairDispatchEvent(ctx context.Context, consumer string, item repairItem, handlers []Handler) (repairOutcome, error) {
	position := &streamPosition{project: c.spec.Project, consumer: consumer, origin: record.IntakeOriginRepair,
		seq: uint64(item.event.ID), time: item.event.CreatedAt, openFailure: true}
	log := func(level slog.Level, text string, attrs ...any) { c.spec.Logger.Log(ctx, level, text, attrs...) }
	dropped := newDroppedSettlements()
	attempt, givenUp, err := repairAttempt(ctx, c.pool, c.spec.Project, consumer, uint64(item.event.ID), item.event.CreatedAt)
	if err != nil {
		return repairNoFact, err
	}
	if givenUp {
		return repairGivenUp, nil
	}
	decoded, fact, decodeErr := repairFactOf(c.spec, item)
	if decodeErr == nil && !fact {
		return repairNoFact, position.clearFailure(ctx, c.pool)
	}
	for ; ; attempt++ {
		err := decodeErr
		if err == nil {
			work, cancel := context.WithTimeout(ctx, c.spec.HandlerLimit)
			outcome := applyStored(work, log, position, c.spec, c.pool, decoded, handlers, dropped)
			cancel()
			switch outcome.kind {
			case outcomeNak:
				err = outcome.err
			case outcomeAcked:
				return repairNoFact, position.clearFailure(ctx, c.pool)
			case outcomeApplied:
				return repairApplied, nil
			case outcomeDuplicate:
				return repairAlready, nil
			default:
				return repairNoFact, nil
			}
		}
		delay, waiting := retryDelay(uint64(attempt), c.spec, err)
		if !waiting {
			gaveUp, writeErr := noteRepairFailure(ctx, c.pool, c.spec, repairEventMessage(c.spec.Project, consumer, item), attempt, err)
			if writeErr != nil {
				return repairNoFact, writeErr
			}
			if gaveUp {
				return repairGivenUp, nil
			}
		}
		if !repairWait(ctx, delay) {
			return repairNoFact, ctx.Err()
		}
	}
}

// noteRepairFailure records the attempt'th failure of a repaired event or run, cause, and gives it
// up with the give-up the live path makes (consumerRun.giveUpOpen): at once for an event of this
// project that does not decode (undecodableEvent, record.GiveUpUndecodable), and otherwise once the
// bound a failed message is given up at is reached (giveUpDue). It answers whether it is given up.
// A replay of a run gives up an event of it the same way (GiveUps.replayUnreadableRun).
func noteRepairFailure(ctx context.Context, pool store.TxPool, spec ConsumerSpec, message record.IntakeMessage, attempt int, cause error) (bool, error) {
	now := spec.Now()
	reason := record.GiveUpBound
	if errors.As(cause, new(undecodableEvent)) {
		reason = record.GiveUpUndecodable
	}
	gaveUp := false
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := record.NewStore().NoteFailure(ctx, tx, message, attempt, cause.Error(), now)
		if err != nil {
			return err
		}
		if failure.GivenUp() {
			gaveUp = true
			return nil
		}
		if reason == record.GiveUpBound && !giveUpDue(uint64(attempt), failure.FirstFailedAt, now, spec) {
			return nil
		}
		gaveUp = true
		return consumerRun{spec: spec}.giveUpOpen(ctx, tx, nil, failure.ID, reason, cause.Error(), now)
	})
	return gaveUp, err
}
