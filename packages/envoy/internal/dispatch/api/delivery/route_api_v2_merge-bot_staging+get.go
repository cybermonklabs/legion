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
		Description:    "Reads stagings started for one repository on one UTC day, oldest first. Repo is required as owner/name. Day is required as a real YYYY-MM-DD date. by=ended reads instead the stagings that ended on that day, whatever day they started, oldest ending first; by=started is the default, and any other by is 400 INVALID_QUERY. The response includes later updates: ordered historical members, verdicts, intended and sent pushes, workflow runs, cancellation counts, departures, failed-test evidence and comment links. Unsent pushes have no sent_at or run URL. With attempts=true each push also gives attempt, the attempt of its run whose end the bot read (0 before it read one), and a push whose checks failed gives reruns: each Actions run whose failed jobs the bot ran once more at the staging commit, with its run, attempt (the failed attempt), commit, intended_at, requested_at (when GitHub took the rerun, null where the bot did not ask), rerun_attempt (the newer attempt the bot read, 0 before it read one), advanced (GitHub already held that newer attempt when the bot read the run again, so the bot read it and did not ask) and completed_at (when the bot read that attempt's end, null before). Without attempts=true, or with attempts=false, no push gives either member. No staging that day returns an empty stagings list. Members do not assert current readiness, and readiness exclusions do not become historical departures. Rank, test identifiers and comment links are redacted when an issue of a project the viewer cannot see holds or links the pull request, or its title, branch or rank names one, and so are the retried tests, a push's retry targets, the cancelled work, and in the build run of each push and of each main run the result's reason, each Job's lost_reason, each stored object's name and each container's end message, when the staging holds such a pull request. There a departure's test is empty too, unless its reason is own_failure, conflict or layer_below_left. A viewer who does not see every project reads no test of a not_ready departure. An instance without the merge-bot record reader returns 404 FEATURE_OFF. The Legion full-suite publisher's credential reads only the stagings of cybermonklabs/legion by start; its read of another repository or by=ended is 403 READ_ONLY_TOKEN. This read writes nothing to GitHub.",
		Handler:        (&Server{Server: s}).getMergeBotStaging,
		Query:          mergeBotStagingQuery{},
		Shape:          core.RouteShape{Status: http.StatusOK, Response: mergeBotStagingsV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals: append(slices.Clone(mergeBotDayRefusals),
			apicode.Refusal{Condition: apicode.LegionPublisherReadOutsideItsReceipts, Code: apicode.ReadOnlyToken}),
	}
})
