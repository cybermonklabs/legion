package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type retroRowsRating struct {
	read       bool
	rating     *int
	reason     *string
	generation uint64
	records    map[string]stepRecordRead
}

var retroRowsOld retroRowsRating

func retroRowsText(text *string) string {
	if text == nil {
		return "none"
	}
	return strconv.Quote(*text)
}

func retroRowsNumber(number *int) string {
	if number == nil {
		return "none"
	}
	return strconv.Itoa(*number)
}

func (k *lineTake) oldRetroRating() (*int, *string) {
	if retroRowsOld.read {
		return retroRowsOld.rating, retroRowsOld.reason
	}
	retroRowsOld.read = true
	retroRowsOld.records = map[string]stepRecordRead{}
	steps, err := k.r.readStepsOf(k.r.key)
	if err != nil {
		k.note("ROWS the step records of the old release are unread: %v", err)
		return nil, nil
	}
	for _, task := range steps.Tasks {
		for _, step := range task.Steps {
			retroRowsOld.records[step.ID] = step
			if step.Kind != "retro" {
				continue
			}
			text, _ := json.Marshal(step)
			k.note("ROWS the step record of the old retro, task %s, as Dispatch serves it after the move: %.900s", task.Task, text)
			retroRowsOld.rating, retroRowsOld.reason, retroRowsOld.generation = step.Rating, step.RatingReason, step.Generation
		}
	}
	return retroRowsOld.rating, retroRowsOld.reason
}

