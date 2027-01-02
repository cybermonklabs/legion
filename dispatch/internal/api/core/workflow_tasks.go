package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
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

// AuthorizeTaskWorker admits the worker that a launch was confirmed for, by the session and the worker
// key that the launch holds. A launch that holds a key serves only that key, and only for project, which
// runs the task. An absent key means a launch confirmed before keys were bound only beside a session: a
// launch without a session was never confirmed for a worker, and nobody is its worker.
func AuthorizeTaskWorker(writer IssueWriter, project, session string, key *string) error {
	if session == "" || writer.Caller.ID != session {
		return ErrReportSession
	}
	if key != nil && (*key == "" || !writer.CallerProject.Is(project) ||
		writer.Credential == nil || writer.Credential.KeyThumbprint != *key) {
		return ErrReportSession
	}
	return nil
}
