package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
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
