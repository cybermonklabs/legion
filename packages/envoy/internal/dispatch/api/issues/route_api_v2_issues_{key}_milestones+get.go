package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: milestonesPath, Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory,
		Description: "List the issue's current milestones, by order then id. Each record keeps its ordered task keys and lists the ones that left the plan in missing_tasks.",
		Handler:     (&Server{Server: s}).readMilestones,
		Resource:    "milestones", Kind: core.KindCollectionForAPI, Key: "{id}",
		Shape:    core.RouteShape{Status: http.StatusOK, Response: milestonesRead{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal}, RefusalForm: core.RefusalProblem,
	}
})
