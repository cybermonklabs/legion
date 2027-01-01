package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func (e *Engine) keepLateStart(ctx context.Context, tx pgx.Tx, ref record.StepRef, id string, key record.LaunchKey, read *record.LaunchRead) (bool, error) {
	count, ok, err := e.store.LateCountOfRun(ctx, tx, e.cfg.Project, ref, id, key.Claim)
	if err != nil || !ok || count.StartGeneration != key.Generation {
		return false, err
	}
	if read == nil {
		return e.dropLiveCount(ctx, tx, count, "no start sample covers the step boundary")
	}
	if !applyLateStart(&count, read) {
		return e.dropLiveCount(ctx, tx, count, "the end sample does not follow the start sample")
	}
	return true, e.store.KeepLateCount(ctx, tx, count)
}

func applyLateStart(count *record.LateCount, read *record.LaunchRead) bool {
	span := &count.Spans[0]
	if read == nil || (count.EndReadAt != nil && !readFollows(*read, record.LaunchRead{Totals: *span.End, At: *count.EndReadAt})) {
		return false
	}
	count.StartGeneration = 0
	count.StartRead = nil
	count.StartReadAt = read.At
	span.Start = &read.Totals
	if span.SetModel == "" {
		span.SetModel = read.Totals.SetModel
	}
	return true
}

func applyCommittedStart(count *record.LateCount) {
	if count.StartRead != nil && !applyLateStart(count, count.StartRead) {
		count.Spans[0].Start = &shimwire.Totals{Unavailable: true}
	}
}

func (e *Engine) keepLateEnd(ctx context.Context, tx pgx.Tx, ref record.StepRef, id string, key record.LaunchKey, read *record.LaunchRead) (bool, error) {
	count, ok, err := e.store.LateCountOfRun(ctx, tx, e.cfg.Project, ref, id, key.Claim)
	if err != nil || !ok || count.AwaitRead == nil || count.AwaitRead.Generation != key.Generation {
		return false, err
	}
	awaited := *count.AwaitRead
	if read == nil && awaited.LiveReadOnly {
		return e.dropLiveCount(ctx, tx, count, "no live end sample covers the step boundary")
	}
	if read == nil {
		count.AwaitRead, count.EndRead = nil, nil
		count.Awaits = append(count.Awaits, awaited)
		return true, e.store.KeepLateCount(ctx, tx, count)
	}
	span := &count.Spans[awaited.Span]
	if span.Start != nil && !readFollows(record.LaunchRead{Totals: *span.Start, At: count.StartReadAt}, *read) {
		return e.dropLiveCount(ctx, tx, count, "the end sample does not follow the start sample")
	}
	count.AwaitRead, count.EndRead = nil, nil
	if count.StartGeneration == key.Generation {
		count.EndReadAt = &read.At
	}
	span.End = &read.Totals
	if read.Totals.SetModel != "" {
		span.SetModel = read.Totals.SetModel
	}
	count.SetModelWritten = false
	e.logUsedRead(ctx, stepRead{step: id, issue: ref.Issue(), place: ref.Place(),
		startedAt: count.StartedAt, side: "end", key: key, read: *read, endedBy: count.EndedBy})
	return true, e.store.KeepLateCount(ctx, tx, count)
}

func (e *Engine) dropLiveCount(ctx context.Context, tx pgx.Tx, count record.LateCount, reason string) (bool, error) {
	ends := count.Awaits
	if count.AwaitRead != nil {
		ends = slices.Concat(ends, []record.AwaitedEnd{*count.AwaitRead})
	}
	e.logDroppedCount(ctx, count, slog.LevelWarn, LateCountUncountableLine, ends, reason)
	return false, e.store.DropLateCount(ctx, tx, count.Record.ID)
}

const LateCountLine = "workflow: a step's record counts the final totals of a launch kept after its end"

const LateCountDroppedLine = "workflow: a step's late count is dropped, the final totals it awaited are still missing, so its record does not know its calls"

const LateCountUncountableLine = "workflow: a step's late count is dropped, its kept totals cannot be counted, so its record does not know its calls"

const lateCountUnavailableLine = "workflow: a step's late count is dropped after its launch reported that model totals are unavailable"

