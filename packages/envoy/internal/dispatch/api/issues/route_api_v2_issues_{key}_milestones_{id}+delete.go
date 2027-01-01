package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: milestonesPath + "/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Remove a milestone and return the record that was removed. Removing a milestone needs the right to write the plan. The milestone remains in the issue's history.",
		Handler:     (&Server{Server: s}).deleteMilestone,
		Resource:    "milestones", Kind: core.KindItemForAPI, Key: "{id}", IDs: milestoneID,
		Body:     core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: milestoneRead{}},
		Refusals: milestoneWriteRefusals, RefusalForm: core.RefusalProblem,
	}
})
