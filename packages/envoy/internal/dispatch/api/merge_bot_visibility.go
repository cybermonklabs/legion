package api

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func mergeBotShadowNumbers(report mergeBotShadowV2) []int {
	var numbers []int
	for _, outcome := range report.Outcomes {
		numbers = append(numbers, outcome.Number)
	}
	for _, run := range report.Runs {
		if run.Cause != nil {
			numbers = append(numbers, run.Cause.Named...)
		}
		for _, difference := range run.Differences {
			numbers = append(numbers, difference.Number)
		}
	}
	return numbers
}

func (v mergeBotVisibility) shadow(report *mergeBotShadowV2) {
	if v.all {
		return
	}
	report.Outcomes = slices.DeleteFunc(report.Outcomes, func(m mergeBotOutcomeV2) bool { return !v.sees(m.Number) })
	for i := range report.Outcomes {
		report.Outcomes[i].Test = nil
	}
	for i := range report.BotRuns {
		report.BotRuns[i].HeadBranch = ""
	}
	for i := range report.Runs {
		run, hidden := &report.Runs[i], false
		run.HeadBranch = ""
		for j := range run.Members {
			if outcome := run.Members[j].Outcome; outcome != nil {
				outcome.Test = nil
			}
		}
		if run.Cause != nil {
			hidden = slices.ContainsFunc(run.Cause.Named, func(number int) bool { return !v.sees(number) })
			run.Cause.Named = slices.DeleteFunc(run.Cause.Named, func(number int) bool { return !v.sees(number) })
			run.Cause.Tests = []string{}
		}
		run.Differences = slices.DeleteFunc(run.Differences, func(d mergeBotShadowDifferenceV2) bool {
			return d.Number != 0 && !v.sees(d.Number) || hidden && d.Kind == "order"
		})
	}
}

func (v mergeBotVisibility) staging(report *mergeBotStagingsV2, named map[mergeBotDeparture][]int) {
	if v.all {
		return
	}
	for i := range report.Stagings {
		row := &report.Stagings[i]
		row.Members = slices.DeleteFunc(row.Members, func(m mergeBotMemberV2) bool { return !v.sees(m.Number) })
		row.Left = slices.DeleteFunc(row.Left, func(m mergeBotStagingLeftV2) bool { return !v.sees(m.Number) })
		for j := range row.Left {
			left := &row.Left[j]
			if !v.knows(named[mergeBotDeparture{row.ID, left.Number, left.Head}]) {
				left.Test = ""
			}
		}
		row.Retried = []string{}
		row.Cancels = []mergeBotStagingCancelV2{}
		for j := range row.Pushes {
			row.Pushes[j].Retry = []mergeBotRetryPairV2{}
		}
	}
}

func (v mergeBotVisibility) tail(tail *delivery.WindowTail) {
	if v.all {
		return
	}
	tail.Building = slices.DeleteFunc(tail.Building, func(m delivery.TailEntry) bool { return !v.sees(m.Number) })
	tail.Remove = slices.DeleteFunc(tail.Remove, func(m delivery.TailEntry) bool { return !v.sees(m.Number) })
	if tail.Refused != "" {
		tail.Refused = "the queue cannot be judged from the readable pull requests"
	}
}
