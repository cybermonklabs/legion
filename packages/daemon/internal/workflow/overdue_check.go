package workflow

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// UnpassedChecksOfMerge lists the checks Dispatch could judge at the given merge without finding a standing pass.
func UnpassedChecksOfMerge(repository *string, checks []dispatch.CheckBlock, pull dispatch.WorkflowPull) []string {
	var unpassed []string
	for _, check := range checks {
		if check.When != dispatch.CheckAfterMerge && check.When != dispatch.CheckDefaultBranch {
			continue
		}
		switch check.PassStands.Reason {
		case dispatch.PassStandsReasonNoResult, dispatch.PassStandsReasonFail, dispatch.PassStandsReasonPassAndFail:
		default:
			continue
		}
		if slices.ContainsFunc(check.ComparedWith, func(basis dispatch.CheckBasis) bool {
			repo := basis.Repo
			if repo == "" && repository != nil {
				repo = *repository
			}
			return basis.Kind == dispatch.CheckBasisBranch && basis.Branch == pull.Base &&
				strings.EqualFold(repo, pull.Repository) && strings.EqualFold(basis.MergeCommit, pull.Merge)
		}) {
			unpassed = append(unpassed, check.BlockID)
		}
	}
	return unpassed
}
