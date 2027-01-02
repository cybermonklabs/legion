package daemon

import (
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func repositoryJoinRevision(inputs []dispatch.WorkflowInput, repository string, lookup func(string) (report.InputRevision, bool)) (string, bool) {
	if repository == "" {
		return "", false
	}
	var local []dispatch.WorkflowInput
	heads := make(map[string]bool)
	for _, edge := range inputs {
		input, reported := lookup(edge.Attempt)
		if !reported || !strings.EqualFold(input.Repository, repository) {
			continue
		}
		local = append(local, edge)
		if edge.Attests && !input.Delivered && input.Head != "" {
			heads[input.Head] = true
		}
	}
	if len(heads) < 2 || len(local) == len(inputs) {
		return "", false
	}
	return report.CoveringInputRevision(local, repository, lookup)
}

func retainTaskPlacement(issue string, prior dispatch.WorkflowLaunch, next uint64) bool {
	if prior.Placement == nil || prior.Number >= next {
		return false
	}
	if !prior.Retired || prior.EndResult != report.CheckoutMismatch || prior.Number+1 != next {
		return true
	}
	branchIssue, task, valid := claim.BranchTask(prior.Placement.PlaceKey)
	return prior.Placement.Workspace == "worktree" && valid && branchIssue == issue && task != ""
}
