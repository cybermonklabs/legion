package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var milestoneID = &core.IdRoute{Reason: "a writer-chosen milestone slug within the issue, such as first-eval"}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: milestonesPath + "/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory,
		Description: "Read one current milestone, with its ordered task keys, any that left the plan, and who set the due date and when.",
		Handler:     (&Server{Server: s}).readMilestones,
		Resource:    "milestones", Kind: core.KindItemForAPI, Key: "{id}", IDs: milestoneID,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: milestoneRead{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, milestoneMissing}, RefusalForm: core.RefusalProblem,
	}
})
