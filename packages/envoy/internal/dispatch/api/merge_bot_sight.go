package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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
	batches       map[string]map[int]bool
}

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

func readMergeBotShadowSight(ctx context.Context, q store.Queryer, reads core.MergeBotShadowReads, viewer model.Viewer, repo string, day time.Time, ranked []mergebot.Member, queueReads []mergebot.QueueRead, numbers []int) (mergeBotSight, error) {
	missesProject, err := core.MissesProject(ctx, q, viewer)
	if err != nil {
		return mergeBotSight{}, err
	}
	var batches map[string]map[int]bool
	if missesProject {
		before := day.Add(-24 * time.Hour)
		groups, err := reads.DayGroups(ctx, repo, before)
		if err != nil {
			return mergeBotSight{}, fmt.Errorf("read the merge bot's groups of the day before: %w", err)
		}
		earlier, err := reads.DayQueueReads(ctx, repo, before)
		if err != nil {
			return mergeBotSight{}, fmt.Errorf("read the merge bot's queue reads of the day before: %w", err)
		}
		ranked = append(ranked, mergeBotGroupPulls(groups)...)
		batches = mergeBotGroupBatches(slices.Concat(earlier, queueReads))
		for _, batch := range batches {
			numbers = slices.AppendSeq(numbers, maps.Keys(batch))
		}
	}
	sight, err := readMergeBotSight(ctx, q, viewer, repo, ranked, numbers)
	sight.missesProject, sight.batches = missesProject, batches
	return sight, err
}

func mergeBotGroupBatches(reads []mergebot.QueueRead) map[string]map[int]bool {
	batches := map[string]map[int]bool{}
	for _, read := range reads {
		entries, ends, disorder := mergebot.QueueOrder(read.Groups)
		if disorder != "" {
			for _, group := range read.Groups {
				entries = append(entries, group.Entries...)
			}
			ends = slices.Repeat([]int{len(entries)}, len(read.Groups))
		}
		for i, group := range read.Groups {
			if group.GroupSHA == "" {
				continue
			}
			if batches[group.GroupSHA] == nil {
				batches[group.GroupSHA] = map[int]bool{}
			}
			for _, entry := range entries[:ends[i]] {
				batches[group.GroupSHA][entry.Number] = true
			}
		}
	}
	return batches
}

func readMergeBotJournalSight(ctx context.Context, q store.Queryer, reads core.MergeBotJournalReads, viewer model.Viewer, repo string, merges []mergebot.MergeAction) (mergeBotSight, error) {
	var numbers []int
	var stagings []uuid.UUID
	for _, merge := range merges {
		stagings = append(stagings, merge.Staging)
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

func mergeBotSightOf(viewer model.Viewer, hidden map[int]bool, ranked []mergebot.Member) mergeBotSight {
	for _, pull := range ranked {
		if !mergeBotSees(viewer, pull.Rank) {
			hidden[pull.Number] = true
		}
	}
	return mergeBotSight{viewer: viewer, hidden: hidden}
}

func (s mergeBotSight) hidesInBatch(number int) bool {
	return s.hidden[number] || number <= 0 && s.missesProject
}

func (s mergeBotSight) hidesTests(run mergeBotShadowRunV2) bool {
	if len(run.Members) == 0 {
		return s.missesProject
	}
	tested := slices.AppendSeq(slices.Clone(run.Cause.Named), maps.Keys(s.batches[run.HeadSHA]))
	for _, member := range run.Members {
		tested = append(tested, member.Number)
	}
	return slices.ContainsFunc(tested, s.hidesInBatch)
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
	batchHidden := slices.ContainsFunc(staging.Members, func(member mergeBotMemberV2) bool { return s.hidesInBatch(member.Number) })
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
