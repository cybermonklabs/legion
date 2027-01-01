package going

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		Description: "Read the caller's run, including its latest plan when it has one. A missing run and another person's run both return 404. While a project is private, so does a run for everybody but its person at their own sign-in and the personal token that asked it, and for each of the two unless they see every project that the run, or a run that it continues, names or was given something of. The token also gets 404 for each of its runs while its own list names a private project that its person doesn't see, because a reply can hold that project's words. A limited member is held to this while every project is public too, and gets 404 for a run from before runs recorded what they were given, and for one that continues it. Its other routes and `continues` follow the same rules.",
		Handler:     (&Server{Server: s}).getGoingRun, Resource: "going-runs", Kind: routing.KindItem, Key: "{id}",
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:      &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
