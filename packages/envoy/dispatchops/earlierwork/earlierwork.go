// Package earlierwork declares the calls by which Legion's daemon records, in Dispatch, work that began
// before Dispatch ran the task workflow: the plan and the runs of an issue's own steps, and the one
// import that turns both into tasks. Packages issues and legion of internal/dispatch/api hold the
// handlers (EarlierWorkOperations in each), and package workflowstore the statements.
package earlierwork

import (
	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("earlierwork", routing.Policy{
	Versions:        routing.OnlyV2,
	Sight:           routing.SightPath,
	FullMembersOnly: true,
	ProjectOf:       routing.ProjectPathIssue,
})

// operation leaves the values of a body to the handler, which refuses one outside its form with the code
// that the daemon reads: Huma's own check would answer each INVALID_INPUT.
func operation(method, path, description string) huma.Operation {
	return huma.Operation{Method: method, Path: path, Description: description, SkipValidateBody: true}
}

var (
	issueMissing = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
	ownerBusy    = apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull}
	wrongWriter  = apicode.Refusal{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter}
)