func (e *Engine) dropStaleLateCounts(ctx context.Context, tx pgx.Tx) error {
	dropped, err := e.store.DropStaleLateCounts(ctx, tx, e.cfg.Project, e.recoveringDeliveredEnds())
	if err != nil {
		return err
	}
	for _, count := range dropped {
		applyCommittedStart(&count)
		spans, missing, err := e.applyCommittedEnds(ctx, tx, &count)
		if err != nil {
			return err
		}
		if count.AwaitRead != nil {
			missing = append(missing, *count.AwaitRead)
		}
		if len(missing) == 0 {
			written, reason, err := e.writeLateAnswers(ctx, tx, count, spans)
			if err != nil {
				return err
			}
			if !written {
				e.logDroppedCount(ctx, count, slog.LevelWarn, LateCountUncountableLine, count.Awaits, reason)
			}
			continue
		}
		var unavailable []record.AwaitedEnd
		unexplained := missing[:0]
		for _, awaited := range missing {
			if spans[awaited.Span].liveTotalsUnavailable {
				unavailable = append(unavailable, awaited)
			} else {
				unexplained = append(unexplained, awaited)
			}
		}
		if len(unavailable) != 0 {
			e.logDroppedCount(ctx, count, slog.LevelInfo, lateCountUnavailableLine, unavailable, "model totals unavailable")
		}
		if len(unexplained) != 0 {
			e.logDroppedCount(ctx, count, slog.LevelWarn, LateCountDroppedLine, unexplained, "final totals missing")
		}
	}
	return nil
}

func (e *Engine) logDroppedCount(ctx context.Context, count record.LateCount, level slog.Level, message string, ends []record.AwaitedEnd, reason string) {
	awaited := make([]uint64, 0, len(ends))
	for _, end := range ends {
		awaited = append(awaited, end.Generation)
	}
	pg.OnCommit(ctx, func() {
		e.log.Log(ctx, level, message, "issue", count.Issue, "step", count.Record.ID, "agent", count.Record.Agent,
			"awaited", awaited, "bound", record.LateCountKept, "reason", reason)
	})
}

func (e *Engine) applyCommittedEnds(ctx context.Context, tx pgx.Tx, count *record.LateCount) ([]launchSpan, []record.AwaitedEnd, error) {
	spans := make([]launchSpan, len(count.Spans))
	for i, span := range count.Spans {
		spans[i] = launchSpan{setModel: span.SetModel, start: span.Start, end: span.End}
	}
	awaits := count.Awaits
	if count.AwaitRead != nil {
		awaits = slices.Concat(awaits, []record.AwaitedEnd{*count.AwaitRead})
	}
	if len(awaits) == 0 {
		return spans, nil, nil
	}
	earliest := awaits[0].Generation
	for _, awaited := range awaits {
		if awaited.Span < 0 || awaited.Span >= len(spans) {
			return nil, nil, fmt.Errorf("resolve the stale late count of %s: it awaits span %d of %d",
				count.Record.ID, awaited.Span, len(spans))
		}
		earliest = min(earliest, awaited.Generation)
	}
	launches, err := e.store.AgentLaunches(ctx, tx, claim.Token(count.Record.Agent), earliest)
	if err != nil {
		return nil, nil, err
	}
	if count.NeedsLegacyStepEnd() {
		end, retained, err := record.LegacyLateCountEnd(ctx, tx, *count)
		if err != nil {
			return nil, nil, err
		}
		if !retained && e.recoveringDeliveredEnds() {
			return spans, awaits, nil
		}
		count.EndBoundary = end
	}
	var missing []record.AwaitedEnd
	for _, awaited := range awaits {
		launch := launches.At(awaited.Generation)
		readPending := count.AwaitRead != nil && *count.AwaitRead == awaited
		span := &spans[awaited.Span]
		var read *record.LaunchRead
		final := true
		if launch != nil {
			read = launch.Final
			span.liveTotalsUnavailable = launch.Newest != nil && launch.Newest.Totals.Unavailable
		}
		if readPending && count.EndRead != nil {
			read, final = count.EndRead, false
		}
		if read == nil {
			if !readPending {
				missing = append(missing, awaited)
			}
			continue
		}
		covers := !count.EndBoundary.IsZero() && read.FinalCovers(count.EndBoundary)
		if readPending {
			if final && (awaited.LiveReadOnly || !covers) {
				continue
			}
			if span.start != nil && !readFollows(record.LaunchRead{Totals: *span.start, At: count.StartReadAt}, *read) {
				if !final {
					span.end = &shimwire.Totals{Unavailable: true}
				}
				continue
			}
			count.AwaitRead, count.EndRead = nil, nil
			count.SetModelWritten = false
			if count.StartGeneration == awaited.Generation {
				count.EndReadAt = &read.At
			}
		} else if !covers {
			span.end = &shimwire.Totals{Unavailable: true}
			continue
		}
		span.end = &read.Totals
		if read.Totals.SetModel != "" {
			span.setModel = read.Totals.SetModel
		}
		e.logUsedRead(ctx, stepRead{
			step: count.Record.ID, issue: count.Issue,
			place:     record.StepPlace{Task: count.Record.Task, Kind: count.Record.Kind, Place: count.Record.Step},
			startedAt: count.StartedAt, side: "end", key: record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: awaited.Generation},
			read: *read, final: final, endedBy: count.EndedBy,
		})
	}
	return spans, missing, nil
}

