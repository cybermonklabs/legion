package api

import (
	"encoding/json"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type planTaskTrees struct {
	TextTree       displaymodel.DisplayTree `json:"text_tree,omitempty"`
	RolePromptTree displaymodel.DisplayTree `json:"role_prompt_tree,omitempty"`
}

func (t *planTaskTrees) shape(reader *displayTreeReader, text string, rolePrompt *string) {
	reader.text(&t.TextTree, text)
	reader.textOf(&t.RolePromptTree, rolePrompt)
}

type planTaskRead struct {
	model.PlanTask
	planTaskTrees
}

type planRecordRead struct {
	model.PlanRecord
	Tasks []planTaskRead `json:"tasks"`
}

func newPlanRecordRead(record *model.PlanRecord, reader *displayTreeReader) *planRecordRead {
	if record == nil {
		return nil
	}
	read := &planRecordRead{PlanRecord: *record, Tasks: make([]planTaskRead, len(record.Tasks))}
	for index, task := range record.Tasks {
		line := &read.Tasks[index]
		line.PlanTask = task
		line.shape(reader, task.Text, task.RolePrompt)
	}
	return read
}

type attemptPlanTaskRead struct {
	report.AttemptPlanTask
	planTaskTrees
}

type finishedIssueRead struct {
	model.FinishedIssue
	Plan *planRecordRead `json:"plan"`
}

func finishedIssueReads(issues []model.FinishedIssue) []finishedIssueRead {
	reader := builtDisplayTrees(true)
	reads := make([]finishedIssueRead, len(issues))
	for index, issue := range issues {
		reads[index] = finishedIssueRead{FinishedIssue: issue, Plan: newPlanRecordRead(issue.Plan, reader)}
	}
	reader.resolve()
	return reads
}

type projectPlansRead struct {
	Project       string              `json:"project"`
	Issues        []finishedIssueRead `json:"issues"`
	Total         *int                `json:"total,omitempty"`
	FinishedTotal *int                `json:"finished_total,omitempty"`
}

func planEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	var payload model.PlanRecordedEventPayload
	_ = json.Unmarshal(raw, &payload)
	for index, task := range payload.Tasks {
		at := eventPayloadPrefix + ".tasks." + strconv.Itoa(index)
		visitText(visit, pmdoc.DisplayLatest, at, "text", task.Text)
		visitText(visit, pmdoc.DisplayLatest, at, "role_prompt", deref(task.RolePrompt))
	}
}
