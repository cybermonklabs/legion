package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/merge-bot/staging", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:    sightOpenOnly,
		Resource: "staging", Kind: kindReport, Read: readNoHistory,
		PublisherReads: true,
		Description:    "Reads stagings started for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. by=ended reads instead the stagings that ended on that day, whatever day they started, oldest ending first; by=started is the default, and any other by is 400 INVALID_QUERY. The response includes later updates: ordered historical members, verdicts, intended and sent pushes, workflow runs, cancellation counts, departures, failed-test evidence and comment links. Unsent pushes have no sent_at or run URL. No staging that day returns an empty stagings list. Members do not assert current readiness, and readiness exclusions do not become historical departures. Rank, test identifiers and comment links are redacted when the viewer cannot see the linked issue project. An instance without the merge-bot record reader returns 404 FEATURE_OFF. This read writes nothing to GitHub.",
		Handler:        s.getMergeBotStaging,
		Query:          mergeBotStagingQuery{},
		Shape:          routeShape{Status: http.StatusOK, Response: mergeBotStagingsV2{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		Refusals:       mergeBotDayRefusals,
	}
})
