package checks

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueResultsV2Query struct {
	core.AsOfQuery    `dispatch:"private"`
	routing.ListQuery `dispatch:"private"`
	Sort              routing.QuerySort `query:"sort" enum:"created_at" default:"-created_at"`
	Check             *string           `query:"check"`
	Commit            *string           `query:"commit"`
	Include           []string          `query:"include,comma" enum:"standing"`
}

type resultsV2Query struct {
	issueResultsV2Query `dispatch:"private"`
	Issue               string `query:"issue" required:"true"`
}

func (s *Server) listIssueResultsV2(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, apiissues.CheckResultsReadBound)
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	key, query := r.PathValue("key"), core.V2Query[issueResultsV2Query](r)
	standing := slices.Contains(query.Include, "standing")
	if query.Check != nil && *query.Check == "" {
		s.WriteHandlerError(w, r, core.InputErrorf("check", apicode.InvalidInput, "check names one check of the issue's Verification document by its block id"))
		return
	}
	if query.Commit != nil && !commitid.Valid(*query.Commit) {
		s.WriteHandlerError(w, r, core.InputErrorf("commit", apicode.InvalidInput, "commit must be a commit of %s", commitid.Words))
		return
	}
	if core.RefuseAtCut(w, r, apiform.RefuseFormAtCut(r.Context(), standing, "include=standing", "where a result stands is a read of the present")) {
		return
	}
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	kit := checkkit.Of(s.Server)
	order, _ := routing.OrderNamed(issueResultsOrders, query.Sort)
	page, err := kit.ListIssueResults(r.Context(), key, checkkit.ResultsFilter{Check: query.Check, Commit: query.Commit}, order, *core.V2Page(r))
	if err == nil && standing {
		err = standingUnread(kit.AddStanding(r.Context(), key, credential.ReadOnly, page.Items))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range page.Items {
		trees.Text(&page.Items[index].ObservedTree, page.Items[index].Observed)
	}
	trees.Resolve()
	routing.WriteJSON(w, http.StatusOK, page)
}

// standingUnread takes from err the class that would answer it as a fault of the request, where a
// document that Dispatch stores is no valid one or is missing: the request names neither.
func standingUnread(err error) error {
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) || errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read where the results stand: %s", err.Error())
	}
	return err
}
