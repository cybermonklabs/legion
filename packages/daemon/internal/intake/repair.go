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
	// stream after later events of other owners. A Dispatch repair therefore reads the global log
	// from events created this long before its checkpoint's message to events created this long
	// after the first message the stream still holds, and processed_events drops what applied
	// already. An event held back longer than this is beyond the repair.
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
// repair that fails is tried again after the delay a failed message waits (retryDelay), and given
// up at the bound a failed message is given up at (giveUpDue): the gap is then resolved with a note
// of the give-up, at ERROR, so a repair that cannot succeed holds no fetch for ever. A Dispatch gap
// with no cursor ends the loop with an error (cursorlessGapError).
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
		note, err := c.repairGap(ctx, d, gap, handlers)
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
			if !giveUpDue(attempts, firstFailed, now, c.spec) {
				delay, _ := retryDelay(attempts, c.spec, err)
				c.spec.Logger.Warn("intake: coverage repair failed; the gap remains open and the repair is tried again",
					"consumer", d.name, "epoch", gap.Epoch, "attempt", attempts, "retry_in", delay, "error", err)
				if !repairWait(ctx, delay) {
					return nil
				}
				continue
			}
			note = fmt.Sprintf("gave up after %d attempts since %s: %v", attempts, firstFailed.UTC().Format(time.RFC3339), err)
			c.spec.Logger.Error("intake: coverage repair gave up; the gap is closed with what it lost", "consumer", d.name,
				"epoch", gap.Epoch, "from", gap.Gap.From, "to", gap.Gap.To, "reason", gap.Gap.Reason, "attempts", attempts, "error", err)
		}
		if err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
			return record.ResolveIntakeGap(ctx, tx, d.name, gap.Epoch, note)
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
		c.spec.Logger.Info("intake: a coverage gap is resolved", "consumer", d.name, "epoch", gap.Epoch, "note", note)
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

