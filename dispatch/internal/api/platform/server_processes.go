package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/processes"
)

type serverProcess struct {
	ID     string `json:"id"`
	Commit string `json:"commit"`
}

type serverProcessesQuery struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listServerProcesses(w http.ResponseWriter, r *http.Request) {
	live, err := processes.Live(r.Context(), s.Deps.Store.Pool)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]serverProcess, len(live))
	for index, process := range live {
		items[index] = serverProcess{ID: process.ID, Commit: process.Commit}
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(items, core.V2Query[serverProcessesQuery](r).PageQuery))
}
