package checks

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueResultsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Kind           string   `query:"kind" enum:"check"`
	Check          *string  `query:"check"`
	Commit         *string  `query:"commit"`
	Include        []string `query:"include,comma" enum:"standing"`
	Limit          int      `query:"limit"`
}

type resultsV2Query struct {
	issueResultsV2Query `dispatch:"private"`
	Issue               string `query:"issue" required:"true"`
}

type resultsV2 struct {
	Items []checkkit.ListedResult `json:"items"`
	Total int                     `json:"total"`
}

func (s *Server) listIssueResultsV2(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, apiissues.CheckResultsReadBound)
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	key, query := r.PathValue("key"), core.V2Query[issueResultsV2Query](r)
	if query.Check != nil && *query.Check == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "check names one check of the issue's Verification document by its block id")
		return
	}
	if query.Commit != nil && !commitid.Valid(*query.Commit) {
		core.WriteError(w, r, apicode.InvalidQuery, "commit must be a commit of "+commitid.Words)
		return
	}
	if core.RefuseAtCut(w, r, apiform.RefuseFormAtCut(r.Context(), slices.Contains(query.Include, "standing"), "include=standing",
		"where a result stands is a read of the present")) {
		return
	}
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	kit := checkkit.Of(s.Server)
	rows, total, err := kit.ListIssueResults(r.Context(), key, checkkit.ResultsFilter{Check: query.Check, Commit: query.Commit},
		checkkit.NewestResultFirst, query.Limit)
	if err == nil && slices.Contains(query.Include, "standing") {
		err = kit.AddStanding(r.Context(), key, credential.ReadOnly, rows)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		trees.Text(&rows[index].ObservedTree, rows[index].Observed)
	}
	trees.Resolve()
	core.WriteJSON(w, http.StatusOK, resultsV2{Items: append([]checkkit.ListedResult{}, rows...), Total: total})
}
