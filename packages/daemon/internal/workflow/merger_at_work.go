package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// MergerAtWork says whether held, the merger's claim, is assigned to issue's current merging
// entry: the issue's current run stands in merging, entry is the merger's phases row entry now
// (0 where it has no row), and the claim serves that run at that entry as its own serving read
// answers it (supervise.Claim.ServingAt), which for a claim that has retired no task reads the task
// it holds. A nil claim is no claim. A claim of an earlier run, of an earlier or a later entry, and
// a merger with no positive entry are not assigned. A new version of the tree's spec waiting for a
// person holds the start of a merger that is not assigned, and no wake of one that is (the outbox's
// mergerAssigned, which both of its closed-gate sites read).
func MergerAtWork(issue record.Issue, entry int64, held *supervise.Claim) bool {
	if held == nil || issue.Phase != phase.Merging || entry <= 0 {
		return false
	}
	run, served := held.ServingAt(issue.Generation, issue.Phase)
	return run == issue.Generation && served == entry
}
