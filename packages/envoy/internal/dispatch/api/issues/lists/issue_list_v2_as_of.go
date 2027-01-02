package lists

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueListAtACutText says what the /api/v2 issue lists answer at a past time and what they refuse there.
var IssueListAtACutText = "At a cut the route lists the issues that existed then, each as it stood then, and the filters, the order " +
	"and total read the same state. Each page is a read of its own: follow next, which keeps as_of, or send the " +
	"same as_of with every offset, and the pages are parts of one list, whatever is written after the cut. A write that began before the cut and " +
	"is stored only after it reads as made when it began, so it can still change the list between two pages. An " +
	"issue made after the cut is in no page. What the reader may read is what they may read now, at every " +
	"cut. A project made after the cut lists nothing. last_event_id " +
	"is absent, since it is the cursor of changed_after, which reads the present alone. Each of these is 400 " +
	"AS_OF_NOT_SERVED at a cut, and the refusal names it: route_status, claim=takeable, pinned=true, unread=true, " +
	"changed_after, continuation=true, the page_token of a continued list, " +
	issueListIncludesRefusedAtACutText() + ", check_in, q, open_asks=true, roots=true, claim=unclaimed and ancestor."

var issueListIncludesRefusedAtACut = []struct{ name, reason string }{
	{"steps", "a step's record is rewritten in place, so no record gives the steps at a past time"},
	{"plan_facts", "a run's record is rewritten in place, so no record gives the facts of an issue's plans and runs at a past time"},
	{"billing_owner_email", "a project's default assignee keeps no history"},
	{"check_in", "a check-in keeps only its newest state"},
}

func issueListIncludesRefusedAtACutText() string {
	forms := make([]string, 0, len(issueListIncludesRefusedAtACut))
	for _, include := range issueListIncludesRefusedAtACut {
		forms = append(forms, "include="+include.name)
	}
	return strings.Join(forms, ", ")
}

const issueRefAtACutText = " ref= follows the links of that time."

// IssueListAbsentFields are the members of a row that an /api/v2 issue list leaves out at a past time.
func IssueListAbsentFields() []asof.AbsentField {
	return append(asof.StillRequiring(requiredByBoardRow, asof.IssueListingFields("/items/*"),
		"/items/*/route_status", "/items/*/route_holder", "/items/*/route_status_reason",
		"/items/*/components/ids", "/items/*/components/unknown",
	), asof.AbsentField{Pointer: "/items/*/last_event_id", Reason: asof.ReasonPresentCursor})
}

const requiredByBoardRow = "The web app reads each issue of a list as a row of its Board, whose type requires this member, and asks for no past time."

// RefuseIssueListAtCut refuses the filters and the forms of an /api/v2 issue list that a past time
// does not answer. A handler calls it before it reads anything for one of them.
func RefuseIssueListAtCut(w http.ResponseWriter, r *http.Request, filters IssueFiltersV2) bool {
	const notFiltered = "a list at a past time does not filter by it"
	refuse := func(sent bool, form, reason string) error {
		return apiform.RefuseFormAtCut(r.Context(), sent, form, reason)
	}
	refusals := []error{
		refuse(filters.RouteStatus != "", "route_status", "the route roster keeps no history, so a list at a past time cannot filter by it"),
		refuse(filters.Claim == "takeable", "claim=takeable", "the session roster keeps no history, so no record says which claims could be taken at a past time"),
		refuse(filters.Pinned, "pinned", "a person's pins keep no history, so a list at a past time cannot filter by them"),
		refuse(filters.Unread, "unread", "a person's read marks keep no history, so a list at a past time cannot filter by them"),
		refuse(filters.ChangedAfter != nil, "changed_after", "it follows the changes up to the present"),
		refuse(filters.Continuation, "continuation", "a continued list reads each issue as it stands now; read a list at a past time by the next of each page"),
		refuse(filters.PageToken != nil && core.V2Page(r) == nil, "page_token", "it names a page of a continued list, which reads each issue as it stands now; read a list at a past time by the next of each page"),
	}
	for _, include := range issueListIncludesRefusedAtACut {
		refusals = append(refusals, refuse(slices.Contains(filters.Include, include.name), "include="+include.name, include.reason))
	}
	refusals = append(refusals,
		refuse(filters.CheckIn != nil, "check_in", "a check-in keeps only its newest state, so a list at a past time cannot filter by it"),
		refuse(strings.TrimSpace(filters.Q) != "", "q", notFiltered),
		refuse(filters.OpenAsks, "open_asks", notFiltered),
		refuse(filters.Roots, "roots", notFiltered),
		refuse(filters.Claim == "unclaimed", "claim=unclaimed", notFiltered),
		refuse(filters.Ancestor != nil, "ancestor", notFiltered),
	)
	return core.RefuseAtCut(w, r, refusals...)
}

