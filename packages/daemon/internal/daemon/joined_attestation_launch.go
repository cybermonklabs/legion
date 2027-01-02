package daemon

import (
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
