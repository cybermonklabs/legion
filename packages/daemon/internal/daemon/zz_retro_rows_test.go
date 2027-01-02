package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type retroRowsRating struct {
	read   bool
	rating *int
	reason *string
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
	steps, err := k.r.readStepsOf(k.r.key)
	if err != nil {
		k.note("ROWS the step records of the old release are unread: %v", err)
		return nil, nil
	}
	for _, task := range steps.Tasks {
		for _, step := range task.Steps {
			if step.Kind != "retro" {
				continue
			}
			text, _ := json.Marshal(step)
			k.note("ROWS the step record of the old retro, task %s, as Dispatch serves it after the move: %.900s", task.Task, text)
			retroRowsOld.rating, retroRowsOld.reason = step.Rating, step.RatingReason
		}
	}
	return retroRowsOld.rating, retroRowsOld.reason
}

func (k *lineTake) retroRows(when string) {
	var old lineRun
	var steps []string
	var ended []lineRun
	for _, run := range k.runs {
		switch {
		case run.Kind == "retro":
			old = run
		case run.Kind == "step" && run.Run == "ended":
			ended = append(ended, run)
			steps = append(steps, run.Role+" "+run.Task+" "+run.ID)
		}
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

	finished := got != nil && got.Report != nil && got.Current && (slot == nil || !slot.LaunchReady)
	name := "row1-stays-finished"
	if k.stands == "reopened" {
		name = "row2-stays-finished"
	}
	k.check(name, finished, "%s: an attempt %t, a report %t, current %t, its task launch ready %t", when,
		got != nil, got != nil && got.Report != nil, got != nil && got.Current, slot != nil && slot.LaunchReady)

	var inputs []string
	source := false
	if got != nil {
		for _, input := range got.Inputs {
			inputs = append(inputs, input.Attempt)
			source = source || slices.ContainsFunc(ended, func(r lineRun) bool { return r.ID == input.Attempt })
		}
	}
	serves := "none"
	if slot != nil {
		serves = retroRowsText(slot.Serves)
		if slot.Serves != nil {
			source = source || slices.ContainsFunc(ended, func(r lineRun) bool { return r.Task != "" && strings.HasSuffix(*slot.Serves, "/"+r.Task) })
		}
	}
	taskKey := ""
	if got != nil {
		taskKey = got.TaskKey
	}
	k.check("row3-original-attempt-and-source", got != nil && source, "%s: the old retro %s is an attempt %t, task %q; its inputs %q; its task serves %s; the old ended steps %q",
		when, old.ID, got != nil, taskKey, inputs, serves, steps)

	var rating *int
	var reason *string
	if got != nil && got.Report != nil {
		rating, reason = got.Report.Facts.Rating, got.Report.Facts.RatingReason
	}
	k.check("row4-rating-kept", oldRating != nil && rating != nil && *rating == *oldRating && retroRowsText(reason) == retroRowsText(oldReason),
		"%s: the old release's step record holds the rating %s, %s; Dispatch's attempt holds %s, %s", when,
		retroRowsNumber(oldRating), retroRowsText(oldReason), retroRowsNumber(rating), retroRowsText(reason))

	if when == "at the end" {
		switch k.stands {
		case "merge", "retroopen":
			closed := k.closed()
			k.check("row5-close-released", closed != "", "the close after the merge: %q; CI failures %d", closed, len(view.CIFailures))
		case "reopened":
			k.note("ROWS row5 of generation 1: its merge and its close came before the move; at the end Dispatch holds %d CI failures, open %t, status %q",
				len(view.CIFailures), view.Open, view.Status)
		}
	}

	k.check("row6-no-second-retro", len(others) == 0 && len(asked) == 0, "%s: other retro attempts %q; retro tasks asked %q", when, others, asked)
}
