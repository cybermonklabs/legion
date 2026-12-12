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

// repairEvent is the part of an event of Dispatch's global log a repair routes it by.
type repairEvent struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue_key"`
	Project   string    `json:"project"`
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
// grows to NakDelayCap. A Dispatch gap is never given up: until Dispatch's log answers, the events
// it lost cannot be applied before the ones after them, and its fetch waits at the gate, as every
// read-back would fail while Dispatch is down anyway; an event of the gap that keeps failing is
// given up alone, with its own record (repairDispatchEvent). A GitHub gap is given up at the bound
// a failed message is given up at (giveUpDue): it is then resolved as given up, at ERROR. A
// Dispatch gap with no cursor ends the loop with an error (cursorlessGapError).
func (c *Consumers) repairLoop(ctx context.Context, d *durable, handlers []Handler) error {
	ctx = pg.Worker(ctx, pg.ClassFacts)
	var attempts uint64
	var firstFailed time.Time
	var failing int64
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
			if ctx.Err() != nil {
				return nil
			}
			c.spec.Logger.Warn("intake: unresolved coverage gaps could not be read", "consumer", d.name, "error", err)
			if !repairWait(ctx, c.spec.NakDelay) {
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
			attempts, firstFailed, failing = 0, time.Time{}, gap.Epoch
		}
		resolution, err := c.repairGap(ctx, d, gap, handlers)
		if ctx.Err() != nil {
			return nil
		}
		if errors.As(err, new(cursorlessGapError)) {
			return err
		}
		if err != nil {
			attempts++
			now := c.spec.Now()
			if firstFailed.IsZero() {
				firstFailed = now
			}
			if d.kind == dispatchDurable || !giveUpDue(attempts, firstFailed, now, c.spec) {
				delay, _ := retryDelay(attempts, c.spec, err)
				c.spec.Logger.Warn("intake: coverage repair failed; the gap remains open and the repair is tried again",
					"consumer", d.name, "epoch", gap.Epoch, "attempt", attempts, "retry_in", delay, "error", err)
				if !repairWait(ctx, delay) {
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
			if ctx.Err() != nil {
				return nil
			}
			c.spec.Logger.Warn("intake: the gap could not be resolved", "consumer", d.name, "epoch", gap.Epoch, "error", err)
			if !repairWait(ctx, c.spec.NakDelay) {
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
		attempts, firstFailed = 0, time.Time{}
	}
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

// repairGap repairs one gap of d's. A Dispatch gap re-reads the global log (repairDispatch); a
// GitHub gap runs the daemon's start read, which reads the present of every pull request the
// workflow follows (ConsumerSpec.RepairGitHub); the reports a listener-wake gap lost cannot be
// read again, so it is noted and resolved as given up.
func (c *Consumers) repairGap(ctx context.Context, d *durable, gap record.IntakeEpoch, handlers []Handler) (gapResolution, error) {
	switch d.kind {
	case dispatchDurable:
		if cursorlessDispatchGap(gap) {
			return gapResolution{}, cursorlessGapError{consumer: d.name, gap: *gap.Gap}
		}
		return c.repairDispatch(ctx, gap, handlers)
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

// repairDispatch re-reads from Dispatch's global log the events the Dispatch durable lost, and
// applies them through the live path's preparations. It reads in id order from below the
// epoch's cursor (dispatchLogStart) to the first event created dispatchReorderWindow after the
// first message the stream still holds past the gap, or to the log's end when it holds none. It
// skips an event created before the window opens (dispatchReorderWindow before the checkpoint's
// message, or before the consumer's chain start if later), one the lost filters did not hear, and
// one marked applied already (Applied). The note names the range read, what it applied and what
// it gave up; a gap that gave an event up is resolved as given up.
func (c *Consumers) repairDispatch(ctx context.Context, epoch record.IntakeEpoch, handlers []Handler) (gapResolution, error) {
	filters := epoch.Gap.Filters
	if filters == nil {
		filters = epoch.Filters
		c.spec.Logger.Warn("intake: lost filters were not recorded; repair uses the new filters", "consumer", epoch.Consumer)
	}
	// The stream time of the first message the new durable is given; its payload is not read.
	first, err := c.firstStoredAfter(ctx, epoch.Filters, epoch.StartSeq-1)
	if err != nil {
		return gapResolution{}, fmt.Errorf("read the first message the stream holds after the gap: %w", err)
	}
	var end time.Time
	if first != nil {
		end = first.Time.Add(dispatchReorderWindow)
	}
	low := epoch.CheckpointTime
	if epoch.ChainStartedAt.After(low) {
		low = epoch.ChainStartedAt
	}
	low = low.Add(-dispatchReorderWindow)
	after, err := c.dispatchLogStart(ctx, epoch, low)
	if err != nil {
		return gapResolution{}, err
	}
	from := after
	var applied, already, givenUp int
	for {
		page, err := c.spec.ReadDispatchLog(ctx, after, repairPage)
		if err != nil {
			return gapResolution{}, fmt.Errorf("read Dispatch's global log after event %d: %w", after, err)
		}
		events := make([]repairEvent, 0, len(page))
		raws := make([]json.RawMessage, 0, len(page))
		marks := make([]string, 0, len(page))
		done := false
		for _, raw := range page {
			var event repairEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return gapResolution{}, fmt.Errorf("decode an event of Dispatch's global log after event %d: %w", after, err)
			}
			if event.ID <= after {
				return gapResolution{}, fmt.Errorf("Dispatch's global log event %d does not follow event %d", event.ID, after)
			}
			after = event.ID
			if !end.IsZero() && event.CreatedAt.After(end) {
				done = true
				break
			}
			if event.CreatedAt.Before(low) || !event.heardBy(filters) {
				continue
			}
			kind, _ := event.kind(c.spec.Project)
			events, raws, marks = append(events, event), append(raws, raw), append(marks, dispatchMark(c.spec, kind, event.ID))
		}
		marked, err := Applied(ctx, c.pool, "dispatch", marks)
		if err != nil {
			return gapResolution{}, fmt.Errorf("read which repaired Dispatch events applied already: %w", err)
		}
		for i, event := range events {
			if marked[marks[i]] {
				already++
				continue
			}
			outcome, err := c.repairDispatchEvent(ctx, epoch.Consumer, event, raws[i], handlers)
			if err != nil {
				return gapResolution{}, err
			}
			switch outcome {
			case repairApplied:
				applied++
			case repairAlready:
				already++
			case repairGivenUp:
				givenUp++
			}
		}
		if done || len(page) < repairPage {
			return gapResolution{givenUp: givenUp != 0, note: fmt.Sprintf(
				"re-read Dispatch's global log after event %d through event %d, created from %s: %d applied, %d applied already, %d given up",
				from, after, low.UTC().Format(time.RFC3339), applied, already, givenUp)}, nil
		}
	}
}

// dispatchLogStart is the event id a Dispatch repair reads the global log after: below the
// epoch's cursor by a step that doubles, one single-event read each, until the event after it was
// created before low, or the log's start.
func (c *Consumers) dispatchLogStart(ctx context.Context, epoch record.IntakeEpoch, low time.Time) (int64, error) {
	for step := int64(repairPage); ; step *= 2 {
		after := max(0, epoch.CheckpointDispatchID-step)
		if after == 0 {
			return 0, nil
		}
		page, err := c.spec.ReadDispatchLog(ctx, after, 1)
		if err != nil {
			return 0, fmt.Errorf("read Dispatch's global log after event %d: %w", after, err)
		}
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
	// repairGivenUp is an event given up at the bound, now or by an earlier repair, with its own
	// failure record.
	repairGivenUp
)

// repairDispatchEvent applies one event a Dispatch repair re-read, and answers what became of it.
// Its failures are recorded with origin repair under its Dispatch event id, counted from what an
// earlier repair recorded, retried after retryDelay and given up at the bound a failed message is
// given up at (noteRepairFailure): a given-up event is skipped. An event of another project that
// does not decode, or that decodes to no fact, is no fact here, as its delivery would be
// (decodeWatchedForeignIssue).
func (c *Consumers) repairDispatchEvent(ctx context.Context, consumer string, event repairEvent, raw json.RawMessage, handlers []Handler) (repairOutcome, error) {
	kind, key := event.kind(c.spec.Project)
	message := record.IntakeMessage{Project: c.spec.Project, Consumer: consumer, Origin: record.IntakeOriginRepair,
		Subject: fmt.Sprintf("dispatch-log:%d", event.ID), StreamSeq: uint64(event.ID), StoredAt: event.CreatedAt, Payload: raw,
		EventSource: "dispatch", EventID: DispatchEventID(event.ID)}
	position := &streamPosition{project: c.spec.Project, consumer: consumer, origin: record.IntakeOriginRepair,
		seq: uint64(event.ID), time: event.CreatedAt, openFailure: true}
	log := func(level slog.Level, text string, attrs ...any) { c.spec.Logger.Log(ctx, level, text, attrs...) }
	dropped := newDroppedSettlements()
	var previous record.IntakeFailure
	var found bool
	if err := readTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		var err error
		previous, found, err = record.IntakeRepairFailure(ctx, tx, c.spec.Project, consumer, uint64(event.ID), event.CreatedAt)
		return err
	}); err != nil {
		return repairNoFact, err
	}
	if found && previous.GivenUp() {
		return repairGivenUp, nil
	}
	attempt := 1
	if found {
		attempt = previous.Deliveries + 1
	}
	for ; ; attempt++ {
		decoded, err := storedDispatchFact(c.spec, kind, key, raw)
		if err != nil && kind == foreignKind {
			return repairNoFact, position.clearFailure(ctx, c.pool)
		}
		if err == nil {
			if decoded.Fact == nil {
				return repairNoFact, position.clearFailure(ctx, c.pool)
			}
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
			gaveUp, writeErr := c.noteRepairFailure(ctx, message, attempt, err)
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

// noteRepairFailure records the attempt'th failure of a repaired event, cause, and gives the event
// up once the bound a failed message is given up at is reached (giveUpDue), with the give-up the
// live path makes (consumerRun.giveUpOpen). It answers whether the event is given up.
func (c *Consumers) noteRepairFailure(ctx context.Context, message record.IntakeMessage, attempt int, cause error) (bool, error) {
	now := c.spec.Now()
	gaveUp := false
	err := store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := record.NewStore().NoteFailure(ctx, tx, message, attempt, cause.Error(), now)
		if err != nil {
			return err
		}
		if failure.GivenUp() {
			gaveUp = true
			return nil
		}
		if !giveUpDue(uint64(attempt), failure.FirstFailedAt, now, c.spec) {
			return nil
		}
		gaveUp = true
		return consumerRun{spec: c.spec}.giveUpOpen(ctx, tx, nil, failure.ID, record.GiveUpBound, cause.Error(), now)
	})
	return gaveUp, err
}
