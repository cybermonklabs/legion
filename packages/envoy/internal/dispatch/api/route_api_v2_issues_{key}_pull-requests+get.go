package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Method:     http.MethodGet, Pattern: "/issues/{key}/pull-requests", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "List the pull requests Dispatch credits to this issue, including closed ones, by repository and number. " +
			"An external link alone does not credit a pull request. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset, revision}. Revision is an opaque string for the full ordered list; discard pages whose revisions differ. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&server{Server: s}).listIssuePullRequestsV2,
		Resource: "pull-requests", Kind: core.KindCollectionForAPI,
		Query:    core.PageQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: pageOfIssuePullRequestV2{}},
		Refusals: core.ListRefusals(core.IssueMissingRefusal),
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
			and ($6::boolean or exists (select from unnest($4::text[], $5::int[]) admitted(repo, number)
				where lower(admitted.repo) = lower(h.repo) and admitted.number = h.number))
	), selected as (
		select repo, number, state from credited
		order by lower(repo), number limit $2 offset $3
	)
	select exists (select 1 from issues where key = $1), count(*),
		encode(sha256(convert_to(coalesce(jsonb_agg(to_jsonb(credited) order by lower(repo), number), '[]'::jsonb)::text, 'UTF8')), 'hex'),
		(select coalesce(jsonb_agg(to_jsonb(selected) order by lower(repo), number), '[]'::jsonb) from selected)
	from credited`

func (s *server) listIssuePullRequestsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[core.PageQuery](r)
	var pulls []issuePullRequestV2
	var total int
	var held bool
	var revision string
	if !access.HidesIssue(r.Context(), key) {
		ctx, tx, viewer, err := s.BeginItemRead(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		defer tx.Rollback(ctx)
		var repositories []string
		var numbers []int
		if !viewer.All && !viewer.EveryProject {
			rows, err := tx.Query(ctx, `select h.repo, h.number from pull_request_heads h
				where h.issue_key = $1 and `+delivery.HeadWinsItsSpellings, key)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.PullRequestKey])
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			uses, err := s.ReadPullRequestItemUses(ctx, tx, viewer, candidates)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			for i, candidate := range candidates {
				if !uses[i].Hidden && !uses[i].UnobservedKind {
					repositories, numbers = append(repositories, candidate.Repo), append(numbers, candidate.Number)
				}
			}
		}
		if err := tx.QueryRow(ctx, issuePullRequestsPage, key, query.Limit, query.Offset, repositories, numbers, viewer.All || viewer.EveryProject).Scan(&held, &total, &revision, &pulls); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if !held {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	core.WriteJSON(w, http.StatusOK, pageOfIssuePullRequestV2{Page: core.NewPage(pulls, total, query), Revision: revision})
}
