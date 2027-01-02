package issuekit

import (
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RunChanged is the event that tells that a run of the task of an issue began, changed or ended.
func RunChanged(issue, task string) model.Event {
	actor := model.Actor{Kind: "system", ID: "legion-launch-execution"}
	return model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(actor), actor, report.TaskChanged{Task: task})
}
