package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/end", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "End a launch as the proven daemon that executes its run. " +
			"retired ends its right to report, and an accepted or applied report that still stands is the answer in receipt instead. " +
			"cancelled ends it even then, and the report stays readable. " +
			"checkout_mismatch ends a launch that bound no session, because its worker could not get the commit that it was placed at. " +
			"sealed accounts for a number that Dispatch never got, so that it can confirm a later launch. " +
			"stopped says with proof that the launch's processes have ended, before or after its right to report ends. Another proof than the recorded one is refused.",
		Resource: "end", Kind: routing.KindSingleton, Key: "{run}/{number}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.LaunchEndInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.LaunchEndAnswer{}},
		By:    launchEndChoice,
		Cases: core.Cases{
			"retirement": {Entry: launchRetirementRow(s)},
			"stopped":    {Entry: launchStopRow(s), Takes: []string{"state"}},
		},
	}
})