func (e *Engine) writeLateAnswers(ctx context.Context, tx pgx.Tx, count record.LateCount, spans []launchSpan) (bool, string, error) {
	setModel, answers, reason := countStep(spans)
	if answers == nil {
		return false, reason, nil
	}
	write := count.Record
	write.Answers = answers
	if !count.SetModelWritten && setModel != "" {
		write.SetModel = &setModel
	}
	if err := e.enqueue(ctx, tx, count.Issue, write); err != nil {
		return false, "", err
	}
	if len(count.Awaits) != 0 {
		e.logOnCommit(ctx, LateCountLine, "issue", count.Issue, "step", write.ID, "agent", count.Record.Agent)
	}
	return true, "", nil
}

func lateCountOf(issue string, write record.StepRecord, spans []launchSpan, awaits []record.AwaitedEnd,
	startGeneration uint64, awaitRead *record.AwaitedEnd,
) (record.LateCount, bool) {
	if write.Answers != nil || (len(awaits) == 0 && awaitRead == nil && startGeneration == 0) {
		return record.LateCount{}, false
	}
	open := 0
	counted := make([]record.CountSpan, len(spans))
	for i, span := range spans {
		if span.start == nil && (i != 0 || startGeneration == 0) {
			return record.LateCount{}, false
		}
		if span.end == nil {
			open++
		}
		counted[i] = record.CountSpan{SetModel: span.setModel, Start: span.start, End: span.end}
	}
	if awaitRead != nil {
		open--
	}
	if open != len(awaits) || countsUnavailable(spans) || keepingPointless(spans) {
		return record.LateCount{}, false
	}
	return record.LateCount{
		Issue:           issue,
		Record:          modelAmendment(write),
		Spans:           counted,
		Awaits:          awaits,
		SetModelWritten: write.SetModel != nil,
		StartGeneration: startGeneration,
		AwaitRead:       awaitRead,
	}, true
}

func modelAmendment(write record.StepRecord) record.StepRecord {
	return record.StepRecord{ID: write.ID, Task: write.Task, Step: write.Step, Kind: write.Kind, Role: write.Role,
		Type: write.Type, Agent: write.Agent, Generation: write.Generation}
}

func keepingPointless(spans []launchSpan) bool {
	probe := make([]launchSpan, len(spans))
	for i, span := range spans {
		probe[i] = span
		if probe[i].start == nil {
			zero := &shimwire.Totals{}
			probe[i].start, probe[i].end = zero, zero
		}
		if probe[i].end == nil {
			probe[i].end = span.start
		}
	}
	_, answers, _ := countStep(probe)
	return answers == nil
}

func (e *Engine) CountLateFinal(ctx context.Context, tx pgx.Tx) error {
	if err := e.dropStaleLateCounts(ctx, tx); err != nil {
		return err
	}
	return e.CountStoredFinals(ctx, tx)
}

func (e *Engine) CountStoredFinals(ctx context.Context, tx pgx.Tx) error {
	counts, err := e.store.PendingLateCounts(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for _, count := range counts {
		if err := e.SettleLateCount(ctx, tx, count); err != nil {
			return err
		}
	}
	return nil
}

// SettleLateCount counts the stored finals for an already locked pending row.
func (e *Engine) SettleLateCount(ctx context.Context, tx pgx.Tx, count record.LateCount) error {
	awaitedRead := count.AwaitRead != nil
	recoveredStart := count.StartRead != nil
	applyCommittedStart(&count)
	spans, missing, err := e.applyCommittedEnds(ctx, tx, &count)
	if err != nil {
		return err
	}
	waiting := count.StartGeneration != 0 || count.AwaitRead != nil || len(missing) > 0
	if waiting && !countsUnavailable(spans) {
		if !recoveredStart && len(missing) == len(count.Awaits) && awaitedRead == (count.AwaitRead != nil) {
			return nil
		}
		for i, span := range spans {
			count.Spans[i].End = span.end
			count.Spans[i].SetModel = span.setModel
		}
		count.Awaits = missing
		return e.store.KeepLateCount(ctx, tx, count)
	}
	if err := e.store.DropLateCount(ctx, tx, count.Record.ID); err != nil {
		return err
	}
	written, reason, err := e.writeLateAnswers(ctx, tx, count, spans)
	if err != nil {
		return err
	}
	if !written {
		e.logDroppedCount(ctx, count, slog.LevelWarn, LateCountUncountableLine, count.Awaits, reason)
	}
	return nil
}

func (e *Engine) recoveringDeliveredEnds() bool {
	return e.cfg.RecoverDeliveredEnds && !e.deliveredEndsRead.Load()
}

// FinishDeliveredEndRecovery resumes ordinary expiry after bounded legacy readback.
func (e *Engine) FinishDeliveredEndRecovery() {
	e.deliveredEndsRead.Store(true)
}
