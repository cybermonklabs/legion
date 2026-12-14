package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// LateCountLine is the message the daemon logs when it writes onto a step's record the calls it
// counted from a launch's final totals kept after that step's end (CountLateFinal).
const LateCountLine = "workflow: a step's record counts the final totals of a launch kept after its end"

// lateCountOf is the late count of the end of a run whose record is write and whose launches are
// spans, where awaits are the launches that ended with no end (stepSpans): the end does not know
// the run's answers only because those launches' final totals are not kept yet. ok is false where
// the end knows the answers, no launch awaits its final totals, or a launch with no start, or one
// still starting, leaves the answers unknown whatever final totals come.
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
	return record.LateCount{
		Issue: issue,
		Record: record.StepRecord{ID: write.ID, Task: write.Task, Step: write.Step, Kind: write.Kind, Role: write.Role,
			Type: write.Type, Agent: write.Agent, Generation: write.Generation},
		Spans:           counted,
		Awaits:          awaits,
		SetModelWritten: write.SetModel != nil,
	}, true
}

// CountLateFinal counts each run whose end awaited final, the final totals of the launch key, now
// kept (record.Store.LateCountsAwaiting): that launch's span ends at them. A run that still awaits
// another launch keeps its count with this launch ended. A run that awaits no other launch drops
// its count, and where its answers are now known, it writes them onto its record: its identity and
// its answers, with its set model where its end wrote none. Dispatch keeps every field a write
// leaves out, and the end wrote no answers, so this write adds them (record.StepRecord).
//
// The daemon calls it once final is kept, in a transaction under the lock every fact takes
// (internal/daemon's keepFinal), so a run's end either reads final or has kept its count before
// this reads it.
func (e *Engine) CountLateFinal(ctx context.Context, tx pgx.Tx, key record.LaunchKey, final record.LaunchRead) error {
	counts, err := e.store.LateCountsAwaiting(ctx, tx, key)
	if err != nil {
		return err
	}
	for _, count := range counts {
		spans := make([]launchSpan, len(count.Spans))
		for i, span := range count.Spans {
			spans[i] = launchSpan{setModel: span.SetModel, start: span.Start, end: span.End}
		}
		var left []record.AwaitedEnd
		for _, awaited := range count.Awaits {
			if awaited.Generation != key.Generation {
				left = append(left, awaited)
				continue
			}
			if awaited.Span < 0 || awaited.Span >= len(spans) {
				return fmt.Errorf("count the late final totals of %s at %d into %s: the count awaits span %d of %d",
					key.Claim, key.Generation, count.Record.ID, awaited.Span, len(spans))
			}
			span := &spans[awaited.Span]
			span.end = new(final.Totals)
			if span.setModel == "" {
				span.setModel = final.Totals.SetModel
			}
		}
		if len(left) > 0 {
			count.Awaits = left
			for i, span := range spans {
				count.Spans[i].End = span.end
				count.Spans[i].SetModel = span.setModel
			}
			if err := e.store.KeepLateCount(ctx, tx, count); err != nil {
				return err
			}
			continue
		}
		if err := e.store.DropLateCount(ctx, tx, count.Record.ID); err != nil {
			return err
		}
		setModel, answers := countStep(spans)
		if answers == nil {
			continue
		}
		write := count.Record
		write.Answers = answers
		if !count.SetModelWritten && setModel != "" {
			write.SetModel = &setModel
		}
		if err := e.enqueue(ctx, tx, count.Issue, write); err != nil {
			return err
		}
		e.logOnCommit(ctx, LateCountLine, "issue", count.Issue, "step", write.ID, "claim", string(key.Claim), "generation", key.Generation)
	}
	return nil
}
