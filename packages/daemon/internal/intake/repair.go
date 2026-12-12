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
	// The answer is not read: an error in no held case leaves held empty, which clears the case.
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
// preparations. The passes apply in id order from below the epoch's cursor (dispatchLogStart) to
// the first event created dispatchReorderWindow after the first message the stream still holds
// past the gap, or to the log's end when it holds none, each pass on from where the last stopped
// (progress). They skip an event created before the window opens (dispatchReorderWindow before the
// checkpoint's message, or before the consumer's chain start if later), one the lost filters did
// not hear, and one marked applied already (Applied). An issue event older than the newest issue
// event of its issue the daemon applied (superseded) is skipped and counted. An event above the
// cursor created before the window, neither applied nor superseded, that the consumer would apply
// (wouldApply) is one Dispatch held back past the window, which the gap may have lost: it is not
// applied, and it is counted (heldBack). A page whose read fails is read again in smaller pages
// (readLogPage); a run of events no read of which answers, while a read past it does, is noted on
// its own record and tried again by later passes until it reads or is given up at a failed
// message's bound (noteUnreadableRun); a log no read of which past the run answers keeps the gap
// (heldGapError). A pass applies nothing past the first run it has not given up, since an event
// after it may follow one of its events (an ask's answer its ask): the next pass applies from the
// run's start. Past that run it only notes the later runs, the known ones again and then the log
// past where the noting got, so the bounds of every run of the gap count down together. A pass
// that leaves a run not given up fails (pendingRunsError), and the gap stays open. The note names
// the range read, what the passes applied, skipped, gave up and held back; a gap that gave up or
// held back an event is resolved as given up.
func (c *Consumers) repairDispatch(ctx context.Context, epoch record.IntakeEpoch, progress *repairProgress, handlers []Handler) (gapResolution, error) {
	scope := repairScope{epoch: epoch, filters: epoch.Gap.Filters, handlers: handlers,
		newest: func(ctx context.Context) (int64, error) { return c.newestPastGap(ctx, epoch, progress) }}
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
	applied, err := c.repairRange(ctx, scope, progress, progress.after, 0, applyPass)
	progress.after = applied.reached
	if err != nil {
		return gapResolution{}, err
	}
	if len(applied.pending) == 0 {
		progress.pending = nil
		counts := progress.counts
		givenUp := counts.givenUp + len(progress.givenUpRuns)
		note := fmt.Sprintf("re-read Dispatch's global log after event %d through event %d, created from %s: %d applied, %d applied already, %d given up",
			progress.from, progress.after, scope.low.UTC().Format(time.RFC3339), counts.applied, counts.already, givenUp)
		if counts.older != 0 {
			note += fmt.Sprintf(", %d older than an applied event of their issue, skipped", counts.older)
		}
		if counts.heldBack != 0 {
			note += fmt.Sprintf(", %d created before the window, not applied", counts.heldBack)
		}
		return gapResolution{givenUp: givenUp != 0 || counts.heldBack != 0, note: note}, nil
	}
	firstRun := applied.pending[0]
	known := slices.DeleteFunc(progress.pending, func(run unreadableRunError) bool { return run.run.after < firstRun.run.through })
	progress.pending = nil
	for i, run := range known {
		noted, err := c.repairRange(ctx, scope, progress, run.run.after, run.run.through, notePass)
		if err != nil {
			// The run is noted again whole, and so is every one after it; the runs found in it
			// before the error are not kept beside it, so each counts one try a pass.
			progress.pending = append(progress.pending, known[i:]...)
			return gapResolution{}, err
		}
		progress.pending = append(progress.pending, noted.pending...)
	}
	if !progress.notedAll {
		noted, err := c.repairRange(ctx, scope, progress, max(progress.notedThrough, firstRun.run.through), 0, notePass)
		progress.notedThrough = noted.reached
		progress.pending = append(progress.pending, noted.pending...)
		if err != nil {
			return gapResolution{}, err
		}
		progress.notedAll = noted.done
	}
	return gapResolution{}, pendingRunsError{runs: append([]unreadableRunError{firstRun}, progress.pending...)}
}

// repairProgress is how far the passes of one Dispatch gap's repair got, kept in memory between
// passes (repairLoop), so a pass reads on from where the last stopped rather than from the start:
// the gap's epoch; where the first pass began reading (from); how far the passes applied (after),
// every event at or below it applied, skipped, held back or given up, and above it the first run
// not given up; the runs past that one a pass noted and did not give up (pending), and how far the
// noting read the log past it (notedThrough), to the end (notedAll); what the passes applied, found
// applied, skipped as older, gave up and held back (counts), a page's counted once the page is done;
// the runs given up, by their last event (givenUpRuns), each counted once however often a pass
// meets it; and the largest Dispatch event id among the stream's messages past the gap
// (newest), read through stream sequence newestSeq (newestPastGap). A page a pass could not finish
// is read again, and what that pass applied of it counts as applied already. A restart forgets it:
// the next pass reads from the start again, and each run's record keeps its tries.
type repairProgress struct {
	epoch             int64
	started, notedAll bool
	from, after       int64
	notedThrough      int64
	pending           []unreadableRunError
	counts            repairCounts
	givenUpRuns       map[int64]bool
	newest            int64
	newestSeq         uint64
}

