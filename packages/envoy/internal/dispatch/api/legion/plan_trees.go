package legion

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

// FinishedIssueRead is a finished issue whose plans carry the display trees of their tasks.
type FinishedIssueRead struct {
	model.FinishedIssue
	Plan  *legionkit.PlanRecordRead  `json:"plan"`
	Plans []legionkit.PlanRecordRead `json:"plans"`
}

// ProjectPlansRead is a project's finished issues with the display trees of their plans.
type ProjectPlansRead struct {
	Project       string              `json:"project"`
	Issues        []FinishedIssueRead `json:"issues"`
	Total         *int                `json:"total,omitempty"`
	FinishedTotal *int                `json:"finished_total,omitempty"`
}

func finishedIssueReads(issues []model.FinishedIssue) []FinishedIssueRead {
	reader := texttrees.Built(true)
	reads := make([]FinishedIssueRead, len(issues))
	for index, issue := range issues {
		read := &reads[index]
		read.FinishedIssue, read.Plan = issue, legionkit.NewPlanRecordRead(issue.Plan, reader)
		read.Plans = make([]legionkit.PlanRecordRead, len(issue.Plans))
		for place := range issue.Plans {
			read.Plans[place] = *legionkit.NewPlanRecordRead(&issue.Plans[place], reader)
		}
	}
	reader.Resolve()
	return reads
}
