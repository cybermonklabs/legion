package checks

import (
	"context"

	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var resultMissingRefusal = apicode.Refusal{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound}

const (
	reasonNoPullRequest = "no_pull_request"
	reasonNoRepository  = "no_repository"
)

type issueChecksV2Query struct {
	core.PageQuery `dispatch:"private"`
	core.AsOfQuery `dispatch:"private"`
	At             string  `query:"at"`
	Results        string  `query:"results" enum:"standing"`
	Comparisons    string  `query:"comparisons" enum:"none"`
	Check          *string `query:"check"`
}

type checkV2 struct {
	displaymodel.CheckBlock
	ComparedNothing string `json:"compared_nothing,omitempty" enum:"no_pull_request,no_repository,repository_unreadable,no_github_reader,read_failed,not_merged,no_pull_request_on_branches"`
}

type issueChecksV2 struct {
	core.Page[checkV2]     `dispatch:"private"`
	Issue                  string `json:"issue"`
	VerificationArtifactID string `json:"verification_artifact_id"`
}

type RetractResultStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *Server) listIssueChecksV2(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, apiissues.CheckResultsReadBound)
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	if checkkit.RefuseCommitAtCut(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[issueChecksV2Query](r)
	view := checkkit.ResultsView{Standing: query.Results != "", NoComparisons: query.Comparisons != "", QueueWriters: true, PlaceAtACut: placeInPage(query.PageQuery)}
	if query.Check != nil {
		view.Check = *query.Check
		if view.Standing || view.Check == "" {
			core.WriteError(w, r, apicode.InvalidQuery, "give either results=standing or one nonempty check")
			return
		}
	}
	if view.NoComparisons && !view.Standing {
		core.WriteError(w, r, apicode.InvalidQuery, "comparisons=none requires results=standing")
		return
	}
	if query.At != checkkit.NoCommitNamed && !commitid.Valid(query.At) {
		core.WriteError(w, r, apicode.InvalidQuery, "at must be a commit of "+commitid.Words)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	read, reader, err := checkkit.Of(s.Server).ReadIssueChecksView(r.Context(), key, query.At, credential.ReadOnly, nil, trees, view)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	checks := make([]checkV2, len(read.Checks))
	for index, check := range read.Checks {
		checks[index] = checkV2{CheckBlock: check, ComparedNothing: comparedNothingV2(r.Context(), reader, check)}
	}
	routing.WriteJSON(w, http.StatusOK, issueChecksV2{
		Page: core.PageOf(checks, query.PageQuery), Issue: read.Issue, VerificationArtifactID: read.VerificationArtifactID,
	})
}

func placeInPage(page core.PageQuery) func(index int) string {
	at := asof.ElementsOf("/items")
	return func(index int) string {
		if index < page.Offset || index-page.Offset >= page.Limit {
			return ""
		}
		return at(index - page.Offset)
	}
}

func comparedNothingV2(ctx context.Context, reader *checkkit.ComparisonReader, check displaymodel.CheckBlock) string {
	if check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
		return check.ComparedNothing
	}
	if repo, answered := reader.RepositoryOf(ctx, check.IssueKey); answered && repo == nil {
		return reasonNoRepository
	}
	return reasonNoPullRequest
}

func (s *Server) putResultStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireResultV2(w, r, id) {
		return
	}
	body := core.V2Body[RetractResultStateInput](r)
	actor, ok := s.RequireActor(w, r, body.Actor)
	if !ok {
		return
	}
	body.Reason = RetractionReason(body.Reason)
	if err := RetractionReasonRefusal(body.Reason); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.retractCheckResultAs(w, r, actor, id, body.Reason, RetractionUnchangedBy(body, actor),
		func(q core.Queryer, _ model.CheckResultRetraction) (core.WriteAnswer, error) {
			result, err := readRetractedCheckResult(r.Context(), q, id)
			return core.WriteAnswer{Status: http.StatusOK, Body: result}, err
		})
}

func readRetractedCheckResult(ctx context.Context, q core.Queryer, id string) (displaymodel.CheckResult, error) {
	result, err := readCheckResult(ctx, q, id)
	if err != nil {
		return displaymodel.CheckResult{}, err
	}
	retraction, err := standingRetraction(ctx, q, id)
	if err != nil {
		return displaymodel.CheckResult{}, err
	}
	if err := core.WithholdUnseenSupersession(ctx, q, &result); err != nil {
		return displaymodel.CheckResult{}, fmt.Errorf("read the result that %s supersedes: %w", id, err)
	}
	result.Retracted = &retraction
	return result, nil
}
