package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// rankScope is the project scope of a listing in the one board order, which picks its text: every
// project, one project, or (on /api/v2) several.
type rankScope int

const (
	rankScopeAll rankScope = iota
	rankScopeOneProject
	rankScopeProjects
)

// rankListingTexts are one order's texts: the four shapes of each source of the present
// (listingTexts), the same shapes with the route_status filter in SQL (routed: its argument after
// the page's limit and offset, routeStatusPredicate), and /api/v1's unpaged and paged texts at a
// cut.
type rankListingTexts struct {
	present, routed   listingTexts
	atCut, pagedAtCut string
}

// The project arms of a rank listing's scopes. Every project's keeps its parameter, as a test of
// no column that the plan answers once, so every text binds the same arguments; one project's is an
// equality the scan of issues_project_rank_order seeks, and /api/v2 binds that project as $1 alone.
const (
	rankArmAllV1    = `($1::text = '')`
	rankArmAllV2    = `(cardinality($1::text[]) = 0)`
	rankArmOne      = `(i.project_key = $1::text)`
	rankArmProjects = `(i.project_key = any($1::text[]))`
)

var (
	// rankListingsV1 are /api/v1's texts in the one board order, by scope: each scope before
	// rankScopeProjects, since /api/v1 names one project at most.
	rankListingsV1 = [rankScopeProjects]rankListingTexts{
		rankScopeAll:        rankListingTextsOf(false, rankArmAllV1, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), true, false),
		rankScopeOneProject: rankListingTextsOf(false, rankArmOne, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), true, false),
	}
	// rankListingsV2 are /api/v2's texts in the one board order, by whether they read it
	// descending, then by scope.
	rankListingsV2 = func() map[bool][rankScopeProjects + 1]rankListingTexts {
		texts := map[bool][rankScopeProjects + 1]rankListingTexts{}
		for _, descending := range []bool{false, true} {
			order := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank, Descending: descending})
			var scoped [rankScopeProjects + 1]rankListingTexts
			for scope, arm := range [rankScopeProjects + 1]string{rankScopeAll: rankArmAllV2, rankScopeOneProject: rankArmOne, rankScopeProjects: rankArmProjects} {
				scoped[scope] = rankListingTextsOf(true, arm, order, true, false)
			}
			texts[descending] = scoped
		}
		return texts
	}()
	rankListingsAfterV2 = func() [rankScopeProjects + 1]rankListingTexts {
		order := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})
		var scoped [rankScopeProjects + 1]rankListingTexts
		for scope, arm := range [rankScopeProjects + 1]string{rankArmAllV2, rankArmOne, rankArmProjects} {
			scoped[scope] = rankListingTextsOf(true, arm, order, true, true)
		}
		return scoped
	}()
	// reverseStatusListingsV2 are /api/v2's texts for sort=-status: every term of the status order
	// reversed, in main's terms, so the read with no sort and this one list ties as mirror images.
	reverseStatusListingsV2 = rankListingTextsOf(true, issueListProjectFilterV2,
		issueStatusCase+` desc, i.rank desc, i.created_at desc, i.key desc`, false, false)
)

// rankScopeOf is the scope of a listing that names projects.
func rankScopeOf(projects int) rankScope {
	return rankScope(min(projects, int(rankScopeProjects)))
}

