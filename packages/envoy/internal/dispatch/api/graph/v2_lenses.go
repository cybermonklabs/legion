package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type lensKindsQuery struct {
	core.PageQuery `dispatch:"private"`
}

type lensKindsRead struct {
	core.Page[graphkit.LensKindRead] `dispatch:"private"`
}

func (s *Server) listLensKindsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[lensKindsQuery](r)
	catalogue, err := refs.LensCatalogue(r.Context(), s.Deps.Store.Pool, model.Actor{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	paged := core.PageOf(catalogue, query.PageQuery)
	answer := lensKindsRead{core.NewPage(graphkit.ReadLensKinds(paged.Items, reader), paged.Total, core.PageQuery{Limit: paged.Limit, Offset: paged.Offset})}
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}
