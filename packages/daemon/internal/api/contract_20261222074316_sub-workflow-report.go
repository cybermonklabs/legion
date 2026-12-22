package api

const subWorkflowReportContract = 20261222074316

func init() {
	registerEntry(contractEntry{
		id: subWorkflowReportContract, slug: "sub-workflow-report",
		answers:         []Answer{{ID: AnswerSubWorkflowReport, Routes: []string{"POST /legion/v1/sub-workflows/report"}, Since: subWorkflowReportContract}},
		identityAnswers: []AnswerID{AnswerSubWorkflowReport},
		bands:           []stateNarrowing{{contract: subWorkflowReportContract, issue: withoutSubWorkflowState, dropped: "the issues' subWorkflows"}},
	})
}

func withoutSubWorkflowState(issue Issue) (Issue, bool) {
	moved := len(issue.SubWorkflows) != 0
	issue.SubWorkflows = nil
	return issue, moved
}
