package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/dashboard-builds", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/dashboard/builds"),
		Description: "Which dashboard builds are served: entry the entry chunk " +
			"(/assets/index-*.js) of a build some live server process serves, sorted, and serving whether it is the " +
			"one this process serves. A tab offers its reload notice only when total is 1 and that entry is not the " +
			"tab's own: while a rolling update or a rollback runs two builds, each tab keeps the page it has. limit 1 " +
			"to 200 (default 50) and offset; {items, total, limit, offset}. " +
			"The list has one item per distinct entry chunk, matching live server build IDs to dashboard_builds. A process with no entry adds no row. " +
			"A 404 from a process that predates this route does not cause a reload notice. " +
			"An unknown live-event type or payload can show the Reload notice immediately, without a build check. " +
			"Dismissing it suppresses later unknown-event notices in that tab. Unknown events never reload the page automatically, preserving unsent work. " +
			"A live socket close with code " + strconv.Itoa(contracts.LiveSocketBuildRetiredClose) + " means the build is retired. " +
			"If automatic recovery is unsafe, the notice returns even after dismissal because live updates have stopped. " +
			"A retired build reloads automatically only in a hidden tab with no pending write, open dialog or editable field holding unsaved text. " +
			"Each tab permits three recovery reloads in five minutes. If storage cannot record the attempt, it shows the notice instead. " +
			"Reloading preserves writes and composer drafts already stored by the tab. " +
			"With two builds still live, a manual reload can return the old build, and the next unknown event can show the notice again.",
		Handler:  s.listDashboardBuildsV2,
		Resource: "dashboard-builds", Kind: kindCollection,
		Query:    dashboardBuildsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[dashboardBuildV2]{}},
		Refusals: listRefusals(),
	}
})
