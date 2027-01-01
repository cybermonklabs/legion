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
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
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
		refuse(filters.Continuation, "continuation", "a continued list reads each issue as it stands now; read a list at a past time by the next of each page"),
		refuse(filters.PageToken != nil && core.V2Page(r) == nil, "page_token", "it names a page of a continued list, which reads each issue as it stands now; read a list at a past time by the next of each page"),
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

type issueListV2AtCutKey struct {
	order  v2Order
	behind bool
}

var issueListV2AtCutQueries = func() map[issueListV2AtCutKey]string {
	queries := make(map[issueListV2AtCutKey]string, 2*len(v2Orders))
	for _, order := range v2Orders {
		for _, behind := range []bool{false, true} {
			key := issueListV2AtCutKey{order: order, behind: behind}
			queries[key] = issueListV2AtCutQuery(key)
		}
	}
	return queries
}()

func issueListV2AtCutQuery(k issueListV2AtCutKey) string {
	const chain = core.IssueListV2ChainAtCut
	param := NextParameters(issueListV2SharedParameters)
	keys, cut := param(), param()+`::timestamptz`
	fetch, offset := param(), param()
	behind := ""
	if k.behind {
		behind = `
		where ` + k.order.keyset().After(issueListV2SharedParameters+5)
	}
	rows := asof.IssueRowsAtCut(cut, core.ListingChangedAtCut)
	values := listingValuesSeenV2
	values.RankRevision = store.StoredIssueRankRevision("i.key")
	return `with recursive ` + issuekit.PrioritiesLiveAtCutTerm + `, ` +
		IssueAdvancesFilterTermsWalking(`priorities_live_at_cut n on n.id = newest.to_id`, true, issueSeenV2("$19")) + `, ` +
		core.ListingChangedTermAtCut(cut, issueListProjectFilterV2, `($4::timestamptz is not null or $18::timestamptz is not null)`) + `, ` +
		core.IssuePriorityFilterTermsAtCut(rows, cut, issueListProjectFilterV2) + `, matched as (
		select i.key, i.status, i.rank, i.created_at
		from ` + rows + ` i
		` + issueListFiltersV2AtCut + `
		  and (` + keys + `::text[] is null or i.key = any(` + keys + `))
	), fetched as materialized (
		select i.key, i.status, i.rank, i.created_at, ` + k.order.place() + ` as place
		from matched i` + behind + `
		order by ` + k.order.terms() + `
		limit ` + fetch + ` offset ` + offset + `
	), page as (
		select i.key, i.place from fetched i
		order by ` + k.order.terms() + `
		limit greatest(` + fetch + `::bigint - 1, 0)
	), listed as (
		select p.key, p.place, true as in_page from page p
		union all
		select (select m.key from matched m limit 1), null, false where not exists (select 1 from page)
	), built as (
		select ` + core.IssueListRowColumns + `, listed.place, listed.in_page
		from listed cross join lateral (select one.* from issues one where one.key = listed.key offset 0) i
	), subjects as (
		select key from built
	), ` + refs.IssueChainTermByKey(chain, "built i", issueSeenV2("$19")) + `, ` +
		core.IssueKeyedSummaryTermsReading(chain, issuekit.IssueAdvancesLiveAtCut, issuekit.IssueComponentsTermsAtCutOn(chain)) + `
	select (select count(*) from matched) as total, (select count(*) from fetched) = ` + fetch + ` as more, i.place, i.in_page,
	       ` + issueSummaryColumnsV2Of(values) + `, null::bigint
	from built i
	` + issueKeyedSummaryJoinsReading(issueProgressLateralV2AtCut, "") + `
	order by ` + k.order.terms() + `
`
}

func (s *Server) answerIssueListV2AtCut(w http.ResponseWriter, r *http.Request, cut asof.Cut, order v2Order, shared []any, keys []string, page core.PageQuery, window keyset.Page) {
	items, total, next, err := s.readIssueListV2AtCut(r.Context(), cut, order, shared, keys, page.Offset, window)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, page, next), false, "")
}

func (s *Server) readIssueListV2AtCut(ctx context.Context, cut asof.Cut, order v2Order, shared []any, keys []string, offset int, window keyset.Page) ([]issueListItemV2, int, *string, error) {
	items, total := []issueListItemV2{}, 0
	var places []keyset.Place
	arguments := append(slices.Clone(shared[:issueListV2SharedParameters]), keys, cut.Time(), window.Fetch(), offset)
	arguments = append(arguments, order.keyset().Arguments(window.After)...)
	more := false
	err := s.QueryListingAtCut(ctx, issueListV2AtCutQueries[issueListV2AtCutKey{order: order, behind: window.After != nil}], arguments, func(rows pgx.Rows) error {
		actors := make(issuekit.ActorDecodeCache)
		var row issueListRowV2
		var inPage bool
		var values []*string
		targets := row.targets(&total, &more, &values, &inPage)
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
			place, err := order.keyset().ReadPlace(values)
			if err != nil {
				return err
			}
			items, places = append(items, item), append(places, place)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, nil, fmt.Errorf("list the issues at the cut: %w", err)
	}
	if more {
		places = append(places, nil)
	}
	_, next := keyset.Cut(window, places, placeItself)
	summaries := make([]*displaymodel.IssueSummary, len(items))
	place := asof.ElementsOf("/items")
	for index := range items {
		summaries[index] = &items[index].IssueSummary
		asof.LeaveOut(ctx, place(index)+"/last_event_id")
	}
	return items, total, next, s.IssueSummariesAtTheCut(ctx, summaries, place)
}
