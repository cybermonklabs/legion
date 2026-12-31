package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// mergeBotSight holds the numbers of an answer's pull requests that its reader does not see: the ones
// that core.PullRequestSight hides and the ones whose rank, as the merge bot recorded it, is that of
// an issue the reader does not see.
type mergeBotSight struct {
	viewer        model.Viewer
	hidden        map[int]bool
	missesProject bool
}

// readMergeBotSight reads what of repo's ranked pull requests, and of the ones that numbers names
// without a rank, viewer does not see.
func readMergeBotSight(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, ranked []mergebot.Member, numbers []int) (mergeBotSight, error) {
	numbers = slices.Clone(numbers)
	for _, pull := range ranked {
		numbers = append(numbers, pull.Number)
	}
	slices.Sort(numbers)
	sights, err := core.PullRequestSights(ctx, q, viewer, repo, slices.Compact(numbers))
	if err != nil {
		return mergeBotSight{}, err
	}
	hidden := map[int]bool{}
	for number, sight := range sights {
		hidden[number] = sight.Hidden
	}
	sight := mergeBotSightOf(viewer, hidden, ranked)
	sight.missesProject, err = core.MissesProject(ctx, q, viewer)
	return sight, err
}

func mergeBotSightOf(viewer model.Viewer, hidden map[int]bool, ranked []mergebot.Member) mergeBotSight {
	for _, pull := range ranked {
		if !mergeBotSees(viewer, pull.Rank) {
			hidden[pull.Number] = true
		}
	}
	return mergeBotSight{viewer: viewer, hidden: hidden}
}

// hides reports whether an entry of a batch is a pull request that the reader does not see, or can be
// one: GitHub did not name the entry whose number is 0.
func (s mergeBotSight) hides(number int) bool {
	return s.hidden[number] || number <= 0 && s.missesProject
}

// hidesTests reports whether a run's failed tests can be those of a pull request that the reader does
// not see: one that the run's cause names or, where it names none, one of the batch. A batch that no
// queue read holds can have one.
func (s mergeBotSight) hidesTests(named []int, batch []mergeBotShadowMemberV2) bool {
	if len(named) > 0 {
		return slices.ContainsFunc(named, s.hides)
	}
	if len(batch) == 0 {
		return s.missesProject
	}
	return slices.ContainsFunc(batch, func(member mergeBotShadowMemberV2) bool { return s.hides(member.Number) })
}

// hidesDeparture reports whether the words of a departure can be those of a pull request that the
// reader does not see, though its own one is visible. The first three reasons speak of that one alone.
// The merge window's line on one that was not ready can name any pull request and its issue, and every
// other reason gives each member the words of the whole batch.
func (s mergeBotSight) hidesDeparture(reason string, batchHidden bool) bool {
	switch reason {
	case mergebot.LeftOwnFailure, mergebot.LeftConflict, mergebot.LeftLayerBelow:
		return false
	case mergebot.LeftNotReady:
		return s.missesProject
	}
	return batchHidden
}

func mergeBotSees(viewer model.Viewer, rank mergewindow.DeliveryRank) bool {
	if rank.IssueKey == "" && rank.Project == "" {
		return true
	}
	return viewer.All || slices.Contains(viewer.Sees, rank.Project)
}

func mergeBotGroupPulls(groups []mergebot.Group) []mergebot.Member {
	var pulls []mergebot.Member
	for _, group := range groups {
		pulls = append(pulls, group.Members...)
		for _, left := range group.LeftOut {
			pulls = append(pulls, mergebot.Member{Number: left.Number, Head: left.Head, Rank: left.Rank})
		}
	}
	return pulls
}
