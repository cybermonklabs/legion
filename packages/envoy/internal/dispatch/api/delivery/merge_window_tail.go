package delivery

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type mergeWindowTailQuery struct {
	Repo string `query:"repo" required:"true"`
}

func (s *Server) getMergeWindowTail(w http.ResponseWriter, r *http.Request) {
	s.writeMergeWindowTail(w, r, strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("name")))
}

func (s *Server) getMergeWindowTailV2(w http.ResponseWriter, r *http.Request) {
	if repo, ok := parseReportRepo(w, r, core.V2Query[mergeWindowTailQuery](r).Repo); ok {
		s.writeMergeWindowTail(w, r, repo)
	}
}

func (s *Server) writeMergeWindowTail(w http.ResponseWriter, r *http.Request, repo string) {
	if !slices.Contains(s.Deps.MergeWindowRepos, repo) {
		core.WriteError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tail, err := delivery.ReadWindowTail(r.Context(), pool, repo, s.Deps.MergeWindowQueueCaps, s.Clock().Now())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, tail)
}
