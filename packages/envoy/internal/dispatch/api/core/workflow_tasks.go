package core

import (
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// taskDecision is what a task report decides, and for a testing task what its checks read and what
// the answer to the report tells the tester.
type TaskDecision struct {
	Decision report.TaskDecision         `json:"-" dispatch:"private"`
	Serial   int64                       `json:"-" dispatch:"private"`
	Failed   []string                    `json:"-" dispatch:"private"`
	Tested   workflowstore.TestingResult `json:"-" dispatch:"private"`
	Notice   string                      `json:"-" dispatch:"private"`
}

const TesterVerdictNotice = "Dispatch did not use your verdict; the recorded checks decide."

// AuthorizeTaskWorkerKey checks the admitted caller's broker key when the launch has a fixed key.
func AuthorizeTaskWorkerKey(writer IssueWriter, expected *string) error {
	if expected != nil && (*expected == "" || writer.Credential == nil || writer.Credential.KeyThumbprint != *expected) {
		return ErrReportSession
	}
	return nil
}
