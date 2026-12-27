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
	rankScopeProjects
)

type rankListingTexts struct {
	present, routed   listingTexts
	atCut, pagedAtCut string
}

const (
	rankArmAllV1    = `($1::text = '')`
	rankArmAllV2    = `(cardinality($1::text[]) = 0)`
	rankArmOne      = `(i.project_key = $1::text)`
	rankArmProjects = `(i.project_key = any($1::text[]))`
)

var (
	rankListingsV1, rankListingsV1Limited = rankListingsV1Of(false), rankListingsV1Of(true)
	rankListingsV2, rankListingsV2Limited = rankListingsV2Of(false), rankListingsV2Of(true)

	reverseStatusListingsV2, reverseStatusListingsV2Limited = reverseStatusListingsV2Of(false), reverseStatusListingsV2Of(true)
)

func rankListingsV1Of(limited bool) [rankScopeProjects]rankListingTexts {
	order := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})
	return [rankScopeProjects]rankListingTexts{
		rankScopeAll:        rankListingTextsOf(false, rankArmAllV1, order, true, limited),
		rankScopeOneProject: rankListingTextsOf(false, rankArmOne, order, true, limited),
	}
}

func rankListingsV2Of(limited bool) map[bool][rankScopeProjects + 1]rankListingTexts {
	texts := map[bool][rankScopeProjects + 1]rankListingTexts{}
	for _, descending := range []bool{false, true} {
		order := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank, Descending: descending})
		var scoped [rankScopeProjects + 1]rankListingTexts
		for scope, arm := range [rankScopeProjects + 1]string{rankScopeAll: rankArmAllV2, rankScopeOneProject: rankArmOne, rankScopeProjects: rankArmProjects} {
			scoped[scope] = rankListingTextsOf(true, arm, order, true, limited)
		}
		texts[descending] = scoped
	}
	return texts
}

func reverseStatusListingsV2Of(limited bool) rankListingTexts {
	return rankListingTextsOf(true, issueListProjectFilterV2,
		issueStatusCase+` desc, i.rank desc, i.created_at desc, i.key desc`, false, limited)
}

func rankScopeOf(projects int) rankScope {
	return rankScope(min(projects, int(rankScopeProjects)))
}

func rankListingTextsOf(v2 bool, arm, order string, indexed, limited bool) rankListingTexts {
	filters, projectArm, parameters := issueListFilters, issueListProjectFilter, issueListFiltersParameters
	if v2 {
		filters, projectArm, parameters = issueListFiltersV2, issueListProjectFilterV2, issueListFiltersV2Parameters
	}
	filters = strings.Replace(filters, projectArm, arm, 1)
	priorityTerms := issuePriorityFilterTermsOver(arm, limited)
	build := func(pinned, paged, routed bool, source issueListingSource) string {
		filters := filters
		if routed {
			parameter := parameters + 3
			if pinned {
				parameter++
			}
			filters += "\n\t\tand " + routeStatusPredicate(parameter)
		}
		pageFilters := ""
		if indexed && paged && source != listingAtCut {
			pageFilters = "where " + arm + " and exists (select 1 " +
				strings.Replace(filters, "where "+arm, "where true", 1) + " offset 0)"
		}
		return orderedIssueListingQuery(filters, priorityTerms, parameters, pinned, paged, true, source, order, pageFilters, limited)
	}
	shapes := func(source issueListingSource, routed bool) listingShapes {
		return listingShapesOf(func(pinned, paged bool) string { return build(pinned, paged, routed, source) })
	}
	texts := rankListingTexts{present: listingTexts{
		walk: shapes(listingWalk, false), stored: shapes(listingStored, false), resolved: shapes(listingResolved, false),
	}}
	if indexed {
		texts.routed = listingTexts{walk: shapes(listingWalk, true), stored: shapes(listingStored, true), resolved: shapes(listingResolved, true)}
	}
	if !v2 {
		texts.atCut, texts.pagedAtCut = build(false, false, false, listingAtCut), build(false, true, false, listingAtCut)
	}
	return texts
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

func indexedPageTerms(filters, pageFilters, pinnedJoin, order string, parameter int, columns string) (string, string) {
	terms := fmt.Sprintf(`page as materialized (
		select i.key from issues i%s
		%s
		order by %s
		limit $%d offset $%d
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select i.key from issues i%s
		%s
		limit 1), false where not exists (select 1 from page)
	)`, pinnedJoin, pageFilters, order, parameter, parameter+1, pinnedJoin, filters)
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
