package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/pull-requests", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "List the pull requests Dispatch credits to this issue, including closed ones, by repository and number. " +
			"An external link alone does not credit a pull request. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssuePullRequestsV2,
		Resource: "pull-requests", Kind: kindCollection,
		Query:    pageQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[issuePullRequestV2]{}},
		Refusals: listRefusals(issueMissingRefusal),
	}
})

type issuePullRequestV2 struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

// Read the total and page in one statement, including when offset is past the last row.
const issuePullRequestsPage = `
	with credited as materialized (
		select h.repo, h.number, h.state from pull_request_heads h
		where h.issue_key = $1 and ` + delivery.HeadWinsItsSpellings + `
	), selected as (
		select repo, number, state from credited
		order by lower(repo), number limit $2 offset $3
	)
	select (select count(*) from credited),
		coalesce(jsonb_agg(to_jsonb(selected) order by lower(repo), number), '[]'::jsonb)
	from selected`

func (s *server) listIssuePullRequestsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[pageQuery](r)
	var pulls []issuePullRequestV2
	var total int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), issuePullRequestsPage, key, query.Limit, query.Offset).Scan(&total, &pulls); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(pulls, total, query))
}
