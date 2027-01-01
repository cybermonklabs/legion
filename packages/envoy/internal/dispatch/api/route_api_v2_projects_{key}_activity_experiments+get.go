package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	member := func(fields ...string) string { return experimentMember(experimentLabelsRead{}, fields...) }
	item := func(field string) string { return experimentMember(experimentLabelRead{}, field) }
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/activity/experiments", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "List experiments confirmed by a session tie to a readable issue in the requested window. " +
			"The issue label begins " + experimentLabelPrefix + ". Items are in label order and include " +
			item("Experiment") + ", the label's experiment ID, or null if the ID fails the required format. " +
			item("Issues") + " counts readable issues with that label. " + item("Sessions") + " counts sessions " +
			"tied to those issues by the deployment's public experiment tie view. A tie qualifies when its start is before to " +
			"and its end is at or after from. The lower comparison uses the start when the end is null. " +
			"The collection reads ties only. " +
			"The experiment item route counts published hours independently of measured work. " +
			"The held Store hours view clips measured values to the request and publication cutoff where it can establish the slice. " +
			"The item route reports source_precision for durations that the held measurements cannot establish at the requested precision. " +
			"from and to are required RFC3339 times exact to a nanosecond. " +
			"Lowercase t and z are accepted. A leap second returns 400 INVALID_QUERY with the reason leap seconds are not supported. " +
			"The window includes from and excludes to. from must precede to and the window must be at most " +
			experimentWindowDaysText + ", or the route returns 400 INVALID_QUERY. limit 1 to 200 (default 50) and offset page the " +
			"confirmed list (400 INVALID_LIMIT and 400 INVALID_OFFSET out of range). " + member("Total") +
			" counts confirmed experiments before pagination. It is null with " + member("TotalUnknown") +
			" when a readable candidate is unverified, a membership read is refused, or the Store has yet to " +
			"prove membership complete through the window's end. In that last case the reason is " + experimentMembershipNotProved +
			" and " + item("Sessions") + " is null beside " + item("SessionsUnknown") + ". Confirmed items keep their issue counts. " +
			"An incomplete membership read also leaves " + item("Sessions") + " null with its reason. " + member("Telemetry", "State") + " is " + core.TelemetryConfigured +
			" when the store answered, " + core.TelemetryNotConfigured + " when the deployment sets no telemetry reader, and " +
			core.TelemetryFailed + " when a read failed, with the error in " + member("Telemetry", "Note") + ". " +
			member("Pages") + " counts successful page reads and gives the empty first marker and only starts present in " +
			"the authorized page. It writes nothing, and a read-only token may call it. " +
			"400 INVALID_PROJECT for a malformed project key that reaches the handler. " +
			"404 PROJECT_NOT_FOUND when the project is absent or the caller has no project access, including when Dispatch " +
			"learns of the loss before sending the response. The denial contains no experiment results.",
		Handler:  (&server{Server: s}).listProjectExperiments,
		Resource: "experiments", Kind: core.KindCollectionForAPI,
		Query:    experimentsV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: experimentLabelsRead{}},
		Refusals: core.ListRefusals(core.ProjectMissingRefusal, experimentProjectMalformedRefusal, experimentWindowRefusal),
	}
})
