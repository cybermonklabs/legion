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
		Description: "List the experiments of one project: each label of the project's issues that begins " +
			experimentLabelPrefix + ", in label order, with " + item("Experiment") + ", the label's experiment id (null for a " +
			"label whose id is not a lowercase letter and then 1 to 29 lowercase letters, digits or hyphens), " + item("Issues") +
			", the number of the project's issues the caller may read that carry it, and " + item("Sessions") +
			", the number of sessions the store's " + experimentTiesSource +
			" ties to those issues. A tie qualifies when its start is before to and its end is at or after from. " +
			"The lower comparison uses the start when the end is null. Session counts come from exact ties. " +
			"The item counts published hours independently of measured duration. It clips durations exactly when the " +
			"source supplies precise bounds and uses source_precision when the held hours view cannot establish a figure. " +
			"from and to are required RFC3339 times exact to a nanosecond. " +
			"Lowercase t and z are accepted. A leap second returns 400 INVALID_QUERY with the reason leap seconds are not supported. " +
			"The window includes from and excludes to. from must precede to and the window must be at most " +
			experimentWindowDaysText + ", or the route returns 400 INVALID_QUERY. limit 1 to 200 (default 50) and offset page the labels (400 INVALID_LIMIT and 400 " +
			"INVALID_OFFSET out of range). " +
			item("Sessions") + " is null beside the reason in " + item("SessionsUnknown") + " if no eligible tie was read " +
			"or a page was withheld. " + member("Telemetry", "State") + " is " + telemetryConfigured +
			" when the store answered, " + telemetryNotConfigured + " when the deployment sets no telemetry reader, and " +
			telemetryFailed + " when a read failed, with the error in " + member("Telemetry", "Note") + ". The labels " +
			"and their issue counts are still served. " + member("Pages") + " counts successful page reads and gives " +
			"the empty first marker and only starts present in the authorized page. It writes nothing, and a read-only " +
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
