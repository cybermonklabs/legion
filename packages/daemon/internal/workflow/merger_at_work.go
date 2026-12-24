package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// MergerAtWork compares a merger's served entry with the current merge run's entry.
func MergerAtWork(issue record.Issue, entry int64, held *supervise.Claim) bool {
	if held == nil || issue.Phase != phase.Merging || entry <= 0 {
		return false
	}
	run, served := held.ServingAt(issue.Generation, issue.Phase, claim.RoleMerger)
	return run == issue.Generation && served == entry
}