func (k *lineTake) retroRows(when string) {
	var old lineRun
	for _, run := range k.runs {
		if run.Kind == "retro" {
			old = run
		}
	}
	if old.ID == "" && k.stands == "ownnamestep" {
		k.note("ROWS %s: the old release had no retro; its runs are %+v", when, k.runs)
		return
	}
	if old.ID == "" {
		k.cannotSay("rows-old-retro", "%s: the old release left no retro run: %+v", when, k.runs)
		return
	}
	oldRating, oldReason := k.oldRetroRating()
	view := k.view()
	var got *dispatch.WorkflowAttempt
	var all, others []string
	for i := range view.Attempts {
		attempt := &view.Attempts[i]
		all = append(all, fmt.Sprintf("%s %s role %s report %t current %t launches %d", attempt.TaskKey, attempt.ID, attempt.Definition.Role, attempt.Report != nil, attempt.Current, len(attempt.Launches)))
		if attempt.ID == old.ID {
			got = attempt
			continue
		}
		if attempt.Definition.Role == "retro" || strings.HasPrefix(attempt.TaskKey, "generated/retro/") {
			others = append(others, fmt.Sprintf("%s %s with a report %t and %d launches", attempt.TaskKey, attempt.ID, attempt.Report != nil, len(attempt.Launches)))
		}
	}
	var slot *dispatch.WorkflowTaskSlot
	var asked []string
	for i := range view.Tasks {
		task := &view.Tasks[i]
		if got != nil && task.Key == got.TaskKey {
			slot = task
			continue
		}
		if (task.Role == "retro" || strings.HasPrefix(task.Key, "generated/retro/")) && (task.Ready || task.LaunchReady) {
			asked = append(asked, fmt.Sprintf("%s ready %t, launch ready %t, serves %s", task.Key, task.Ready, task.LaunchReady, retroRowsText(task.Serves)))
		}
	}
	attemptText, _ := json.Marshal(got)
	slotText, _ := json.Marshal(slot)
	k.note("ROWS %s: the old retro run %s was %s; Dispatch holds it as %.2500s; its task %.1200s; every attempt %q", when, old.ID, old.Run, attemptText, slotText, all)

	open := old.Run == "open"
	finished := got != nil && got.Report != nil && got.Current && (slot == nil || !slot.LaunchReady)
	name := "row1-stays-finished"
	if k.stands == "reopened" {
		name = "row2-stays-finished"
	}
	if open {
		k.note("ROWS %s: the old retro was open: an attempt %t, a report %t, current %t, its task launch ready %t", when,
			got != nil, got != nil && got.Report != nil, got != nil && got.Current, slot != nil && slot.LaunchReady)
	} else if k.row.store == "reopenedretro" {
		record := retroRowsOld.records[old.ID]
		k.check("row2-stopped-stays-historical", record.Result == "stopped" && record.Rating == nil && (got == nil || got.Report == nil && len(got.Launches) == 0) && (slot == nil || !slot.LaunchReady),
			"%s: the step has the result %q and the rating %s; an attempt %t, a report %t, its task launch ready %t", when,
			record.Result, retroRowsNumber(record.Rating), got != nil, got != nil && got.Report != nil, slot != nil && slot.LaunchReady)
	} else {
		k.check(name, finished, "%s: an attempt %t, a report %t, current %t, its task launch ready %t", when,
			got != nil, got != nil && got.Report != nil, got != nil && got.Current, slot != nil && slot.LaunchReady)
	}

	var inputs []string
	if got != nil {
		for _, input := range got.Inputs {
			inputs = append(inputs, input.Attempt)
		}
	}
	leads := func(generation uint64) (bool, []string) {
		var said []string
		ok := false
		for _, id := range inputs {
			record, found := retroRowsOld.records[id]
			if !found {
				said = append(said, id+": no step record of the old release")
				continue
			}
			var merge *stepRecordRead
			for _, other := range retroRowsOld.records {
				if other.Kind == "merge" && other.Task == record.Task && other.Generation == generation {
					merge = &other
				}
			}
			samePull := merge != nil && record.PullRequest != nil && merge.PullRequest != nil && *record.PullRequest == *merge.PullRequest
			sameCommit := merge != nil && record.EndCommit != nil && (merge.StartCommit != nil && *merge.StartCommit == *record.EndCommit || merge.EndCommit != nil && *merge.EndCommit == *record.EndCommit)
			hit := record.Kind == "step" && record.Result == "passed" && record.Generation == generation && merge != nil && (samePull || sameCommit)
			ok = ok || hit
			said = append(said, fmt.Sprintf("%s: %s %s of task %s, generation %d, result %q, pull %s, end commit %s; merge of generation %d found %t, same pull %t, same commit %t",
				id, record.Kind, record.Role, record.Task, record.Generation, record.Result, retroRowsNumber(record.PullRequest), retroRowsText(record.EndCommit), generation, merge != nil, samePull, sameCommit))
		}
		return ok, said
	}
	taskKey := ""
	if got != nil {
		taskKey = got.TaskKey
	}
	original, said := leads(retroRowsOld.generation)
	source := k.check
	if k.row.store == "reopenedretro" {
		source = func(name string, _ bool, format string, args ...any) {
			k.note("ROWS "+name+" is not asked of a stopped retro: "+format, args...)
		}
	}
	source("row3-original-attempt-and-source", got != nil && original, "%s: the old retro %s of generation %d is an attempt %t, task %q; its inputs lead to %q",
		when, old.ID, retroRowsOld.generation, got != nil, taskKey, said)
	var producers []stepRecordRead
	for _, record := range retroRowsOld.records {
		if record.Kind == "step" && record.Role == "implementer" && record.Result == "passed" && record.Generation == retroRowsOld.generation && record.StartedAt != nil {
			producers = append(producers, record)
		}
	}
	slices.SortFunc(producers, func(a, b stepRecordRead) int { return a.StartedAt.Compare(*b.StartedAt) })
	if n := len(producers); n > 1 {
		var made []string
		for _, one := range producers {
			made = append(made, fmt.Sprintf("%s started %s, end commit %s, pull %s, an input %t", one.ID, one.StartedAt.Format(time.RFC3339Nano), retroRowsText(one.EndCommit), retroRowsNumber(one.PullRequest), slices.Contains(inputs, one.ID)))
		}
		earlier := slices.ContainsFunc(producers[:n-1], func(one stepRecordRead) bool { return slices.Contains(inputs, one.ID) })
		if k.row.store == "retrosame" {
			chosen := slices.ContainsFunc(producers, func(one stepRecordRead) bool { return slices.Contains(inputs, one.ID) })
			k.check("row3-order-chooses-no-producer", !chosen, "%s: %d finished producers at one commit %q; inputs %q", when, n, made, inputs)
			k.check("row3-both-producers-stay", n == 2, "%s: %q", when, made)
		} else {
			k.check("row3-source-is-the-last-producer", slices.Contains(inputs, producers[n-1].ID) && !earlier, "%s: %d finished producers in their order %q; inputs %q", when, n, made, inputs)
		}
	}
	other, otherSaid := leads(retroRowsOld.generation + 1)
	k.check("row3-negative-other-generation", !other, "%s: the same inputs checked against generation %d must not match: %t, %q", when, retroRowsOld.generation+1, other, otherSaid)

	var rating *int
	var reason *string
	if got != nil && got.Report != nil {
		rating, reason = got.Report.Facts.Rating, got.Report.Facts.RatingReason
	}
	if !open && k.row.store != "reopenedretro" {
		k.check("row4-rating-kept", oldRating != nil && rating != nil && *rating == *oldRating && retroRowsText(reason) == retroRowsText(oldReason),
			"%s: the old release's step record holds the rating %s, %s; Dispatch's attempt holds %s, %s", when,
			retroRowsNumber(oldRating), retroRowsText(oldReason), retroRowsNumber(rating), retroRowsText(reason))
	}

	if when == "at the end" {
		switch k.stands {
		case "merge", "retroopen", "retrolive", "retroqueued", "ownnameboth", "retromerged":
			closed := k.closed()
			k.check("row5-close-released", closed != "", "the close after the merge: %q; CI failures %d", closed, len(view.CIFailures))
		case "reopened":
			k.note("ROWS row5 of generation 1: its merge and its close came before the move; at the end Dispatch holds %d CI failures, open %t, status %q",
				len(view.CIFailures), view.Open, view.Status)
		}
	}

	k.check("row6-no-second-retro", len(others) == 0 && len(asked) == 0, "%s: other retro attempts %q; retro tasks asked %q", when, others, asked)
}
