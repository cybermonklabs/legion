package api

// 20270101132127 issue-retry: POST /legion/v1/issues/retry lets the controller start the pod of an issue again
// after the daemon stopped trying, because that pod failed launch_failure_limit times in a row. The request
// names one issue, or all of the project's with all. The answer names the issues that were stopped. A retry of
// one agent, by the controller or a person, ends the stop of its issue too. Existing answers keep their shape.
const issueRetryContract = 20270101132127

func init() {
	registerEntry(contractEntry{
		id: issueRetryContract, slug: "issue-retry",
		answers:         []Answer{{ID: AnswerIssueRetry, Routes: []string{"POST " + issueRetryPath}, Since: issueRetryContract}},
		identityAnswers: []AnswerID{AnswerIssueRetry},
	})
}
