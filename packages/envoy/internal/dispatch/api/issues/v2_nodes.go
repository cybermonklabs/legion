package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type issueNodesV2Query struct {
	core.PageQuery `dispatch:"private"`
	State          string `query:"state" required:"true" enum:"proposed"`
}

func (s *Server) listIssueNodesV2(w http.ResponseWriter, r *http.Request) {
	query, key := core.V2Query[issueNodesV2Query](r), r.PathValue("key")
	if query.State == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "state is required: state=proposed lists the issue's proposed nodes")
		return
	}
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	reader, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	targets, resolved, err := s.readIssueProposed(r.Context(), reader, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page := core.PageOf(targets, query.PageQuery)
	nodes, err := s.proposedNodes(r, "GET /api/v2/issues/{key}/nodes", page.Items, resolved)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(nodes, page.Total, core.PageQuery{Limit: page.Limit, Offset: page.Offset}))
}
