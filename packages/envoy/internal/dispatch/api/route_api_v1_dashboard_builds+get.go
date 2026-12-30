package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/dashboard/builds",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightDeploymentForAPI,
	Description: "Which dashboard builds are served: {serving, live}, serving the entry chunk (/assets/index-*.js) of the build this process serves (empty when none), live the distinct entry chunks of the builds every live server process serves, sorted." +
		" The response is {serving, live}. serving is this process's entry chunk (/assets/index-*.js), or an " +
		"empty string if it serves none. live lists distinct entry chunks of live server processes by " +
		"matching their build IDs to dashboard_builds. The list is sorted. The build check shows \"A new " +
		"version is available\" when live lists exactly one entry and the entry differs from the tab's " +
		"own, or when the request is refused with 410 BUILD_RETIRED. A rolling update or rollback with two live builds does not trigger this notice through the " +
		"build check. The dashboard does not offer a reload based on a 404 from a process that predates this " +
		"route. An event with an unknown type or payload can show the Reload notice immediately, without a " +
		"build check. Dismissing the notice suppresses later unknown-event notices in that tab. The dashboard " +
		"does not reload automatically for unknown events, so it keeps unsent work. A live socket close with " +
		"code " + strconv.Itoa(contracts.LiveSocketBuildRetiredClose) + " means that the build is retired. An HTTP 410 BUILD_RETIRED asks the tab to reload. " +
		"An unmarked POST /api/v1/issues/{key}/messages from another tagged entry remains eligible during server overlap and the ten-minute grace after the fleet settles. " +
		"If the dashboard cannot reload automatically, it shows the notice again even after dismissal. On a retired " +
		"build the dashboard reloads automatically only when the tab is hidden, no write is pending, and " +
		"there is no open dialog or editable field with unsaved text. Each tab can make three recovery " +
		"reloads in five minutes. If the tab cannot record the reload in storage, it shows the notice " +
		"instead. A reload preserves writes and composer drafts that the tab has already stored. With two " +
		"builds still live, a manual reload can open the old build again. The next unknown event can show the " +
		"notice again.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getDashboardBuilds(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/dashboard-builds"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: dashboardBuilds{}},
})
