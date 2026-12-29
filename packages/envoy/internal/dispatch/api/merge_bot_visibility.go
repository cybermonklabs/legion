package api

import (
	"context"
	"regexp"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) readMergeBotRepositoryVisible(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string) (bool, error) {
	if viewer.All || viewer.EveryProject {
		return true, nil
	}
	var use refs.RepositoryUse
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsRepositoryReferences, func(metadata store.Queryer) error {
		var err error
		use, err = refs.ReadRepositoryUse(ctx, metadata, repo, viewer.Sees)
		return err
	})
	return !use.Hidden(), err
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

// mergeBotQueueBranch takes a queue's branch as a workflow run names it, and as the merge group's event does.
var mergeBotQueueBranch = regexp.MustCompile(`^(?:refs/heads/)?gh-readonly-queue/.*/pr-([1-9][0-9]*)-`)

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

func (v mergeBotVisibility) hidden(number int) bool {
	return number > 0 && !v.sees(number)
}

func (v mergeBotVisibility) shadow(report *mergeBotShadowV2) {
	if v.all {
		return
	}
	report.Outcomes = slices.DeleteFunc(report.Outcomes, func(outcome mergeBotOutcomeV2) bool { return !v.sees(outcome.Number) })
	report.Runs = slices.DeleteFunc(report.Runs, func(run mergeBotShadowRunV2) bool {
		return v.hidden(mergeBotBranchNumber(run.HeadBranch)) ||
			run.Cause != nil && slices.ContainsFunc(run.Cause.Named, func(number int) bool { return !v.sees(number) }) ||
			slices.ContainsFunc(run.Differences, func(difference mergeBotShadowDifferenceV2) bool { return v.hidden(difference.Number) })
	})
}

// staging leaves out of report what the reader may not see. named holds, of each departure whose test can name another
// pull request, the ones that it may name. An issue that lends its rank is in none of them: mergeBotStagingCauses gives
// the texts that can name one.
func (v mergeBotVisibility) staging(report *mergeBotStagingsV2, named map[mergeBotDeparture][]int) {
	if v.all {
		return
	}
	report.Stagings = slices.DeleteFunc(report.Stagings, func(staging mergeBotStagingV2) bool {
		return slices.ContainsFunc(staging.Members, func(member mergeBotMemberV2) bool { return !v.sees(member.Number) }) ||
			slices.ContainsFunc(staging.Left, func(left mergeBotStagingLeftV2) bool { return !v.sees(left.Number) })
	})
	for i := range report.Stagings {
		row := &report.Stagings[i]
		for j := range row.Left {
			left := &row.Left[j]
			if others, may := named[mergeBotDeparture{row.ID, left.Number, left.Head}]; may && !v.knows(others) {
				left.Test = ""
			}
		}
	}
}

func readableMergeBotStagings(ctx context.Context, q store.Queryer, repo string, ids []string) (map[string]bool, error) {
	visible := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return visible, nil
	}
	rows, err := q.Query(ctx, `select id::text from merge_bot_stagings where repo=$1 and id=any($2::text[]::uuid[])`, repo, ids)
	if err != nil {
		return nil, err
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range read {
		visible[id] = true
	}
	return visible, err
}

func projectMergeBotStagingPointers(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, report *mergeBotStagingsV2) error {
	if viewer.All || viewer.EveryProject {
		return nil
	}
	var groupIDs []uuid.UUID
	var parentIDs []string
	for _, staging := range report.Stagings {
		if staging.GroupID != "" {
			id, err := uuid.Parse(staging.GroupID)
			if err != nil {
				return err
			}
			groupIDs = append(groupIDs, id)
		}
		if staging.HalfOf != nil {
			parentIDs = append(parentIDs, *staging.HalfOf)
		}
	}
	groups, _, err := mergebotstore.ReadBatchReferences(ctx, q, repo, groupIDs, nil)
	if err != nil {
		return err
	}
	parents, err := readableMergeBotStagings(ctx, q, repo, parentIDs)
	if err != nil {
		return err
	}
	for i := range report.Stagings {
		staging := &report.Stagings[i]
		if !groups[staging.GroupID] {
			staging.GroupID = ""
		}
		if staging.HalfOf != nil && !parents[*staging.HalfOf] {
			staging.HalfOf = nil
		}
	}
	return nil
}

func projectMergeBotOutcomePointers(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, report *mergeBotShadowV2) error {
	if viewer.All || viewer.EveryProject {
		return nil
	}
	var outcomes []*mergeBotOutcomeV2
	for i := range report.Outcomes {
		outcomes = append(outcomes, &report.Outcomes[i])
	}
	for i := range report.Runs {
		for j := range report.Runs[i].Members {
			if outcome := report.Runs[i].Members[j].Outcome; outcome != nil {
				outcomes = append(outcomes, outcome)
			}
		}
	}
	var ids []uuid.UUID
	var heads []string
	for _, outcome := range outcomes {
		if outcome.GroupID != nil {
			id, err := uuid.Parse(*outcome.GroupID)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if outcome.GroupSHA != nil {
			heads = append(heads, *outcome.GroupSHA)
		}
	}
	groups, queues, err := mergebotstore.ReadBatchReferences(ctx, q, repo, ids, heads)
	if err != nil {
		return err
	}
	for _, outcome := range outcomes {
		if outcome.GroupID != nil && !groups[*outcome.GroupID] {
			outcome.GroupID = nil
		}
		if outcome.GroupSHA == nil || !queues[*outcome.GroupSHA] {
			outcome.GroupSHA = nil
			outcome.Run = nil
		}
	}
	return nil
}
