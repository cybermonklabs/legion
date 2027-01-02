package delivery

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readMergeBotDepartureSight(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, ranked []mergebot.Member, departures ...mergebot.StagingLeft) (mergeBotSight, error) {
	var numbers []int
	var texts []string
	for _, left := range departures {
		numbers = append(append(numbers, left.Number), left.Named...)
		texts = append(texts, left.Test, left.Detail)
	}
	sight, err := readMergeBotBatchSight(ctx, q, viewer, repo, ranked, numbers)
	if err != nil {
		return mergeBotSight{}, err
	}
	sight.namesHiddenIssue, err = core.TextsNamingHiddenIssues(ctx, q, viewer, texts)
	return sight, err
}

func (s mergeBotSight) tellsCause(left mergebot.StagingLeft, members []mergebot.Member) bool {
	if !s.missesProject {
		return true
	}
	named := mergeBotNamedIn(left, members)
	return named != nil && !slices.ContainsFunc(append([]int{left.Number}, named...), func(number int) bool {
		hidden, known := s.hidden[number]
		return hidden || !known
	}) && !s.namesHiddenIssue(left.Test) && !s.namesHiddenIssue(left.Detail)
}

func mergeBotNamedIn(left mergebot.StagingLeft, members []mergebot.Member) []int {
	switch left.Reason {
	case mergebot.LeftCheckNotProven:
		return []int{}
	case mergebot.LeftOwnFailure, mergebot.LeftFailedAlone, mergebot.LeftConflict, mergebot.LeftCancelledThrice:
		if left.Named != nil {
			return left.Named
		}
		var staged []int
		for _, member := range members {
			staged = append(staged, member.Number)
		}
		if mergeBotNamesOutside(left.Test, left.Repo, staged) {
			return nil
		}
		return staged
	}
	return left.Named
}

var mergeBotPullRequestInText = regexp.MustCompile(`(?i)(?:([\w.-]+/[\w.-]+)(?:#|/(?:pulls?|issues)/)|#|(?:^|[^a-z0-9])(?:pr|pull)[\s/_-]*)([0-9]+)`)

func mergeBotNamesOutside(text, repo string, staged []int) bool {
	return slices.ContainsFunc(mergeBotPullRequestInText.FindAllStringSubmatch(text, -1), func(match []string) bool {
		number, err := strconv.Atoi(match[2])
		return err != nil || !slices.Contains(staged, number) || match[1] != "" && !strings.EqualFold(match[1], repo)
	})
}
