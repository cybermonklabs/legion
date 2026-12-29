package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotVisibility struct {
	all               bool
	numbers, observed map[int]bool
}

func mergeBotReadsEveryProject(viewer model.Viewer) bool { return viewer.All || viewer.EveryProject }

func (s *server) readMergeBotVisibility(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, numbers []int) (mergeBotVisibility, error) {
	visible := mergeBotVisibility{all: mergeBotReadsEveryProject(viewer)}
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
