package issues

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/pull-requests", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Read: core.ReadNoHistory,
		Description: "List the pull requests Dispatch credits to this issue, including closed ones, by repository and number. " +
			"An external link alone does not credit a pull request. One that belongs to an issue that you do not see, or that such an issue links, or whose title or branch names one, is left out, also of total. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset, revision}. Revision is an opaque string for the full ordered list; discard pages whose revisions differ. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssuePullRequestsV2,
		Resource: "pull-requests", Kind: routing.KindCollection,
		Query:    core.PageQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: pageOfIssuePullRequestV2{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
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
			and ($4::text[] is null or exists (select from unnest($4::text[], $5::integer[]) seen(repo, number) where seen.repo = h.repo and seen.number = h.number))
	), selected as (
		select repo, number, state from credited
		order by lower(repo), number limit $2 offset $3
	)
	select exists (select 1 from issues where key = $1), count(*),
		encode(sha256(convert_to(coalesce(jsonb_agg(to_jsonb(credited) order by lower(repo), number), '[]'::jsonb)::text, 'UTF8')), 'hex'),
		(select coalesce(jsonb_agg(to_jsonb(selected) order by lower(repo), number), '[]'::jsonb) from selected)
	from credited`

const issuePullRequestKeys = `
	select h.repo, h.number from pull_request_heads h
	where h.issue_key = $1 and ` + delivery.HeadWinsItsSpellings

func (s *Server) issuePullRequestsSeen(ctx context.Context, key string) (repos []string, numbers []int, err error) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return nil, nil, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, issuePullRequestKeys, key)
	if err != nil {
		return nil, nil, err
	}
	pulls, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.PullRequestKey])
	if err != nil {
		return nil, nil, err
	}
	pulls, err = core.PullRequestsSeen(ctx, s.Deps.Store.Pool, viewer, pulls, func(pull delivery.PullRequestKey) delivery.PullRequestKey { return pull })
	repos, numbers = make([]string, len(pulls)), make([]int, len(pulls))
	for i, pull := range pulls {
		repos[i], numbers[i] = pull.Repo, pull.Number
	}
	return repos, numbers, err
}

func (s *Server) listIssuePullRequestsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[core.PageQuery](r)
	var pulls []issuePullRequestV2
	var total int
	var held bool
	var revision string
	if !access.HidesIssue(r.Context(), key) {
		repos, numbers, err := s.issuePullRequestsSeen(r.Context(), key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), issuePullRequestsPage, key, query.Limit, query.Offset, repos, numbers).Scan(&held, &total, &revision, &pulls); err != nil {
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
