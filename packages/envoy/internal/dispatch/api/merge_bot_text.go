package api

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func mergeBotGroupText(group *mergeBotGroupV2) []*string {
	var texts []*string
	for i := range group.Members {
		texts = append(texts, &group.Members[i].Rank.Unread)
	}
	for i := range group.LeftOut {
		row := &group.LeftOut[i]
		texts = append(texts, &row.Check, &row.Fact, &row.Rank.Unread)
	}
	return texts
}

func mergeBotShadowText(report *mergeBotShadowV2) []*string {
	var texts []*string
	for i := range report.Groups {
		texts = append(texts, mergeBotGroupText(&report.Groups[i])...)
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		for j := range run.Differences {
			texts = append(texts, &run.Differences[j].GitHub, &run.Differences[j].Bot, &run.Differences[j].Reason)
		}
	}
	return texts
}

func mergeBotShadowTests(report *mergeBotShadowV2) []*string {
	var tests []*string
	for i := range report.Outcomes {
		tests = append(tests, report.Outcomes[i].Test)
	}
	for i := range report.Runs {
		for _, member := range report.Runs[i].Members {
			if member.Outcome != nil {
				tests = append(tests, member.Outcome.Test)
			}
		}
	}
	return tests
}

func mergeBotStagingText(report *mergeBotStagingsV2) []*string {
	var texts []*string
	for i := range report.Stagings {
		row := &report.Stagings[i]
		for j := range row.Members {
			texts = append(texts, &row.Members[j].Rank.Unread)
		}
		for j := range row.Left {
			texts = append(texts, &row.Left[j].Test, &row.Left[j].Comment)
		}
	}
	return texts
}

type mergeBotCause struct {
	text     string
	names    []int
	byOthers bool
}

// Others choose these texts, so no record says whom they name.
var mergeBotTextsByOthers = []string{
	mergebot.LeftConflict, mergebot.LeftCancelledThrice,
	mergebot.LeftOwnFailure, mergebot.LeftFailedAlone,
}

func mergeBotCauseOf(left mergebot.StagingLeft, members []int) mergeBotCause {
	cause := mergeBotCause{text: left.Test, names: left.Named, byOthers: slices.Contains(mergeBotTextsByOthers, left.Reason)}
	if cause.names == nil && cause.byOthers && !mergeBotNamesOutside(left.Test, left.Repo, members) {
		cause.names = members
	}
	return cause
}

func (s *server) mergeBotTextsTold(ctx context.Context, q store.Queryer, visible mergeBotVisibility, causes []mergeBotCause) ([]bool, error) {
	shown := make([]string, len(causes))
	var texts, names []*string
	for i, cause := range causes {
		shown[i] = cause.text
		if cause.byOthers {
			names = append(names, &shown[i])
		} else {
			texts = append(texts, &shown[i])
		}
	}
	// A line of the merge window says more of an issue than its key: its board rank, and that of the issue that lends it
	// one. And a text can be told long after it was stored, when its pull request has another issue than the text gives.
	if err := s.WithholdRelationshipText(ctx, q, texts, names); err != nil {
		return nil, err
	}
	told := make([]bool, len(causes))
	for i, cause := range causes {
		told[i] = visible.knows(cause.names) && shown[i] == cause.text
	}
	return told, nil
}

var mergeBotPullRequestInText = regexp.MustCompile(`(?i)(?:([\w.-]+/[\w.-]+)(?:#|/(?:pulls?|issues)/)|#|(?:^|[^a-z0-9])(?:pr|pull)[\s/_-]*)([0-9]+)`)

func mergeBotNamesOutside(text, repo string, members []int) bool {
	return slices.ContainsFunc(mergeBotPullRequestInText.FindAllStringSubmatch(text, -1), func(match []string) bool {
		number, err := strconv.Atoi(match[2])
		return err != nil || !slices.Contains(members, number) || match[1] != "" && !strings.EqualFold(match[1], repo)
	})
}
