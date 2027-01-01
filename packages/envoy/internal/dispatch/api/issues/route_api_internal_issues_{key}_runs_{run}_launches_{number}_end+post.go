package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/end", Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "End a launch as the proven daemon that executes its run. " +
			"retired ends its right to report, and an accepted or applied report that still stands is the answer in receipt instead. " +
			"cancelled ends it even then, and the report stays readable. " +
			"checkout_mismatch ends a launch that bound no session, because its worker could not get the commit that it was placed at. " +
			"sealed accounts for a number that Dispatch never got, so that it can confirm a later launch. " +
			"stopped says with proof that the launch's processes have ended, before or after its right to report ends. Another proof than the recorded one is refused.",
		Resource: "end", Kind: core.KindSingletonForAPI, Key: "{run}/{number}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.LaunchEndInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.LaunchEndAnswer{}},
		By:    launchEndChoice,
		Cases: core.Cases{
			"retirement": {Entry: launchRetirementRow(s)},
			"stopped":    {Entry: launchStopRow(s), Takes: []string{"state"}},
		},
		RefusalForm: core.RefusalProblem,
	}
})
