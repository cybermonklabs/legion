package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
)

// rankScope is the project scope of an /api/v1 listing in the one board order, which picks its
// text: every project or one. /api/v2 writes its texts in that order with the rest of its own
// (issuePlainRankListingV2Query, v2Order).
type rankScope int

const (
	rankScopeAll rankScope = iota
	rankScopeOneProject
)

// rankListingTexts are one order's texts: the four shapes of each source of the present
// (listingTexts), the same shapes with the route_status filter in SQL (routed: its argument after
// the page's limit and offset, routeStatusPredicate), and the unpaged and paged texts at a cut.
type rankListingTexts struct {
	present, routed   listingTexts
	atCut, pagedAtCut string
}

// The project arms of a rank listing's scopes. Every project's keeps its parameter, as a test of
// no column that the plan answers once, so every text binds the same arguments; one project's is an
// equality the scan of issues_project_rank_order seeks.
const (
	rankArmAllV1 = `($1::text = '')`
	rankArmOne   = `(i.project_key = $1::text)`
)

// rankListingsV1 are /api/v1's texts in the one board order, by scope.
var rankListingsV1 = [...]rankListingTexts{
	rankScopeAll:        rankListingTextsOf(rankArmAllV1, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})),
	rankScopeOneProject: rankListingTextsOf(rankArmOne, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})),
}

// rankListingTextsOf writes one order's texts over /api/v1's filters, with arm for the project
// arm. Each page of the present reads straight from issues in order (orderedIssueListingQuery's
// pageFilters): the arm stays a condition of the scan, and every other filter is a test of each
// row behind OFFSET 0, so a generic plan, which multiplies the unknown selectivities of those
// filters down to one row, still reads the order's index into the page's limit instead of sorting
// every issue.
func rankListingTextsOf(arm, order string) rankListingTexts {
	filters := strings.Replace(issueListFilters, issueListProjectFilter, arm, 1)
	priorityTerms := issuePriorityFilterTermsOver(arm)
	build := func(pinned, paged, routed bool, source issueListingSource) string {
		filters := filters
		if routed {
			// The roster binds after the pinned login, the page's limit and its offset.
			parameter := issueListFiltersParameters + 3
			if pinned {
				parameter++
			}
			filters += "\n\t\tand " + routeStatusPredicate(parameter)
		}
		pageFilters := ""
		if paged && source != listingAtCut {
			pageFilters = "where " + arm + " and exists (select 1 " +
				strings.Replace(filters, "where "+arm, "where true", 1) + " offset 0)"
		}
		return orderedIssueListingQuery(filters, priorityTerms, issueListFiltersParameters, pinned, paged, true, source, order, pageFilters)
	}
	shapes := func(source issueListingSource, routed bool) listingShapes {
		return listingShapesOf(func(pinned, paged bool) string { return build(pinned, paged, routed, source) })
	}
	return rankListingTexts{
		present: listingTexts{walk: shapes(listingWalk, false), stored: shapes(listingStored, false), resolved: shapes(listingResolved, false)},
		routed:  listingTexts{walk: shapes(listingWalk, true), stored: shapes(listingStored, true), resolved: shapes(listingResolved, true)},
		atCut:   build(false, false, false, listingAtCut), pagedAtCut: build(false, true, false, listingAtCut),
	}
}

// routedQuery is the paged text from source with the route_status filter in SQL.
func (texts rankListingTexts) routedQuery(pinned bool, source issueListingSource) string {
	return texts.routed.selectText(pinned, true, source)
}

// rankListing is a listing's statement in the one board order: the text texts holds for pinned,
// paged and source, or for a route_status page of the present the routed text, with the roster it
// is judged by and that roster's argument (routeStatusRoster), which the caller binds after the
// page's limit and offset and fills each row's reach from. Such a page is cut in SQL like every
// other filter, so it reads the order's index to its limit. Where the roster cannot judge, it
// answers the unpaged text and no roster, and the listing judges its candidates as before. It
// writes a refusal itself and answers false.
func (s *server) rankListing(
	w http.ResponseWriter, r *http.Request, texts rankListingTexts, pinned, paged bool, source issueListingSource, routeStatus string,
) (string, *routeRoster, []byte, bool) {
	if !paged || routeStatus == "" || source == listingAtCut {
		return texts.query(pinned, paged, source), nil, nil, true
	}
	roster, argument, ok := s.routeStatusRoster(w, r, routeStatus)
	switch {
	case !ok:
		return "", nil, nil, false
	case roster == nil:
		return texts.query(pinned, false, source), nil, nil, true
	}
	return texts.routedQuery(pinned, source), roster, argument, true
}

// indexedPageTerms are a paged listing's `page` and `listed` terms read straight from issues in
// order, through an index of that order, where the listing's pageFilters let it (rankListingTextsOf),
// with no `filtered` term to sort; and the select's columns, total first, which counts the issues
// filters match. limit and offset name the parameters of the page's limit and offset.
func indexedPageTerms(filters, pageFilters, pinnedJoin, order, limit, offset, columns string) (string, string) {
	terms := fmt.Sprintf(`page as materialized (
		select i.key from issues i%s
		%s
		order by %s
		limit %s offset %s
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select i.key from issues i%s
		%s
		limit 1), false where not exists (select 1 from page)
	)`, pinnedJoin, pageFilters, order, limit, offset, pinnedJoin, filters)
	return terms, "(select count(*) from issues i" + pinnedJoin + "\n\t\t" + filters + ") as total, listed.in_page,\n\t       " + columns
}

// query is the text a listing sends from source: at a cut, /api/v1's text for one (a pinned
// listing at a cut is refused before it reads), and otherwise the shape pinned and paged pick of
// the source of the present.
func (texts rankListingTexts) query(pinned, paged bool, source issueListingSource) string {
	if source == listingAtCut {
		if paged {
			return texts.pagedAtCut
		}
		return texts.atCut
	}
	return texts.present.selectText(pinned, paged, source)
}