// rankListingTextsOf writes one order's texts over /api/v1's filters or /api/v2's (v2), with arm
// for the project arm. indexed reads each page of the present straight from issues in order
// (orderedIssueListingQuery's pageFilters): the arm stays a condition of the scan, and every other
// filter is a test of each row behind OFFSET 0, so a generic plan, which multiplies the unknown
// selectivities of those filters down to one row, still reads the order's index into the page's
// limit instead of sorting every issue.
func rankListingTextsOf(v2 bool, arm, order string, indexed, after bool) rankListingTexts {
	filters, projectArm, parameters := issueListFilters, issueListProjectFilter, issueListFiltersParameters
	if v2 {
		filters, projectArm, parameters = issueListFiltersV2, issueListProjectFilterV2, issueListFiltersV2Parameters
	}
	filters = strings.Replace(filters, projectArm, arm, 1)
	priorityTerms := issuePriorityFilterTermsOver(arm)
	build := func(pinned, paged, routed bool, source issueListingSource) string {
		filters := filters
		if routed {
			// The roster binds after the pinned login, the page's limit and its offset.
			parameter := parameters + 3
			if pinned {
				parameter++
			}
			filters += "\n\t\tand " + routeStatusPredicate(parameter)
		}
		pageFilters, afterPredicate := "", ""
		if indexed && paged && source != listingAtCut {
			pageFilters = "where " + arm + " and exists (select 1 " +
				strings.Replace(filters, "where "+arm, "where true", 1) + " offset 0)"
			if after {
				first := parameters + 3
				if pinned {
					first++
				}
				afterPredicate = fmt.Sprintf(`(i.rank, i.created_at, i.key collate "C") > ($%d::text, $%d::timestamptz, $%d::text)`, first, first+1, first+2)
				pageFilters += " and " + afterPredicate
			}
		}
		return orderedIssueListingQuery(filters, priorityTerms, parameters, pinned, paged, true, source, order, pageFilters, afterPredicate)
	}
	shapes := func(source issueListingSource, routed bool) listingShapes {
		return listingShapesOf(func(pinned, paged bool) string { return build(pinned, paged, routed, source) })
	}
	texts := rankListingTexts{present: listingTexts{
		walk: shapes(listingWalk, false), stored: shapes(listingStored, false), resolved: shapes(listingResolved, false),
	}}
	if indexed && !after {
		texts.routed = listingTexts{walk: shapes(listingWalk, true), stored: shapes(listingStored, true), resolved: shapes(listingResolved, true)}
	}
	if !v2 {
		texts.atCut, texts.pagedAtCut = build(false, false, false, listingAtCut), build(false, true, false, listingAtCut)
	}
	return texts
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
// filters match. parameter binds the page's limit and parameter+1 its offset.
func indexedPageTerms(filters, pageFilters, afterPredicate, pinnedJoin, order string, parameter int, columns string) (string, string) {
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
	if afterPredicate != "" {
		// Count the continuation in the existing count scan, not by admitting an extra
		// row to the page's joins and sort. Both counts use the page's snapshot and filters.
		terms += fmt.Sprintf(`, page_counts as materialized (
			select count(*) as total, count(*) filter (where %s) > $%d as has_next
			from issues i%s %s
		)`, afterPredicate, parameter, pinnedJoin, filters)
		return terms, "(select total from page_counts) as total, listed.in_page, (select has_next from page_counts) as has_next,\n\t       " + columns
	}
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

type issueRankCursor struct {
	Rank      string    `json:"rank"`
	CreatedAt time.Time `json:"created_at"`
	Key       string    `json:"key"`
}

func decodeIssueRankCursor(value string) (*issueRankCursor, error) {
	refusal := errorf(apicode.InvalidQuery, "cursor must be a next_cursor from an ascending board-ranked issues page")
	if len(value) > 4096 {
		return nil, refusal
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, refusal
	}
	var cursor issueRankCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.CreatedAt.IsZero() ||
		cursor.Rank == "" || cursor.Key == "" || !text.Storable(cursor.Rank) || !text.Storable(cursor.Key) {
		return nil, refusal
	}
	return &cursor, nil
}

type issueCollectionPage struct {
	page[displaymodel.IssueSummary]
	NextCursor string `json:"next_cursor,omitempty"`
}

type issueCollectionRead struct {
	viewer model.Viewer
	keyset bool
	after  *issueRankCursor
}

func (r *issueCollectionRead) scoped() bool {
	return r != nil && !viewerSeesEveryRow(r.viewer)
}

// scopedIssueCollection applies the issue-detail project predicate to the project of each
// issue already in the query. Both the index walk and all counts read the same visible relation.
func scopedIssueCollection(query string, parameter int) string {
	visibility := access.ProjectClause("visible.project_key", fmt.Sprintf("$%d", parameter))
	return strings.Replace(query, "with recursive ", `with recursive issues as not materialized (
		select visible.*, visible.ctid from public.issues visible where `+visibility+`
	), `, 1)
}

func visibleIssueSummaryLinks(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	var keys []string
	for i := range issues {
		row := &issues[i]
		keys = append(keys, row.BlockedBy...)
		if row.Parent != nil {
			keys = append(keys, *row.Parent)
		}
		if row.PriorityFrom != nil {
			keys = append(keys, *row.PriorityFrom)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	seen, err := seenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	visible := make(map[string]bool, len(seen))
	for _, key := range seen {
		visible[key] = true
	}
	keep := func(keys []string) []string {
		out := keys[:0]
		for _, key := range keys {
			if visible[key] {
				out = append(out, key)
			}
		}
		return out
	}
	for i := range issues {
		row := &issues[i]
		row.BlockedBy = keep(row.BlockedBy)
		row.Needs = row.BlockedBy
		if row.Parent != nil && !visible[*row.Parent] {
			row.Parent = nil
		}
		if row.PriorityFrom != nil && !visible[*row.PriorityFrom] {
			row.PriorityFrom = nil
			row.ResolvedPriority = row.Priority
		}
	}
	return nil
}

func issueCollectionAnswer(issues []displaymodel.IssueSummary, total int, requested pageQuery, hasNext bool) issueCollectionPage {
	next := ""
	if hasNext && len(issues) != 0 {
		last := issues[len(issues)-1]
		bits, err := json.Marshal(issueRankCursor{Rank: last.Rank, CreatedAt: last.CreatedAt.UTC(), Key: last.Key})
		if err != nil {
			panic("encode board-ranked issues cursor: " + err.Error())
		}
		next = base64.RawURLEncoding.EncodeToString(bits)
	}
	return issueCollectionPage{page: newPage(issues, total, requested), NextCursor: next}
}
