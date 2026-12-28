package api

import (
	"context"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotVisibility struct {
	all               bool
	numbers, observed map[int]bool
}

func (s *server) readMergeBotVisibility(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, numbers []int) (mergeBotVisibility, error) {
	visible := mergeBotVisibility{all: viewer.All || viewer.EveryProject, projects: viewer.Sees}
	if visible.all {
		return visible, nil
	}
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	pulls := make([]delivery.PullRequestKey, 0, len(numbers))
	for _, number := range numbers {
		if number > 0 {
			pulls = append(pulls, delivery.PullRequestKey{Repo: repo, Number: number})
		}
	}
	uses, err := s.readPullRequestItemUses(ctx, q, viewer, pulls)
	if err != nil {
		return visible, err
	}
	visible.numbers, visible.observed = make(map[int]bool, len(pulls)), make(map[int]bool, len(pulls))
	for i, pull := range pulls {
		visible.numbers[pull.Number] = !uses[i].Hidden && !uses[i].UnobservedKind
		visible.observed[pull.Number] = uses[i].Observed
	}
	return visible, nil
}

func (v mergeBotVisibility) sees(number int) bool {
	return v.all || number > 0 && v.numbers[number]
}

// knows reports whether the reader may read a text that names others, nil where the names are not known. A pull request
// that Dispatch holds no record of may be anyone's.
func (v mergeBotVisibility) knows(others []int) bool {
	return v.all || others != nil && !slices.ContainsFunc(others, func(number int) bool { return !v.sees(number) || !v.observed[number] })
}

// mergeBotShadowNumbers are the pull requests that the report names, but for those of its groups and queue reads: the
// store gives a reader only the ones whose every pull request it may read.
func mergeBotShadowNumbers(report mergeBotShadowV2) []int {
	var numbers []int
	for _, outcome := range report.Outcomes {
		numbers = append(numbers, outcome.Number)
	}
	for _, run := range report.Runs {
		numbers = append(numbers, mergeBotBranchNumber(run.HeadBranch))
		if run.Cause != nil {
			numbers = append(numbers, run.Cause.Named...)
		}
		for _, difference := range run.Differences {
			numbers = append(numbers, difference.Number)
		}
	}
	return numbers
}

var mergeBotQueueBranch = regexp.MustCompile(`^gh-readonly-queue/.*/pr-([1-9][0-9]*)-`)

func mergeBotBranchNumber(branch string) int {
	match := mergeBotQueueBranch.FindStringSubmatch(branch)
	if len(match) == 0 {
		return 0
	}
	number, _ := strconv.Atoi(match[1])
	return number
}

func (v mergeBotVisibility) branch(branch string) string {
	if v.all || branch == "" {
		return branch
	}
	if !v.sees(mergeBotBranchNumber(branch)) {
		return ""
	}
	return branch
}

func (v mergeBotVisibility) shadow(report *mergeBotShadowV2) {
	if v.all {
		return
	}
	report.Outcomes = slices.DeleteFunc(report.Outcomes, func(m mergeBotOutcomeV2) bool { return !v.sees(m.Number) })
	for i := range report.Runs {
		run, hidden := &report.Runs[i], false
		run.HeadBranch = v.branch(run.HeadBranch)
		if run.Cause != nil {
			hidden = slices.ContainsFunc(run.Cause.Named, func(number int) bool { return !v.sees(number) })
			run.Cause.Named = slices.DeleteFunc(run.Cause.Named, func(number int) bool { return !v.sees(number) })
			if hidden {
				run.Cause.Tests = []string{}
			}
		}
		run.Differences = slices.DeleteFunc(run.Differences, func(d mergeBotShadowDifferenceV2) bool {
			return d.Number != 0 && !v.sees(d.Number) || hidden && d.Kind == "order"
		})
	}
}

// staging leaves out of report what the reader may not see. named holds, of each departure whose test can name another
// pull request, the ones that it may name. An issue that lends its rank is in none of them: mergeBotStagingCauses gives
// the texts that can name one.
func (v mergeBotVisibility) staging(report *mergeBotStagingsV2, named map[mergeBotDeparture][]int) {
	if v.all {
		return
	}
	for i := range report.Stagings {
		row := &report.Stagings[i]
		hidden := slices.ContainsFunc(row.Members, func(m mergeBotMemberV2) bool { return !v.sees(m.Number) })
		row.Members = slices.DeleteFunc(row.Members, func(m mergeBotMemberV2) bool { return !v.sees(m.Number) })
		row.Left = slices.DeleteFunc(row.Left, func(m mergeBotStagingLeftV2) bool { return !v.sees(m.Number) })
		for j := range row.Left {
			left := &row.Left[j]
			if others, may := named[mergeBotDeparture{row.ID, left.Number, left.Head}]; may && !v.knows(others) {
				left.Test = ""
			}
		}
		if hidden {
			row.Retried = []string{}
			row.Cancels = []mergeBotStagingCancelV2{}
			for j := range row.Pushes {
				row.Pushes[j].Retry = []mergeBotRetryPairV2{}
			}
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