const (
	issueListV2SharedParameters = issueListFiltersV2Parameters + 1
)

var issueProgressLateralV2AtCut = issuekit.IssueProgressLateralOf(true, issuekit.IssueChildSeen("$19"))

var issueListFiltersV2AtCut = `where ` + issueListProjectFilterV2 + `
		  and ` + IssueListStatusFilter + `
		  and ` + issueListParentFilterV2 + strings.Replace(IssueListFilterTermsAfterParent, IssueListOpenFilter, issueListOpenFilterAtCut, 1) + `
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
	const chain = listingChainAtCut
	param := NextParameters(issueListV2SharedParameters)
	keys, cut := param(), param()+`::timestamptz`
	fetch, offset := param(), param()
	behind := ""
	if k.behind {
		behind = `
		where ` + k.order.keyset().After(issueListV2SharedParameters+5)
	}
	rows := asof.IssueRowsAtCut(cut, listingChangedAtCut)
	values := listingValuesSeenV2
	values.RankRevision = store.StoredIssueRankRevision("i.key")
	ordered, closedAsked := k.order.columns(), apiissues.ListingClosedAskedAtCut
	if k.order.closed() {
		closedAsked = `true`
	}
	return `with recursive ` + issuekit.PrioritiesLiveAtCutTerm + `, ` +
		IssueAdvancesFilterTermsWalking(`priorities_live_at_cut n on n.id = newest.to_id`, true, issueSeenV2("$19")) + `, ` +
		listingChangedTermAtCut(cut, issueListProjectFilterV2, `($4::timestamptz is not null or $18::timestamptz is not null)`, closedAsked) + `, ` +
		issuePriorityFilterTermsAtCut(rows, cut, issueListProjectFilterV2) + `, matched as (
		select ` + ordered + `
		from ` + rows + ` i
		` + issueListFiltersV2AtCut + `
		  and (` + keys + `::text[] is null or i.key = any(` + keys + `))
	), fetched as materialized (
		select ` + ordered + `
		from matched i` + behind + `
		order by ` + k.order.terms() + `
		limit ` + fetch + ` offset ` + offset + `
	), page as (
		select i.key, ` + k.order.place() + ` as place from fetched i
		order by ` + k.order.terms() + `
		limit greatest(` + fetch + `::bigint - 1, 0)
	), listed as (
		select p.key, p.place, true as in_page from page p
		union all
		select (select m.key from matched m limit 1), null, false where not exists (select 1 from page)
	), built as (
		select ` + issueListRowColumns + `, listed.place, listed.in_page
		from listed cross join lateral (select one.* from issues one where one.key = listed.key offset 0) i
	), subjects as (
		select key from built
	), ` + refs.IssueChainTermByKey(chain, "built i", issueSeenV2("$19"), false) + `, ` +
		issueKeyedSummaryTermsReading(chain, issuekit.IssueAdvancesLiveAtCut, issueComponentsTermsAtCutOn(chain)) + `
	select (select count(*) from matched) as total, (select count(*) from fetched) = ` + fetch + ` as more, i.place, i.in_page,
	       ` + issueSummaryColumnsV2Of(values) + `, null::jsonb, null::bigint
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
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, page, next), apiissues.IssueListIncludes{}, "")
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
	err = s.issueSummariesAtTheCut(ctx, summaries, place)
	for index := range items {
		items[index].Progress.IssueProgress = items[index].IssueSummary.Progress
	}
	return items, total, next, err
}
