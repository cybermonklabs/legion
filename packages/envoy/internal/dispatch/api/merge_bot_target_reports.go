package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBotTargetReportsQuery struct {
	Repo   string `query:"repo" required:"true"`
	Commit string `query:"commit" required:"true"`
}

type mergeBotTargetReportsV2 struct {
	Batches []mergebot.BuildTargetReportBatch `json:"batches" nullable:"false"`
}

func (s *server) getMergeBotTargetReports(w http.ResponseWriter, r *http.Request) {
	q := core.V2Query[mergeBotTargetReportsQuery](r)
	owner, name, err := core.ParseSourceRepo(q.Repo)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidRepository, fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, q.Repo))
		return
	}
	if !commitid.Valid(q.Commit) {
		core.WriteError(w, r, apicode.InvalidQuery, "commit is the staging commit: "+commitid.Words)
		return
	}
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	batches, err := s.Deps.MergeBot.TargetReportBatches(r.Context(), owner+"/"+name, q.Commit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, mergeBotTargetReportsV2{Batches: batches})
}
