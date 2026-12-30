package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/staging", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerReadsMergeBatches},
		Sight:      core.SightOpenOnlyForAPI,
		Resource:   "staging", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		PublisherReads: true,
		Description:    "Reads stagings started for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. by=ended reads instead the stagings that ended on that day, whatever day they started, oldest ending first; by=started is the default, and any other by is 400 INVALID_QUERY. The response includes later updates: ordered historical members, verdicts, intended and sent pushes, workflow runs, cancellation counts, departures, failed-test evidence and comment links. Unsent pushes have no sent_at or run URL. No staging that day returns an empty stagings list. Members do not assert current readiness, and readiness exclusions do not become historical departures. A staging that lists a pull request the caller cannot read is absent, and nothing in the answer tells of it. A caller who does not see every project is given no cancelled work and no retried tests, also where they are recorded, and a departure's test only where it names no issue or pull request that the caller cannot read. A failed test, a file in conflict and cancelled work are given where the caller can read each pull request of the staging and the text names none outside it. A retained staging's group_id is empty and half_of null where the caller cannot read the referenced group or parent staging. A repository hidden from the caller answers as an unknown repository, with an empty list. An instance without the merge-bot record reader returns 404 FEATURE_OFF. This read writes nothing to GitHub.",
		Handler:        (&server{Server: s}).getMergeBotStaging,
		Query:          mergeBotStagingQuery{},
		Shape:          core.RouteShape{Status: http.StatusOK, Response: mergeBotStagingsV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		Refusals:       mergeBotDayRefusals,
	}
})
