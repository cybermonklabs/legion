package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/pull-requests", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "List the pull requests Dispatch credits to this issue, including closed ones, by repository and number. " +
			"An external link alone does not credit a pull request. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset, revision}. Revision is an opaque string for the full ordered list; discard pages whose revisions differ. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssuePullRequestsV2,
		Resource: "pull-requests", Kind: routing.KindCollection,
		Query:       core.PageQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: pageOfIssuePullRequestV2{}},
		Refusals:    core.ListRefusals(documentkit.IssueMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})

type issuePullRequestV2 struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

type pageOfIssuePullRequestV2 struct {
	core.Page[issuePullRequestV2] `dispatch:"private"`
	Revision                      string `json:"revision"`
}

const issuePullRequestsPage = `
	with credited as materialized (
		select h.repo, h.number, h.state from pull_request_heads h
		where h.issue_key = $1 and ` + delivery.HeadWinsItsSpellings + `
	), selected as (
		select repo, number, state from credited
		order by lower(repo), number limit $2 offset $3
	)
	select exists (select 1 from issues where key = $1), count(*),
		encode(sha256(convert_to(coalesce(jsonb_agg(to_jsonb(credited) order by lower(repo), number), '[]'::jsonb)::text, 'UTF8')), 'hex'),
		(select coalesce(jsonb_agg(to_jsonb(selected) order by lower(repo), number), '[]'::jsonb) from selected)
	from credited`

func (s *Server) listIssuePullRequestsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[core.PageQuery](r)
	var pulls []issuePullRequestV2
	var total int
	var held bool
	var revision string
	if !access.HidesIssue(r.Context(), key) {
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), issuePullRequestsPage, key, query.Limit, query.Offset).Scan(&held, &total, &revision, &pulls); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if !held {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	routing.WriteJSON(w, http.StatusOK, pageOfIssuePullRequestV2{Page: core.NewPage(pulls, total, query), Revision: revision})
}
