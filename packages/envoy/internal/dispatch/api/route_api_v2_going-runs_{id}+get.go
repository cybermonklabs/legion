package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Description: "Read the caller's run, including its latest plan when it has one. reply holds every reply and question that Dispatch gave in the run, the oldest first, " +
			"or one fixed sentence when the caller can no longer see something that Dispatch read for the run. A missing run and another person's run both return 404. " +
			"When a run does not say what Dispatch read for it, its reply is left out while the caller cannot see an issue or a project that a tool result of the run, or of an earlier run in its conversation, named. " +
			"A stop reason that Dispatch did not write reads as a sentence that says Dispatch does not know the reason.",
		Handler: (&server{Server: s}).getGoingRun, Resource: "going-runs", Kind: core.KindItemForAPI, Key: "{id}",
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:      &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
