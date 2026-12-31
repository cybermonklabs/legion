package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		Description: "Read the caller's run, including its latest plan when it has one. A missing run and another person's run both return 404.",
		Handler:     (&Server{Server: s}).getGoingRun, Resource: "going-runs", Kind: routing.KindItem, Key: "{id}",
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:         &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