// repairGap repairs one gap of d's, and answers the note the resolved gap keeps. A Dispatch gap
// re-reads the global log (repairDispatch); a GitHub gap runs the daemon's start read, which reads
// the present of every pull request the workflow follows (ConsumerSpec.RepairGitHub); the reports
// a listener-wake gap lost cannot be read again, so it is noted and resolved.
func (c *Consumers) repairGap(ctx context.Context, d *durable, gap record.IntakeEpoch, handlers []Handler) (string, error) {
	switch d.kind {
	case dispatchDurable:
		if cursorlessDispatchGap(gap) {
			return "", cursorlessGapError{consumer: d.name, gap: *gap.Gap}
		}
		return c.repairDispatch(ctx, gap, handlers)
	case githubDurable:
		return c.spec.RepairGitHub(ctx)
	default:
		c.spec.Logger.Warn("intake: listener wake reports in a lost stream range cannot be re-read", "consumer", d.name,
			"from", gap.Gap.From, "to", gap.Gap.To)
		return "the listener's wake reports in the lost range cannot be read again", nil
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
// message, or the consumer's chain start if later), one the lost filters did not hear, and one
// marked applied already (Applied). The note names the range read and what it applied.
func (c *Consumers) repairDispatch(ctx context.Context, epoch record.IntakeEpoch, handlers []Handler) (string, error) {
	filters := epoch.Gap.Filters
	if filters == nil {
		filters = epoch.Filters
		c.spec.Logger.Warn("intake: lost filters were not recorded; repair uses the new filters", "consumer", epoch.Consumer)
	}
	// The stream time of the first message the new durable is given; its payload is not read.
	first, err := c.firstStoredAfter(ctx, epoch.Filters, epoch.StartSeq-1)
	if err != nil {
		return "", fmt.Errorf("read the first message the stream holds after the gap: %w", err)
	}
	var end time.Time
	if first != nil {
		end = first.Time.Add(dispatchReorderWindow)
	}
	low := epoch.CheckpointTime.Add(-dispatchReorderWindow)
	if epoch.ChainStartedAt.After(low) {
		low = epoch.ChainStartedAt
	}
	after, err := c.dispatchLogStart(ctx, epoch, low)
	if err != nil {
		return "", err
	}
	from, applied, already := after, 0, 0
	for {
		page, err := c.spec.ReadDispatchLog(ctx, after, repairPage)
		if err != nil {
			return "", fmt.Errorf("read Dispatch's global log after event %d: %w", after, err)
		}
		events := make([]repairEvent, 0, len(page))
		raws := make([]json.RawMessage, 0, len(page))
		marks := make([]string, 0, len(page))
		done := false
		for _, raw := range page {
			var event repairEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return "", fmt.Errorf("decode an event of Dispatch's global log after event %d: %w", after, err)
			}
			if event.ID <= after {
				return "", fmt.Errorf("Dispatch's global log event %d does not follow event %d", event.ID, after)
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
			return "", fmt.Errorf("read which repaired Dispatch events applied already: %w", err)
		}
		for i, event := range events {
			if marked[marks[i]] {
				already++
				continue
			}
			ok, err := c.repairDispatchEvent(ctx, epoch.Consumer, event, raws[i], handlers)
			if err != nil {
				return "", err
			}
			if ok {
				applied++
			}
		}
		if done || len(page) < repairPage {
			return fmt.Sprintf("re-read Dispatch's global log after event %d through event %d, created from %s: %d applied, %d applied already",
				from, after, low.UTC().Format(time.RFC3339), applied, already), nil
		}
	}
}

// dispatchLogStart is the event id a Dispatch repair reads the global log after: below the
// epoch's cursor by a step that doubles, one single-event read each, until the event after it was
// created before low, and never below the consumer's floor (record.IntakeEpoch.FloorDispatchID).
func (c *Consumers) dispatchLogStart(ctx context.Context, epoch record.IntakeEpoch, low time.Time) (int64, error) {
	for step := int64(repairPage); ; step *= 2 {
		after := max(epoch.FloorDispatchID, epoch.CheckpointDispatchID-step)
		if after == epoch.FloorDispatchID {
			return after, nil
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

// repairDispatchEvent applies one event a Dispatch repair re-read, and answers whether it applied.
// Its failures are recorded with origin repair under its Dispatch event id, counted from what an
// earlier repair recorded, retried after retryDelay and given up at the bound a failed message is
// given up at (noteRepairFailure): a given-up event is skipped. An event of another project that
// does not decode, or that decodes to no fact, is no fact here, as its delivery would be
// (decodeWatchedForeignIssue).
func (c *Consumers) repairDispatchEvent(ctx context.Context, consumer string, event repairEvent, raw json.RawMessage, handlers []Handler) (bool, error) {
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
		return false, err
	}
	if found && previous.GivenUp() {
		return false, nil
	}
	attempt := 1
	if found {
		attempt = previous.Deliveries + 1
	}
	for ; ; attempt++ {
		decoded, err := storedDispatchFact(c.spec, kind, key, raw)
		if err != nil && kind == foreignKind {
			return false, position.clearFailure(ctx, c.pool)
		}
		if err == nil {
			if decoded.Fact == nil {
				return false, position.clearFailure(ctx, c.pool)
			}
			work, cancel := context.WithTimeout(ctx, c.spec.HandlerLimit)
			outcome := applyStored(work, log, position, c.spec, c.pool, decoded, handlers, dropped)
			cancel()
			switch outcome.kind {
			case outcomeNak:
				err = outcome.err
			case outcomeAcked:
				return false, position.clearFailure(ctx, c.pool)
			default:
				return outcome.kind == outcomeApplied, nil
			}
		}
		delay, waiting := retryDelay(uint64(attempt), c.spec, err)
		if !waiting {
			gaveUp, writeErr := c.noteRepairFailure(ctx, message, attempt, err)
			if writeErr != nil {
				return false, writeErr
			}
			if gaveUp {
				return false, nil
			}
		}
		if !repairWait(ctx, delay) {
			return false, ctx.Err()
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
