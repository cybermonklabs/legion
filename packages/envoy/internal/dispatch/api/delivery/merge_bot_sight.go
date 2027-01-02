package delivery

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mergeBotUnseenRefusal = "The words of this refusal can name a pull request that you do not see."

type mergeBotSight struct {
	viewer        model.Viewer
	hidden        map[int]bool
	missesProject bool
}

func readMergeBotSight(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, ranked []mergebot.Member, numbers []int) (mergeBotSight, error) {
	numbers = slices.Clone(numbers)
	for _, pull := range ranked {
		numbers = append(numbers, pull.Number)
	}
	slices.Sort(numbers)
	sights, err := core.RepositoryPullRequestSights(ctx, q, viewer, repo, slices.Compact(numbers))
	if err != nil {
		return mergeBotSight{}, err
	}
	hidden := map[int]bool{}
	for number, sight := range sights {
		hidden[number] = sight.Hidden
	}
	return mergeBotSightOf(viewer, hidden, ranked), nil
}

func readMergeBotBatchSight(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, ranked []mergebot.Member, numbers []int) (mergeBotSight, error) {
	sight, err := readMergeBotSight(ctx, q, viewer, repo, ranked, numbers)
	if err != nil {
		return mergeBotSight{}, err
	}
	sight.missesProject, err = core.MissesProject(ctx, q, viewer)
	return sight, err
}

// readMergeBotGroupPageSight judges each pull request of a page of groups by the ranks that all the day's
// groups recorded for it, so that each page says of it what the others do.
func readMergeBotGroupPageSight(ctx context.Context, q store.Queryer, records mergebotstore.Reader, viewer model.Viewer, repo string, day time.Time, groups []mergebot.Group) (mergeBotSight, error) {
	var numbers []int
	for _, pull := range mergeBotGroupPulls(groups) {
		numbers = append(numbers, pull.Number)
	}
	slices.Sort(numbers)
	numbers = slices.Compact(numbers)
	ranked, err := readMergeBotGroupRanks(ctx, records, viewer, repo, day, numbers)
	if err != nil {
		return mergeBotSight{}, err
	}
	return readMergeBotSight(ctx, q, viewer, repo, ranked, numbers)
}

func readMergeBotGroupRanks(ctx context.Context, records mergebotstore.Reader, viewer model.Viewer, repo string, day time.Time, numbers []int) ([]mergebot.Member, error) {
	if access.SeesEveryRow(viewer) || len(numbers) == 0 {
		return nil, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	return records.DayGroupRanks(ctx, repo, day, numbers)
}

func readMergeBotJournalSight(ctx context.Context, q store.Queryer, reads core.MergeBotJournalReads, viewer model.Viewer, repo string, merges []mergebot.MergeAction, stagings []uuid.UUID) (mergeBotSight, error) {
	var numbers []int
	for _, merge := range merges {
		for _, layer := range merge.Layers {
			numbers = append(numbers, layer.Number)
		}
	}
	ranked, err := readMergeBotStagingMembers(ctx, reads, viewer, repo, stagings)
	if err != nil {
		return mergeBotSight{}, err
	}
	return readMergeBotSight(ctx, q, viewer, repo, ranked, numbers)
}

func readMergeBotStagingMembers(ctx context.Context, reads core.MergeBotJournalReads, viewer model.Viewer, repo string, stagings []uuid.UUID) ([]mergebot.Member, error) {
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	return reads.StagingMembers(ctx, repo, stagings)
}

func readMergeBotDayMembers(ctx context.Context, records mergebotstore.Reader, viewer model.Viewer, repo string, day time.Time, byEnd bool) ([]mergebot.Member, error) {
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	return records.DayStagingMembers(ctx, repo, day, byEnd)
}

func mergeBotSightOf(viewer model.Viewer, hidden map[int]bool, ranked []mergebot.Member) mergeBotSight {
	for _, pull := range ranked {
		if !mergeBotSees(viewer, pull.Rank) {
			hidden[pull.Number] = true
		}
	}
	return mergeBotSight{viewer: viewer, hidden: hidden}
}

func (s mergeBotSight) hidesBranch(branch string) bool {
	return s.missesProject && !conflicts.IsStagingRef(branch)
}

func (s mergeBotSight) refusal(merge mergebot.MergeAction) string {
	if merge.Refused != "" && slices.ContainsFunc(merge.Layers, func(layer mergebot.MergeLayer) bool { return s.hidden[layer.Number] }) {
		return mergeBotUnseenRefusal
	}
	return merge.Refused
}

func (s mergeBotSight) blankStaging(staging *mergeBotStagingV2) {
	batchHidden := slices.ContainsFunc(staging.Members, func(member mergeBotMemberV2) bool {
		return s.hidden[member.Number] || member.Number <= 0 && s.missesProject
	})
	if batchHidden {
		staging.Retried = []string{}
		for _, push := range staging.Pushes {
			for i := range push.Retry {
				push.Retry[i].Target = ""
			}
		}
		for i := range staging.Cancels {
			staging.Cancels[i].Work = ""
		}
		// A push's lost work and the jobs of its timeout name the same works as the staging's
		// cancels: each keeps its place, its run and its time, with no name.
		for i := range staging.Pushes {
			push := &staging.Pushes[i]
			for j := range push.TimedOut {
				push.TimedOut[j] = ""
			}
			if push.Cancel != nil {
				for j := range push.Cancel.Works {
					push.Cancel.Works[j].Work = ""
				}
			}
			blankMergeBotBuildRun(push.Build)
		}
		for i := range staging.MainRuns {
			blankMergeBotBuildRun(&staging.MainRuns[i].Build)
		}
	}
	for i := range staging.Left {
		left := &staging.Left[i]
		if s.hidden[left.Number] {
			left.Comment = ""
		}
		if s.hidden[left.Number] || s.hidesDeparture(left.Reason, batchHidden) {
			left.Test = ""
		}
	}
}

// blankMergeBotBuildRun empties what can name a test in a build run of a batch that holds a hidden
// pull request: its result's reason, its Jobs' lost reasons, its stored objects' names and its
// containers' end messages, which can hold the end of a container's log. The outcome, the run ids,
// the container names, their exit codes and the states stay.
func blankMergeBotBuildRun(run *mergeBotBuildRunV2) {
	if run == nil {
		return
	}
	if run.Result != nil {
		result := *run.Result
		result.Reason = ""
		run.Result = &result
	}
	for i := range run.Jobs {
		job := &run.Jobs[i]
		job.LostReason = ""
		job.Objects = slices.Clone(job.Objects)
		for j := range job.Objects {
			job.Objects[j].Name = ""
		}
		for p := range job.Pods {
			pod := &job.Pods[p]
			pod.Ended = slices.Clone(pod.Ended)
			for e := range pod.Ended {
				pod.Ended[e].Message = ""
			}
		}
	}
}

func (s mergeBotSight) hidesDeparture(reason string, batchHidden bool) bool {
	switch reason {
	case mergebot.LeftOwnFailure, mergebot.LeftConflict, mergebot.LeftLayerBelow:
		return false
	case mergebot.LeftNotReady, mergebot.LeftCheckNotProven:
		// A readiness fact and an issue's check ID come from project issues.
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
