package blockers

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func finished(rows map[string]Row, key string) bool {
	row, ok := rows[key]
	return ok && (row.Status == record.DoneStatus || row.confirmedMerge())
}

func (row Row) confirmedMerge() bool {
	return row.Merge != nil && row.Merge.Seq == row.Seq && workMerged(row.Merge)
}

func workMerged(merge *record.BlockerMerge) bool {
	if !merge.HistoryKnown {
		return false
	}
	if merge.Planned == nil {
		return branchMerged(merge, "")
	}
	for _, branch := range merge.Planned {
		if branch == "" || !branchMerged(merge, branch) {
			return false
		}
	}
	return merge.Repo != "" && len(merge.Planned) != 0
}

func branchMerged(merge *record.BlockerMerge, branch string) bool {
	merged := false
	for _, pull := range merge.Pulls {
		of, may := ofPlanned(merge, branch, pull)
		if !may {
			continue
		}
		switch pull.State {
		case record.PullRequestClosed:
		case record.PullRequestMerged:
			if !of || pull.Base == "" || pull.DefaultBranch == "" || pull.MergedAt.IsZero() {
				return false
			}
			merged = merged || pull.Base == pull.DefaultBranch && !pull.MergedAt.Before(merge.ReopenedAt)
		default:
			return false
		}
	}
	return merged
}

func ofPlanned(merge *record.BlockerMerge, branch string, pull record.BlockerPull) (of, may bool) {
	if pull.Repo != "" && pull.HeadRepo != "" && !strings.EqualFold(pull.Repo, pull.HeadRepo) {
		return false, false
	}
	if branch == "" {
		return pull.Repo != "" && pull.HeadRepo != "" && pull.Branch != "", true
	}
	matchesRepo := func(repo string) bool {
		return repo != "" && (strings.EqualFold(repo, merge.Repo) || strings.EqualFold(repo, merge.Partner))
	}
	base, head := matchesRepo(pull.Repo), matchesRepo(pull.HeadRepo)
	branchMatches := pull.Branch == branch
	return base && head && branchMatches && pull.Branch != "",
		(base || pull.Repo == "") && (head || pull.HeadRepo == "") && (branchMatches || pull.Branch == "")
}
