package platform

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/server-processes", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.Operators, core.WebPage}},
		Sight:    core.SightDeploymentForAPI,
		Read:     core.ReadNoHistory,
		Description: "The live server processes of this deployment, the earliest started first, as GET /api/v2/server-processes " +
			"lists them. Each has id, commit, and entry: the entry chunk (/assets/index-*.js) of the page that the process " +
			"serves, or \"\" where it serves no page. While the processes serve two different pages, a release or a rollback " +
			"is in progress, and an open page keeps what it has. The processes are on one page unless the request names a " +
			"limit (any of 1 or more) or an offset; {items, total, limit, offset}.",
		Handler:  (&Server{Server: s}).listServerProcessesWithPages,
		Resource: "server-processes", Kind: core.KindCollectionForAPI,
		Query:    serverProcessesQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[serverProcessWithPage]{}},
		List:     core.ListBoundsForAPI{Whole: true},
		Refusals: core.ListRefusals(),
	}
})

type serverProcessWithPage struct {
	serverProcess `dispatch:"private"`
	Entry         string `json:"entry"`
}

func (s *Server) listServerProcessesWithPages(w http.ResponseWriter, r *http.Request) {
	live, err := processes.Live(r.Context(), s.Deps.Store.Pool)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	entries, err := s.dashboardEntriesOf(r.Context(), live)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]serverProcessWithPage, len(live))
	for index, process := range live {
		items[index] = serverProcessWithPage{
			serverProcess: serverProcess{ID: process.ID, Commit: process.Commit}, Entry: entries[process.DashboardBuild]}
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(items, core.V2Query[serverProcessesQuery](r).PageQuery))
}

func (s *Server) dashboardEntriesOf(ctx context.Context, live []processes.Process) (map[string]string, error) {
	builds := make([]string, len(live))
	for index, process := range live {
		builds[index] = process.DashboardBuild
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `select build, entry from dashboard_builds where build = any($1::text[])`, builds)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]string, len(live))
	var build, entry string
	_, err = pgx.ForEachRow(rows, []any{&build, &entry}, func() error {
		entries[build] = entry
		return nil
	})
	return entries, err
}
