package delivery

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/staging", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "staging", Kind: routing.KindReport, Read: core.ReadNoHistory,
		PublisherReads: true,
		Description:    "Reads stagings started for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. by=ended reads instead the stagings that ended on that day, whatever day they started, oldest ending first; by=started is the default, and any other by is 400 INVALID_QUERY. The response includes later updates: ordered historical members, verdicts, intended and sent pushes, workflow runs, cancellation counts, departures, failed-test evidence and comment links. Unsent pushes have no sent_at or run URL. No staging that day returns an empty stagings list. Members do not assert current readiness, and readiness exclusions do not become historical departures. Rank, test identifiers and comment links are redacted when an issue of a project the viewer cannot see holds or links the pull request, or its title, branch or rank names one. A departure's test is also empty when the departure's text can name a pull request that the viewer cannot see or that Dispatch does not know, or an issue that the viewer cannot see. A viewer who does not see every project reads no retried test, no push's retry target, no cancelled work of a staging or a push, no test of a not_ready or check_not_proven departure, and in the build run of each push and of each main run no reason of the result, no lost_reason of a Job, no name of a stored object and no end message of a container. A cancelled_three_times departure names its cancelled work in test for each viewer who sees every pull request of its staging. An instance without the merge-bot record reader returns 404 FEATURE_OFF. The Legion full-suite publisher's credential reads only the stagings of cybermonklabs/legion by start; its read of another repository or by=ended is 403 READ_ONLY_TOKEN. This read writes nothing to GitHub.",
		Handler:        (&Server{Server: s}).getMergeBotStaging,
		Query:          mergeBotStagingQuery{},
		Shape:          core.RouteShape{Status: http.StatusOK, Response: mergeBotStagingsV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals: append(slices.Clone(mergeBotDayRefusals),
			apicode.Refusal{Condition: apicode.LegionPublisherReadOutsideItsReceipts, Code: apicode.ReadOnlyToken}),
	}
})
