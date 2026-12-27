package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
)

type rankScope int

const (
	rankScopeAll rankScope = iota
	rankScopeOneProject
)

type rankListingTexts struct {
	present, routed   listingTexts
	atCut, pagedAtCut string
}

const (
	rankArmAllV1 = `($1::text = '')`
	rankArmOne   = `(i.project_key = $1::text)`
)

type rankListings [2]rankListingTexts

func rankListingsV1Of(limited bool) rankListings {
	order := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})
	return rankListings{
		rankScopeAll:        rankListingTextsOf(rankArmAllV1, order, limited),
		rankScopeOneProject: rankListingTextsOf(rankArmOne, order, limited),
	}
}

var rankListingsV1, rankListingsV1Limited = rankListingsV1Of(false), rankListingsV1Of(true)

func rankListingTextsOf(arm, order string, limited bool) rankListingTexts {
	filters := strings.Replace(issueListFilters, issueListProjectFilter, arm, 1)
	priorityTerms := issuePriorityFilterTermsOver(arm, limited)
	build := func(pinned, paged, routed bool, source issueListingSource) string {
		filters := filters
		if routed {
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
		return orderedIssueListingQuery(filters, priorityTerms, issueListFiltersParameters, pinned, paged, true, source, order, pageFilters, limited)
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

func (texts rankListingTexts) routedQuery(pinned bool, source issueListingSource) string {
	return texts.routed.selectText(pinned, true, source)
}

func (s *server) rankListing(
	w http.ResponseWriter, r *http.Request, texts rankListingTexts, pinned, paged bool, source issueListingSource, routeStatus string, known *routeRoster,
) (string, *routeRoster, []byte, bool) {
	if !paged || routeStatus == "" || source == listingAtCut {
		return texts.query(pinned, paged, source), nil, nil, true
	}
	roster, argument, ok := s.routeStatusRoster(w, r, routeStatus, known)
	switch {
	case !ok:
		return "", nil, nil, false
	case roster == nil:
		return texts.query(pinned, false, source), nil, nil, true
	}
	return texts.routedQuery(pinned, source), roster, argument, true
}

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

func (texts rankListingTexts) query(pinned, paged bool, source issueListingSource) string {
	if source == listingAtCut {
		if paged {
			return texts.pagedAtCut
		}
		return texts.atCut
	}
	return texts.present.selectText(pinned, paged, source)
}
