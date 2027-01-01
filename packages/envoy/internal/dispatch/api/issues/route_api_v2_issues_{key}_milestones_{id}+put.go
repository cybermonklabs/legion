package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

var milestoneWriteRefusals = []apicode.Refusal{
	core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, milestoneMissing, core.IssueClosedRefusal,
	core.ProjectNotCoveredRefusal, legionkit.RunReportForbiddenRefusal,
	legionkit.RunReportConflictRefusal,
	{Condition: apicode.MilestoneInputInvalid, Code: apicode.MilestoneInput},
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: milestonesPath + "/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Write the named fields of a milestone and leave every other field as it stands. A new milestone needs a name of at most 200 characters. " +
			"Order defaults to zero and tasks to an empty list. Done true records the server time, and done false clears it. " +
			"Only the architect may write name, order, tasks or done while Legion holds the plan. Every task named must be in the plan " +
			"and may be in only one milestone. Use a calendar day (YYYY-MM-DD) or null for due_date. A due date alone cannot create a milestone. " +
			"A refusal leaves the milestone as it was. The answer says whether the write created the milestone and names any tasks the replacement dropped.",
		Handler:  (&Server{Server: s}).putMilestone,
		Resource: "milestones", Kind: core.KindItemForAPI, Key: "{id}", IDs: milestoneID,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: milestoneInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: milestoneWritten{}},
		Refusals: append(append([]apicode.Refusal{}, milestoneWriteRefusals...),
			apicode.Refusal{Condition: apicode.DueDateInvalid, Code: apicode.DueDateInput},
			apicode.Refusal{Condition: apicode.MilestoneTaskAlreadyHeld, Code: apicode.MilestoneTaskConflict}),
		RefusalForm: core.RefusalProblem,
	}
})
