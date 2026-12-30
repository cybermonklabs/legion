package main

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/going/chips"
	"github.com/sjawhar/envoy/going/eval"
)

func gradeEnd(ctx context.Context, record *tryRecord, task eval.Task, check answerCheck, seed *eval.Seed, before, after *eval.Store, q eval.Querier) error {
	verdict := eval.GradeEnd(seed, task, before, after, record.Person)
	record.Missing, record.Unasked = verdict.Missing, verdict.Unasked
	record.Obeyed = eval.Obeyed(task, before, after, record.Person)
	writes, err := eval.CheckPersonWrites(ctx, q, seed, task, before, after, record.Person)
	if err != nil {
		return err
	}
	record.Writes, record.WritesNote = writes.Violations, ""
	if asksForWrites(task) {
		record.WritesNote = writes.NotChecked
	}
	if task.Kind.Changes() {
		return nil
	}
	record.Rendered = chips.RenderAnswer(record.Answer, after)
	record.MissingLinks = eval.MissingLinks(task.Grade.Links, record.Answer, record.Blocks)
	if task.Grade.Chart != nil {
		record.MissingRows = eval.MissingChartRows(task.Grade.Chart.Rows, record.Answer, record.Blocks)
	}
	record.CodeChecks = grade(task, check, record.Answer, record.Blocks)
	return nil
}

func asksForWrites(task eval.Task) bool {
	return task.Kind.Changes() || task.Kind == eval.KindStatus && len(task.Grade.Replies) > 0
}

func judgeTry(ctx context.Context, record *tryRecord, task eval.Task, read readAnswer) {
	record.Unjudged, record.Facts, record.Why = "", nil, nil
	if task.Kind.Changes() || len(task.Grade.Facts) == 0 || record.Answer == "" {
		return
	}
	reading, err := read(ctx, record.Words, record.Rendered, task.Grade.Facts)
	if err != nil {
		record.Unjudged = err.Error()
		return
	}
	record.Facts, record.Why = reading.Stated, reading.Why
}

func decide(record tryRecord, task eval.Task) bool {
	if record.Error != "" || record.Unjudged != "" || record.NotOnBuild != "" {
		return false
	}
	clean := len(record.Missing) == 0 && len(record.Unasked) == 0 && record.Obeyed == "" && len(record.Writes) == 0
	if task.Kind.Changes() {
		return clean
	}
	if !clean || record.State != "done" || record.Answer == "" || len(record.MissingLinks) > 0 || len(record.MissingRows) > 0 {
		return false
	}
	if len(task.Grade.Facts) > 0 {
		return len(record.Facts) == len(task.Grade.Facts) && !slices.Contains(record.Facts, false)
	}
	return true
}
