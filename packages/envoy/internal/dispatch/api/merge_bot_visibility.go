package api

import (
	"context"
	"regexp"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotVisibility struct {
	all     bool
	numbers map[int]bool
}

func (s *server) readMergeBotVisibility(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, numbers []int) (mergeBotVisibility, error) {
	visible := mergeBotVisibility{all: viewer.All || viewer.EveryProject}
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
	visible.numbers = make(map[int]bool, len(pulls))
	for i, pull := range pulls {
		visible.numbers[pull.Number] = !uses[i].Hidden && !uses[i].UnobservedKind
	}
	return visible, nil
}

func (v mergeBotVisibility) sees(number int) bool {
	return v.all || number > 0 && v.numbers[number]
}

func (v mergeBotVisibility) group(group mergebot.Group) mergebot.Group {
	if v.all {
		return group
	}
	group.Members = slices.DeleteFunc(slices.Clone(group.Members), func(m mergebot.Member) bool { return !v.sees(m.Number) })
	group.LeftOut = slices.Clone(group.LeftOut)
	for i := range group.LeftOut {
		if !v.sees(group.LeftOut[i].Behind) {
			group.LeftOut[i].Behind = 0
		}
	}
	group.LeftOut = slices.DeleteFunc(group.LeftOut, func(m mergebot.LeftOut) bool { return !v.sees(m.Number) })
	return group
}

func mergeBotGroupNumbers(groups []mergebot.Group) []int {
	var numbers []int
	for _, group := range groups {
		for _, member := range group.Members {
			numbers = append(numbers, member.Number)
		}
		for _, left := range group.LeftOut {
			numbers = append(numbers, left.Number, left.Behind)
		}
	}
	return numbers
}

func mergeBotShadowNumbers(report mergeBotShadowV2) []int {
	var numbers []int
	for _, group := range report.Groups {
		for _, member := range group.Members {
			numbers = append(numbers, member.Number)
		}
		for _, left := range group.LeftOut {
			numbers = append(numbers, left.Number, left.Behind)
		}
	}
	for _, read := range report.QueueReads {
		for _, group := range read.Groups {
			for _, entry := range group.Entries {
				numbers = append(numbers, entry.Number)
			}
		}
	}
	for _, outcome := range report.Outcomes {
		numbers = append(numbers, outcome.Number)
	}
	for _, run := range report.Runs {
		numbers = append(numbers, mergeBotBranchNumber(run.HeadBranch))
		for _, member := range run.Members {
			numbers = append(numbers, member.Number)
		}
		numbers = append(numbers, run.BotMembers...)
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
	for i := range report.Groups {
		group := &report.Groups[i]
		group.Members = slices.DeleteFunc(group.Members, func(m mergeBotMemberV2) bool { return !v.sees(m.Number) })
		group.LeftOut = slices.DeleteFunc(group.LeftOut, func(m mergeBotLeftOutV2) bool { return !v.sees(m.Number) })
		for j := range group.LeftOut {
			if !v.sees(group.LeftOut[j].Behind) {
				group.LeftOut[j].Behind = 0
			}
		}
	}
	for i := range report.QueueReads {
		for j := range report.QueueReads[i].Groups {
			group := &report.QueueReads[i].Groups[j]
			group.Entries = slices.DeleteFunc(group.Entries, func(m mergeBotQueueEntryV2) bool { return !v.sees(m.Number) })
		}
	}
	report.Outcomes = slices.DeleteFunc(report.Outcomes, func(m mergeBotOutcomeV2) bool { return !v.sees(m.Number) })
	for i := range report.Runs {
		run := &report.Runs[i]
		hidden := slices.ContainsFunc(run.Members, func(m mergeBotShadowMemberV2) bool { return !v.sees(m.Number) }) ||
			slices.ContainsFunc(run.BotMembers, func(number int) bool { return !v.sees(number) })
		run.Members = slices.DeleteFunc(run.Members, func(m mergeBotShadowMemberV2) bool { return !v.sees(m.Number) })
		run.BotMembers = slices.DeleteFunc(run.BotMembers, func(number int) bool { return !v.sees(number) })
		run.HeadBranch = v.branch(run.HeadBranch)
		if run.Cause != nil {
			hidden = hidden || slices.ContainsFunc(run.Cause.Named, func(number int) bool { return !v.sees(number) })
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

func (v mergeBotVisibility) staging(report *mergeBotStagingsV2) {
	if v.all {
		return
	}
	for i := range report.Stagings {
		row := &report.Stagings[i]
		hidden := slices.ContainsFunc(row.Members, func(m mergeBotMemberV2) bool { return !v.sees(m.Number) })
		row.Members = slices.DeleteFunc(row.Members, func(m mergeBotMemberV2) bool { return !v.sees(m.Number) })
		row.Left = slices.DeleteFunc(row.Left, func(m mergeBotStagingLeftV2) bool { return !v.sees(m.Number) })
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
