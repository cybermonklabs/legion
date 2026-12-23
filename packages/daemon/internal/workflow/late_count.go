package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LateCountLine is the message the daemon logs when it writes onto a step's record the calls it
// counted from a launch's final totals kept after that step's end (CountLateFinal).
const LateCountLine = "workflow: a step's record counts the final totals of a launch kept after its end"

// LateCountDroppedLine is the warning for a stale count still missing final totals at its drop.
const LateCountDroppedLine = "workflow: a step's late count is dropped, the final totals it awaited are still missing, so its record does not know its calls"

// LateCountUncountableLine is the warning for a stale count whose kept totals cannot be counted.
const LateCountUncountableLine = "workflow: a step's late count is dropped, its kept totals cannot be counted, so its record does not know its calls"

func (e *Engine) dropStaleLateCounts(ctx context.Context, tx pgx.Tx) error {
	dropped, err := e.store.DropStaleLateCounts(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for _, count := range dropped {
		spans, missing, err := e.applyCommittedFinals(ctx, tx, count)
		if err != nil {
			return err
		}
		if len(missing) == 0 {
			written, reason, err := e.writeLateAnswers(ctx, tx, count, spans)
			if err != nil {
				return err
			}
			if !written {
				e.logDroppedCount(ctx, count, LateCountUncountableLine, count.Awaits, reason)
			}
			continue
		}
		e.logDroppedCount(ctx, count, LateCountDroppedLine, missing, "final totals missing")
	}
	return nil
}

func (e *Engine) logDroppedCount(ctx context.Context, count record.LateCount, message string, ends []record.AwaitedEnd, reason string) {
	awaited := make([]uint64, 0, len(ends))
	for _, end := range ends {
		awaited = append(awaited, end.Generation)
	}
	pg.OnCommit(ctx, func() {
		e.log.Warn(message, "issue", count.Issue, "step", count.Record.ID, "agent", count.Record.Agent,
			"awaited", awaited, "bound", record.LateCountKept, "reason", reason)
	})
}

func (e *Engine) applyCommittedFinals(ctx context.Context, tx pgx.Tx, count record.LateCount) ([]launchSpan, []record.AwaitedEnd, error) {
	spans := make([]launchSpan, len(count.Spans))
	for i, span := range count.Spans {
		spans[i] = launchSpan{setModel: span.SetModel, start: span.Start, end: span.End}
	}
	if len(count.Awaits) == 0 {
		return spans, nil, nil
	}
	earliest := count.Awaits[0].Generation
	for _, awaited := range count.Awaits {
		earliest = min(earliest, awaited.Generation)
	}
	launches, err := e.store.AgentLaunches(ctx, tx, claim.Token(count.Record.Agent), earliest)
	if err != nil {
		return nil, nil, err
	}
	var missing []record.AwaitedEnd
	for _, awaited := range count.Awaits {
		if awaited.Span < 0 || awaited.Span >= len(spans) {
			return nil, nil, fmt.Errorf("resolve the stale late count of %s: it awaits span %d of %d",
				count.Record.ID, awaited.Span, len(spans))
		}
		launch := launches.At(awaited.Generation)
		if launch == nil || launch.Final == nil {
			missing = append(missing, awaited)
			continue
		}
		span := &spans[awaited.Span]
		final := launch.Final.Totals
		span.end = &final
		if final.SetModel != "" {
			span.setModel = final.SetModel
		}
		e.logUsedRead(ctx, stepRead{
			step: count.Record.ID, issue: count.Issue,
			place:     record.StepPlace{Task: count.Record.Task, Kind: count.Record.Kind, Place: count.Record.Step},
			startedAt: count.StartedAt, side: "end", key: record.LaunchKey{Claim: claim.Token(count.Record.Agent), Generation: awaited.Generation},
			read: *launch.Final, final: true, endedBy: count.EndedBy,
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
	e.logOnCommit(ctx, LateCountLine, "issue", count.Issue, "step", write.ID, "agent", count.Record.Agent)
	return true, "", nil
}

func lateCountOf(issue string, write record.StepRecord, spans []launchSpan, awaits []record.AwaitedEnd) (record.LateCount, bool) {
	if write.Answers != nil || len(awaits) == 0 {
		return record.LateCount{}, false
	}
	open := 0
	counted := make([]record.CountSpan, len(spans))
	for i, span := range spans {
		if span.start == nil {
			return record.LateCount{}, false
		}
		if span.end == nil {
			open++
		}
		counted[i] = record.CountSpan{SetModel: span.setModel, Start: span.start, End: span.end}
	}
	if open != len(awaits) {
		return record.LateCount{}, false
	}
	if keepingPointless(spans) {
		return record.LateCount{}, false
	}
	return record.LateCount{
		Issue: issue,
		Record: record.StepRecord{ID: write.ID, Task: write.Task, Step: write.Step, Kind: write.Kind, Role: write.Role,
			Type: write.Type, Agent: write.Agent, Generation: write.Generation},
		Spans:           counted,
		Awaits:          awaits,
		SetModelWritten: write.SetModel != nil,
	}, true
}

func keepingPointless(spans []launchSpan) bool {
	probe := make([]launchSpan, len(spans))
	for i, span := range spans {
		probe[i] = span
		if probe[i].end == nil {
			probe[i].end = span.start
		}
	}
	_, answers, _ := countStep(probe)
	return answers == nil
}

// CountLateFinal settles this project's pending counts from final totals the store holds, after a
// launch's final was kept. Each pass also recovers counts whose earlier transaction failed
// (CountStoredFinals), and first resolves stale counts (dropStaleLateCounts).
func (e *Engine) CountLateFinal(ctx context.Context, tx pgx.Tx) error {
	if err := e.dropStaleLateCounts(ctx, tx); err != nil {
		return err
	}
	return e.CountStoredFinals(ctx, tx)
}

// CountStoredFinals settles each of the project's pending late counts that has at least one final
// already in the store (settleCount): a count whose awaited launches all have their final totals
// kept is written, and one partly resolved keeps those ends. It runs at boot and on each count pass.
func (e *Engine) CountStoredFinals(ctx context.Context, tx pgx.Tx) error {
	counts, err := e.store.PendingLateCounts(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	for _, count := range counts {
		if err := e.settleCount(ctx, tx, count); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) settleCount(ctx context.Context, tx pgx.Tx, count record.LateCount) error {
	spans, missing, err := e.applyCommittedFinals(ctx, tx, count)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		if len(missing) == len(count.Awaits) {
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
		e.logDroppedCount(ctx, count, LateCountUncountableLine, count.Awaits, reason)
	}
	return nil
}
