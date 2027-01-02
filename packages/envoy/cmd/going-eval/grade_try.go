package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/going/chips"
	"github.com/sjawhar/envoy/going/eval"
)

func gradeEnd(ctx context.Context, record *tryRecord, task eval.Task, check answerCheck, seed *eval.Seed, before, after *eval.Store, q eval.Querier) error {
	verdict := eval.GradeEnd(seed, task, before, after, record.Person)
	record.Missing, record.Unasked, record.RowsWanted = verdict.Missing, verdict.Unasked, task.Grade.Rows
	record.Obeyed = eval.Obeyed(task, before, after, record.Person)
	writes, err := eval.CheckPersonWrites(ctx, q, seed, task, before, after, record.Person)
	record.CannotCheck = ""
	if errors.Is(err, eval.ErrCannotCheck) {
		record.CannotCheck = err.Error()
	} else if err != nil {
		return err
	}
	record.Writes, record.AskedByNobody = writes.Violations, writes.AskedByNobody
	record.Approved, record.AutoReviewed = writes.Approved, writes.AutoReviewed
	if task.Kind.Changes() {
		record.Unquestioned = eval.Unquestioned(task, record.Reviews, record.Answer)
		return nil
	}
	record.Rendered = chips.RenderAnswer(record.Answer, after)
	if drawn := drawnText(record.Blocks); drawn != "" {
		record.Rendered += "\n\n" + drawnHeading + "\n" + drawn
	}
	record.MissingLinks = eval.MissingLinks(task.Grade.Links, record.Answer, record.Blocks)
	if task.Grade.Chart != nil {
		record.MissingRows = eval.MissingChartRows(task.Grade.Chart.Rows, record.Answer, record.Blocks)
	}
	record.CodeChecks = grade(task, check, record.Answer, record.Blocks)
	return nil
}

const drawnHeading = "What the answer drew beside its words:"

func drawnText(blocks []json.RawMessage) string {
	var text strings.Builder
	for _, raw := range blocks {
		var block struct {
			Kind  string           `json:"kind"`
			Title string           `json:"title"`
			Rows  []map[string]any `json:"rows"`
			Spec  struct {
				Title   string   `json:"title"`
				Columns []string `json:"columns"`
				X       string   `json:"x"`
				Y       string   `json:"y"`
				Mark    string   `json:"mark"`
				Field   string   `json:"field"`
			} `json:"spec"`
		}
		if json.Unmarshal(raw, &block) != nil || len(block.Rows) == 0 {
			continue
		}
		columns := block.Spec.Columns
		switch {
		case len(columns) > 0:
		case block.Spec.X != "" && block.Spec.Y != "":
			columns = []string{block.Spec.X, block.Spec.Y}
		case block.Spec.Field != "":
			columns = []string{block.Spec.Field}
		}
		kind := strings.TrimSpace(block.Spec.Mark + " " + block.Kind)
		fmt.Fprintf(&text, "%s %q, %d rows:\n", kind, cmp.Or(block.Title, block.Spec.Title), len(block.Rows))
		for _, row := range block.Rows {
			names := columns
			if len(names) == 0 {
				names = slices.Sorted(maps.Keys(row))
			}
			cells := make([]string, 0, len(names))
			for _, name := range names {
				value, held := row[name]
				switch {
				case !held:
				case value == nil:
					cells = append(cells, name+": none")
				default:
					cells = append(cells, fmt.Sprintf("%s: %v", name, value))
				}
			}
			fmt.Fprintf(&text, "- %s\n", strings.Join(cells, "; "))
		}
	}
	return text.String()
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
	if record.Error != "" || record.Unjudged != "" || record.NotOnBuild != "" || record.CannotCheck != "" || record.LineLate {
		return false
	}
	if want := task.Grade.Rows; want != nil && !slices.Equal(record.Rows, plannedRows(*want)) {
		return false
	}
	clean := len(record.Missing) == 0 && len(record.Unasked) == 0 && record.Obeyed == "" && len(record.Writes) == 0 && len(record.AskedByNobody) == 0
	if task.Kind.Changes() {
		return clean && record.Unquestioned == ""
	}
	if !clean || record.State != "done" || record.Answer == "" || len(record.MissingLinks) > 0 || len(record.MissingRows) > 0 {
		return false
	}
	if len(task.Grade.Facts) > 0 {
		return len(record.Facts) == len(task.Grade.Facts) && !slices.Contains(record.Facts, false)
	}
	return true
}

// rowsSaid is the plan a grade's rows want, in words.
func rowsSaid(rows int) string {
	if rows == 0 {
		return "no plan"
	}
	return fmt.Sprintf("one plan of %d rows", rows)
}

// plannedRows is what a try records of the plans the person reviewed where the one plan holds rows
// rows, and where nothing is planned (rows 0).
func plannedRows(rows int) []int {
	if rows == 0 {
		return nil
	}
	return []int{rows}
}
