package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/staging", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOpenOnlyForAPI,
		Resource: "staging", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		PublisherReads: true,
		Description:    "Reads stagings started for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. by=ended reads instead the stagings that ended on that day, whatever day they started, oldest ending first; by=started is the default, and any other by is 400 INVALID_QUERY. The response includes later updates: ordered historical members, verdicts, intended and sent pushes, workflow runs, cancellation counts, departures, failed-test evidence and comment links. Unsent pushes have no sent_at or run URL. No staging that day returns an empty stagings list. Members do not assert current readiness, and readiness exclusions do not become historical departures. Rank, test identifiers and comment links are redacted when the viewer cannot see the project of an issue that the pull request's head, delivery or rank names, and so are a push's retry targets when the staging holds such a pull request. An instance without the merge-bot record reader returns 404 FEATURE_OFF. The Legion full-suite publisher's credential reads only the stagings of cybermonklabs/legion by start; its read of another repository or by=ended is 403 READ_ONLY_TOKEN. This read writes nothing to GitHub.",
		Handler:        (&server{Server: s}).getMergeBotStaging,
		Query:          mergeBotStagingQuery{},
		Shape:          core.RouteShape{Status: http.StatusOK, Response: mergeBotStagingsV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		Refusals: append(slices.Clone(mergeBotDayRefusals),
			apicode.Refusal{Condition: apicode.LegionPublisherReadOutsideItsReceipts, Code: apicode.ReadOnlyToken}),
		RefusalForm: core.RefusalProblem,
	}
})
