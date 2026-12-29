package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	member := func(fields ...string) string { return experimentMember(experimentLabelsRead{}, fields...) }
	item := func(field string) string { return experimentMember(experimentLabelRead{}, field) }
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/activity/experiments", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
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
			" when a readable candidate is unverified or a membership read is refused or withheld. " +
			"Confirmed items keep their issue counts. An incomplete membership read leaves " + item("Sessions") +
			" null beside " + item("SessionsUnknown") + ". " + member("Telemetry", "State") + " is " + telemetryConfigured +
			" when the store answered, " + telemetryNotConfigured + " when the deployment sets no telemetry reader, and " +
			telemetryFailed + " when a read failed, with the error in " + member("Telemetry", "Note") + ". " +
			member("Pages") + " counts successful page reads and gives the empty first marker and only starts present in " +
			"the authorized page. It writes nothing, and a read-only " +
			"token may call it. 400 INVALID_PROJECT for a " +
			"key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist or that the caller does " +
			"not see.",
		Handler:  s.listProjectExperiments,
		Resource: "experiments", Kind: kindCollection,
		Query:    experimentsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: experimentLabelsRead{}},
		Refusals: listRefusals(projectMissingRefusal),
	}
})
