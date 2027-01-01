package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RefuseIssueListAtCut refuses the filters and the forms of an /api/v2 issue list that a past time
// does not answer. A handler calls it before it reads anything for one of them.
func RefuseIssueListAtCut(w http.ResponseWriter, r *http.Request, filters IssueFiltersV2) bool {
	const notFiltered = "a list at a past time does not filter by it"
	refuse := func(sent bool, form, reason string) error {
		return apiform.RefuseFormAtCut(r.Context(), sent, form, reason)
	}
	return core.RefuseAtCut(w, r,
		refuse(filters.RouteStatus != "", "route_status", "the route roster keeps no history, so a list at a past time cannot filter by it"),
		refuse(filters.Claim == "takeable", "claim=takeable", "the session roster keeps no history, so no record says which claims could be taken at a past time"),
		refuse(filters.Pinned, "pinned", "a person's pins keep no history, so a list at a past time cannot filter by them"),
		refuse(filters.Unread, "unread", "a person's read marks keep no history, so a list at a past time cannot filter by them"),
		refuse(filters.ChangedAfter != nil, "changed_after", "it follows the changes up to the present"),
		refuse(filters.Continuation, "continuation", "a continued list reads each issue as it stands now; page a list at a past time with limit and offset, and send the same as_of each time"),
		refuse(filters.PageToken != nil, "page_token", "a continued list reads each issue as it stands now; page a list at a past time with limit and offset, and send the same as_of each time"),
		refuse(slices.Contains(filters.Include, "steps"), "include=steps", "a step's record is rewritten in place, so no record gives the steps at a past time"),
		refuse(slices.Contains(filters.Include, "billing_owner_email"), "include=billing_owner_email", "a project's default assignee keeps no history"),
		refuse(strings.TrimSpace(filters.Q) != "", "q", notFiltered),
		refuse(filters.OpenAsks, "open_asks", notFiltered),
		refuse(filters.Roots, "roots", notFiltered),
		refuse(filters.Claim == "unclaimed", "claim=unclaimed", notFiltered),
		refuse(filters.Ancestor != nil, "ancestor", notFiltered),
	)
}

const (
	issueListV2SharedParameters = issueListFiltersV2Parameters + 1
)

var issueProgressLateralV2AtCut = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from ` + issuekit.IssueCandidateChildren(`i.key`, `c.status, c.project_key`, `c`) + `
		where ` + issueSeenV2("$19")("c") + `
	) progress on true`

var issueListFiltersV2AtCut = `where ` + issueListProjectFilterV2 + `
		  and ` + IssueListStatusFilter + `
		  and ` + issueListParentFilterV2 + strings.Replace(IssueListFilterTermsAfterParent, IssueListOpenFilter, core.IssueListOpenFilterAtCut, 1) + `
		  and ` + issueListUpdatedToFilter + `
		  and ` + issueListAccessFilterV2

var issueListV2AtCutQueries = func() map[v2Order]string {
	queries := make(map[v2Order]string, len(v2Orders))
	for _, order := range v2Orders {
		queries[order] = issueListV2AtCutQuery(order)
	}
	return queries
}()

func issueListV2AtCutQuery(order v2Order) string {
	const chain = core.IssueListV2ChainAtCut
	param := NextParameters(issueListV2SharedParameters)
	keys, cut := param(), param()+`::timestamptz`
	named := `(` + keys + `::text[] is null or i.key = any(` + keys + `))`
	rows := asof.IssueRowsAtCut(cut, core.ListingChangedAtCut)
	values := listingValuesSeenV2
	values.RankRevision = store.StoredIssueRankRevision("i.key")
	return `with recursive ` + issuekit.PrioritiesLiveAtCutTerm + `, ` +
		IssueAdvancesFilterTermsWalking(`priorities_live_at_cut n on n.id = newest.to_id`, true, issueSeenV2("$19")) + `, ` +
		core.ListingChangedTermAtCut(cut, issueListProjectFilterV2+` and `+named, `($4::timestamptz is not null or $18::timestamptz is not null)`) + `, ` +
		core.IssuePriorityFilterTermsAtCut(rows, cut, issueListProjectFilterV2) + `, matched as (
		select i.key, i.status, i.rank, i.created_at
		from ` + rows + ` i
		` + issueListFiltersV2AtCut + `
		  and ` + named + `
	), page as (
		select i.key from matched i
		order by ` + order.terms() + `
		limit ` + param() + ` offset ` + param() + `
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select m.key from matched m limit 1), false where not exists (select 1 from page)
	), built as (
		select ` + core.IssueListRowColumns + `, listed.in_page
		from listed cross join lateral (select one.* from issues one where one.key = listed.key offset 0) i
	), subjects as (
		select key from built
	), ` + refs.IssueChainTermByKey(chain, "built i", issueSeenV2("$19")) + `, ` +
		core.IssueKeyedSummaryTermsReading(chain, issuekit.IssueAdvancesLiveAtCut, issuekit.IssueComponentsTermsAtCutOn(chain)) + `
	select (select count(*) from matched) as total, i.in_page,
	       ` + issueSummaryColumnsV2Of(values) + `, null::bigint
	from built i
	` + issueKeyedSummaryJoinsReading(issueProgressLateralV2AtCut, "") + `
	order by ` + order.terms() + `
`
}

func (s *Server) answerIssueListV2AtCut(w http.ResponseWriter, r *http.Request, cut asof.Cut, order v2Order, shared []any, keys []string, page core.PageQuery) {
	items, total, err := s.readIssueListV2AtCut(r.Context(), cut, order, shared, keys, page)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, page), false, "")
}

func (s *Server) readIssueListV2AtCut(ctx context.Context, cut asof.Cut, order v2Order, shared []any, keys []string, page core.PageQuery) ([]issueListItemV2, int, error) {
	items, total := []issueListItemV2{}, 0
	arguments := append(slices.Clone(shared[:issueListV2SharedParameters]), keys, cut.Time(), page.Limit, page.Offset)
	err := s.QueryListingAtCut(ctx, issueListV2AtCutQueries[order], arguments, func(rows pgx.Rows) error {
		actors := make(issuekit.ActorDecodeCache)
		var row issueListRowV2
		var inPage bool
		targets := row.targets(&total, &inPage)
		for rows.Next() {
			row = issueListRowV2{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			if !inPage {
				continue
			}
			item, err := row.resolve(actors)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list the issues at the cut: %w", err)
	}
	summaries := make([]*displaymodel.IssueSummary, len(items))
	place := asof.ElementsOf("/items")
	for index := range items {
		summaries[index] = &items[index].IssueSummary
		asof.LeaveOut(ctx, place(index)+"/last_event_id")
	}
	return items, total, s.IssueSummariesAtTheCut(ctx, summaries, place)
}
