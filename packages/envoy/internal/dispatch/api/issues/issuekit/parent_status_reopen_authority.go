package issuekit

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func fieldsOnClosedIssue(call core.IssueWriteCall, before model.Issue, read core.IssueWriteRead) core.ClosedIssueFields {
	input := call.Fields
	var fields core.ClosedIssueFields
	if input.Status != nil {
		fields |= core.ClosedStatus
	}
	if input.Rank != nil || read.ComponentsProvided || input.ExternalLinks != nil || call.Gates != nil {
		fields |= core.ClosedSidecar
	}
	if read.PriorityProvided || read.AssigneeProvided || read.ParentNamed || read.Waits.Provided ||
		read.ChangesBlockers || read.RepoProvided || read.DueDateProvided ||
		input.Title != nil || input.LabelsAdd != nil || input.Route != nil || input.Advances != nil ||
		input.ExternalLinks != nil && !isExternalLinksSubset(*input.ExternalLinks, before.ExternalLinks) {
		fields |= core.ClosedOther
	}
	if input.Labels != nil {
		if before.Status == "done" && !input.CheckAdmission && input.AdvancesRevision == nil &&
			call.Comment == nil && removesOnlyLabels(before.Labels, read.Labels) {
			fields |= core.ClosedLabelRemoval
		} else {
			fields |= core.ClosedOther
		}
	}
	return fields
}

func removesOnlyLabels(current, replacement []string) bool {
	return len(replacement) < len(current) && !slices.ContainsFunc(replacement, func(label string) bool {
		return !slices.Contains(current, label)
	})
}