// repairCounts is what a Dispatch repair did with the events it read: applied, found applied
// already, skipped as older than an applied issue event of their issue, gave up, and held back as
// created before the window (repairDispatch).
type repairCounts struct{ applied, already, older, givenUp, heldBack int }

func (c *repairCounts) add(other repairCounts) {
	c.applied += other.applied
	c.already += other.already
	c.older += other.older
	c.givenUp += other.givenUp
	c.heldBack += other.heldBack
}

// givenUpRun notes run as given up, once whatever the number of passes that meet it: a run's
// record is the one of its last event.
func (p *repairProgress) givenUpRun(run unreadableRun) {
	if p.givenUpRuns == nil {
		p.givenUpRuns = map[int64]bool{}
	}
	p.givenUpRuns[run.through] = true
}

// repairScope is what a pass of a Dispatch repair reads its gap's events by: the gap's epoch, the
// filters the lost durable heard, the window's first and last creation times (end zero for the
// log's end), the first Dispatch event the stream holds after the gap (gapEnd, 0 for none), and the
// read of the largest it holds past the gap (newest, newestPastGap), which bounds the search for a
// run's end and what end an empty page may mark (readLogPage).
type repairScope struct {
	epoch    record.IntakeEpoch
	filters  []string
	low, end time.Time
	gapEnd   int64
	newest   func(context.Context) (int64, error)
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

// rangeResult is what repairRange read: how far (reached; on an error, where the page or run it
// could not finish starts, and where the first run it did not give up starts when it applies), the
// runs it noted and did not give up, and whether it reached the window's end or the log's (done).
type rangeResult struct {
	reached int64
	pending []unreadableRunError
	done    bool
}

// repairMode is how repairRange treats the events it reads: applyPass applies them, and stops at the
// first run it does not give up; notePass applies none, and notes each run and reads on past it.
type repairMode int

const (
	applyPass repairMode = iota
	notePass
)

// repairRange reads Dispatch's global log after `after` through until (0 for no bound: to the
// first event created past the window's end, or the log's end). A run of events whose reads fail is
// noted on its record (noteUnreadableRun): one given up is passed and counted once (givenUpRun).
// In applyPass it applies the events of each page as repairDispatch says, counting a page's events
// once the page is done (applyLogPage), and stops at the first run it does not give up, applying
// nothing past it. In notePass it applies and counts no event, and notes each run and reads on past
// it.
func (c *Consumers) repairRange(ctx context.Context, scope repairScope, progress *repairProgress, after, until int64, mode repairMode) (rangeResult, error) {
	result := rangeResult{reached: after}
	for until == 0 || result.reached < until {
		page, last, err := c.readLogPage(ctx, scope, result.reached, until)
		var unreadable unreadableRunError
		if errors.As(err, &unreadable) {
			given, err := c.noteUnreadableRun(ctx, scope.epoch, unreadable)
			if err != nil {
				return result, err
			}
			if given {
				progress.givenUpRun(unreadable.run)
			} else {
				result.pending = append(result.pending, unreadable)
				if mode == applyPass {
					return result, nil
				}
			}
			result.reached = unreadable.run.through
			continue
		}
		if err != nil {
			return result, err
		}
		events, read, err := decodeLogPage(page, result.reached)
		if err != nil {
			return result, err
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
			if mode == notePass || !event.heardBy(scope.filters) {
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
		if err := c.closeCoveredRuns(ctx, scope.epoch.Consumer, result.reached, read); err != nil {
			return result, err
		}
		if mode == applyPass {
			counts, err := c.applyLogPage(ctx, scope, items, early)
			if err != nil {
				return result, err
			}
			progress.counts.add(counts)
		}
		result.reached = read
		switch {
		case done || (last && until == 0):
			result.done = true
			return result, nil
		case ended || last:
			return result, nil
		}
	}
	return result, nil
}

// applyLogPage applies items, the events of a page read in the window, and counts early, those
// created before it, as repairDispatch says, and answers what it did with them; a page it could
// not finish counts nothing, and is read again.
func (c *Consumers) applyLogPage(ctx context.Context, scope repairScope, items, early []repairItem) (repairCounts, error) {
	var counts repairCounts
	marked, appliedSeqs, err := c.appliedOf(ctx, slices.Concat(items, early))
	if err != nil {
		return counts, err
	}
	for _, item := range early {
		if !marked[item.mark] && !item.superseded(appliedSeqs) && c.wouldApply(item) {
			counts.heldBack++
		}
	}
	for _, item := range items {
		if marked[item.mark] {
			counts.already++
			continue
		}
		if item.superseded(appliedSeqs) {
			counts.older++
			continue
		}
		outcome, err := c.repairDispatchEvent(ctx, scope.epoch.Consumer, item, scope.handlers)
		if err != nil {
			return counts, err
		}
		switch outcome {
		case repairApplied:
			counts.applied++
		case repairAlready:
			counts.already++
		case repairGivenUp:
			counts.givenUp++
		}
	}
	return counts, nil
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
