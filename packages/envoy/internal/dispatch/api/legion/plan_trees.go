package legion

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type planTaskTrees struct {
	TextTree       displaymodel.DisplayTree `json:"text_tree,omitempty"`
	RolePromptTree displaymodel.DisplayTree `json:"role_prompt_tree,omitempty"`
}

func (t *planTaskTrees) read(reader *texttrees.Reader, text string, rolePrompt *string) {
	reader.Text(&t.TextTree, text)
	reader.TextOf(&t.RolePromptTree, rolePrompt)
}

// PlanTaskRead is a plan's task with the display trees of its text and of its role's prompt.
type PlanTaskRead struct {
	model.PlanTask
	planTaskTrees
}

// PlanRecordRead is a recorded plan whose tasks carry their display trees.
type PlanRecordRead struct {
	model.PlanRecord
	Tasks []PlanTaskRead `json:"tasks"`
}

func newPlanRecordRead(record *model.PlanRecord, reader *texttrees.Reader) *PlanRecordRead {
	if record == nil {
		return nil
	}
	read := &PlanRecordRead{PlanRecord: *record}
	if record.Tasks == nil {
		return read
	}
	read.Tasks = make([]PlanTaskRead, len(record.Tasks))
	for index, task := range record.Tasks {
		line := &read.Tasks[index]
		line.PlanTask = task
		line.read(reader, task.Text, task.RolePrompt)
	}
	return read
}

// AttemptPlanTaskRead is the task an attempt took, with the display trees of its text and of its role's prompt.
type AttemptPlanTaskRead struct {
	report.AttemptPlanTask
	planTaskTrees
}

// FinishedIssueRead is a finished issue whose plans carry the display trees of their tasks.
type FinishedIssueRead struct {
	model.FinishedIssue
	Plan  *PlanRecordRead  `json:"plan"`
	Plans []PlanRecordRead `json:"plans"`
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
		read.FinishedIssue, read.Plan = issue, newPlanRecordRead(issue.Plan, reader)
		read.Plans = make([]PlanRecordRead, len(issue.Plans))
		for place := range issue.Plans {
			read.Plans[place] = *newPlanRecordRead(&issue.Plans[place], reader)
		}
	}
	reader.Resolve()
	return reads
}
