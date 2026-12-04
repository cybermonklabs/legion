package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// issueListItemV2 is one row of GET /api/v2/issues and GET /api/v2/projects/{key}/issues:
// model.IssueSummary beside the id of the issue's newest event, null where the issue has none.
// model.IssueSummary and /api/v1 answers do not change.
type issueListItemV2 struct {
	model.IssueSummary
	LastEventID *int64 `json:"last_event_id"`
}

// issueListPageV2 is one page of GET /api/v2/issues and GET /api/v2/projects/{key}/issues:
// the list envelope whose total can be null (logPage), over issueListItemV2 rows, and, under
// changed_after alone, the two members that describe a cursor page beside items, as envelope_v2.go
// names a member that describes the page: changed_through, the caller's next cursor, and
// changed_complete, whether the read examined every issue up to the horizon. Every other page
// leaves both out.
type issueListPageV2 struct {
	logPage[issueListItemV2]
	ChangedThrough  *int64 `json:"changed_through,omitempty" description:"Present only on a page read with changed_after, which it is the caller's next cursor for: the last_event_id of the page's last item where the page filled; otherwise the largest last_event_id the read examined, or the commit-safe horizon where it examined every issue up to the horizon. The largest last_event_id of a page that changed_after did not order is no cursor."`
	ChangedComplete *bool  `json:"changed_complete,omitempty" description:"Present only on a page read with changed_after: true where the read examined every issue up to the commit-safe horizon (changed_through is then the horizon), so the caller waits for its next poll; false where more issues changed after changed_through, so the caller reads again from it at once."`
}

// newIssueListPageV2 builds an issueListPageV2 with a non-null items slice and total count.
func newIssueListPageV2(items []issueListItemV2, total int, query pageQuery) issueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return issueListPageV2{
		logPage: logPage[issueListItemV2]{
			Items:  items,
			Total:  &total,
			Limit:  query.Limit,
			Offset: query.Offset,
		},
	}
}

// newChangedAfterPageV2 builds the page of a changed_after read: items in the order of
// last_event_id, then key, a null total (a count would read each issue changed after the cursor),
// and the cursor members, through and complete.
func newChangedAfterPageV2(items []issueListItemV2, query pageQuery, through int64, complete bool) issueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return issueListPageV2{
		logPage:         logPage[issueListItemV2]{Items: items, Limit: query.Limit, Offset: query.Offset},
		ChangedThrough:  &through,
		ChangedComplete: &complete,
	}
}

// issueListPageOfV2 slices an in-memory filtered list into an issueListPageV2.
func issueListPageOfV2(items []issueListItemV2, query pageQuery) issueListPageV2 {
	p := pageOf(items, query)
	total := p.Total
	return issueListPageV2{
		logPage: logPage[issueListItemV2]{
			Items:  p.Items,
			Total:  &total,
			Limit:  p.Limit,
			Offset: p.Offset,
		},
	}
}

// issueListRowV2 scans one /api/v2 listing row: issueSummaryRow followed by the issue's
// last_event_id (issue_last_event).
type issueListRowV2 struct {
	issueSummaryRow
	lastEventID *int64
}

func (r *issueListRowV2) targets(leading ...any) []any {
	return append(r.issueSummaryRow.targets(leading...), &r.lastEventID)
}

func (r *issueListRowV2) resolve() (issueListItemV2, error) {
	summary, err := r.issueSummaryRow.resolve()
	if err != nil {
		return issueListItemV2{}, err
	}
	return issueListItemV2{IssueSummary: summary, LastEventID: r.lastEventID}, nil
}

// v2IssueFilterSet names the subset of the /api/v2 issue list's own filters a statement text is
// built for: the sets that ancestor=, key= (with ref=, whose resolution joins the key set) and
// changed_after= start the read from, so the builder writes one arm-free text for each subset.
// ProjectScan is a changed_after read with neither ancestor= nor key= over one project, which
// walks issue_last_event_project_last_event_id in place of issue_last_event_last_event_id.
type v2IssueFilterSet struct {
	Ancestor     bool
	Key          bool
	ChangedAfter bool
	ProjectScan  bool
}

func (f v2IssueFilterSet) hasFilter() bool {
	return f.Ancestor || f.Key || f.ChangedAfter
}

// prefix names the set in a text's inventory name: its filters joined by underscores, or plain.
func (f v2IssueFilterSet) prefix() string {
	var parts []string
	for _, part := range []struct {
		set  bool
		name string
	}{{f.Ancestor, "ancestor"}, {f.Key, "key"}, {f.ChangedAfter, "changed_after"}, {f.ProjectScan, "project"}} {
		if part.set {
			parts = append(parts, part.name)
		}
	}
	if len(parts) == 0 {
		return "plain"
	}
	return strings.Join(parts, "_")
}

// v2IssueFilterTerms names the terms of the priority= and advances= filters that a first page's
// key statement holds (issueContinuedListingV2Query), the ones its request's filters need and no
// other (dispatch://INFRA-7641/spec, "The first page's statements"): the list's order
// (issueListOrder) reads none of them. Priority is the priority filter's terms
// (issuePriorityFilterTermsV2WithAccess over the plain list, filter_priority over a set with
// ancestor= or key=), Advances the advances filter's (issueAdvancesStatedTerms and
// issueAdvancingTerms, filter_advances), and Own, beside Advances and over the plain list alone,
// issueAdvancesOriginatingTerms in place of issueAdvancingTerms, the arm that `?own=true` reads.
// A set with ancestor= or key= tests own= over the one term filter_advances (its own_ids beside
// its inherited_ids), which both arms read, so its forms have no Own.
type v2IssueFilterTerms struct {
	Priority bool
	Advances bool
	Own      bool
}

// v2IssueFilterTermsOf is the form of key statement whose terms a request needs, over a set of the
// list's own filters with or without ancestor= or key= (filtered): the priority terms where it
// names a level or none (priorities, unset); the advances terms where it names an `advances` id or
// keyword (advances, none, some); and, over the plain list, the own= arm's in place of the other
// where own is sent beside them. own= alone filters nothing (issueListAdvancesUnfiltered) and needs
// no term.
func v2IssueFilterTermsOf(filtered bool, priorities []int16, unset bool, advances []string, none, some, own bool) v2IssueFilterTerms {
	terms := v2IssueFilterTerms{
		Priority: len(priorities) > 0 || unset,
		Advances: len(advances) > 0 || none || some,
	}
	terms.Own = terms.Advances && own && !filtered
	return terms
}

// v2IssueFilterTermsForms are the forms of key statement the builder writes for a set: none, the
// priority terms, the advances terms and both, and over the plain list (filtered false) each
// form with the advances terms again with Own.
func v2IssueFilterTermsForms(filtered bool) []v2IssueFilterTerms {
	forms := []v2IssueFilterTerms{{}, {Priority: true}, {Advances: true}, {Priority: true, Advances: true}}
	if !filtered {
		forms = append(forms, v2IssueFilterTerms{Advances: true, Own: true}, v2IssueFilterTerms{Priority: true, Advances: true, Own: true})
	}
	return forms
}

// v2IssueListTextKey identifies one compiled statement text in v2IssueListTexts. examined is a
// changed_after set's second statement, which counts the issues its read examined
// (issueChangedAfterExaminedV2Query) and takes neither pinned nor routes. continued is the key
// statement of a first page with continuation=true (dispatch://INFRA-7641), which reads the list's
// keys once: one for each set without changed_after, pinned or not, in each form of the filter
// terms (terms, v2IssueFilterTermsForms), which filters and orders the whole list, answers the
// page's keys and the count and keeps the list where more keys stand than the page takes; and with
// routes its routes form, which reads the keys and routes of a route_status read's candidates and
// writes nothing (issueContinuedListingV2Query). keptKeys is the statement that keeps the keys a
// route_status read's roster chose (issueRouteStatusContinuedV2Query).
type v2IssueListTextKey struct {
	filters   v2IssueFilterSet
	pinned    bool
	routes    bool // for plain: unpaged (route_status); for filtered: keys-and-routes only
	examined  bool
	continued bool
	terms     v2IssueFilterTerms
	keptKeys  bool
}

func (k v2IssueListTextKey) name() string {
	if k.keptKeys {
		return "route_status_continued"
	}
	name := k.filters.prefix()
	if k.examined {
		return name + "_examined"
	}
	if k.pinned {
		name += "_pinned"
	}
	switch {
	case k.continued:
		for _, part := range []struct {
			set  bool
			name string
		}{{k.terms.Priority, "_priority"}, {k.terms.Advances, "_advances"}, {k.terms.Own, "_own"}, {k.routes, "_routes"}} {
			if part.set {
				name += part.name
			}
		}
		name += "_continued"
	case !k.filters.hasFilter() && k.routes:
		name += "_unpaged"
	case k.routes:
		name += "_routes"
	default:
		name += "_paged"
	}
	return name
}

// issueListAccessFilterV2 is the reader's access over the issue aliased `i` in every /api/v2
// listing text: access.ProjectClause over $19, which binds access.VisibilityArgument(viewer), the
// parameter after issueListFiltersV2's.
var issueListAccessFilterV2 = access.ProjectClause("i.project_key", "$19")

// issueListFiltersV2WithAccess and issuePriorityFilterTermsV2WithAccess are the plain /api/v2
// texts' filters and priority terms: issueListFiltersV2 ($1..$18) and the priority terms over its
// project arm, each with the reader's access (issueListAccessFilterV2, $19).
var (
	issueListFiltersV2WithAccess = issueListFiltersV2 + `
		  and ` + issueListAccessFilterV2
	issuePriorityFilterTermsV2WithAccess = issuePriorityFilterTermsOver(
		issueListProjectFilterV2 + ` and ` + issueListAccessFilterV2,
	)
)

// issueListFiltersV2WithAccessParameters is the last parameter every /api/v2 listing text binds
// before its own: the viewer's ($19).
const issueListFiltersV2WithAccessParameters = issueListFiltersV2Parameters + 1

// buildV2IssueListTexts writes every /api/v2 issue-list statement text, keyed by what the handler
// reads it by. A set with none of the list's own filters is a plain text, issueListingQuery over
// the /api/v2 filters with the reader's access, answering each issue's last_event_id after its
// summary (issueLastEventIDColumn). Beside the texts of each set without changed_after it writes the key statements of a
// first page with continuation=true, in each form of the filter terms and each with its routes
// form, and the statement that keeps a route_status read's kept keys, so the access inventory names
// them too.
func buildV2IssueListTexts() map[v2IssueListTextKey]string {
	texts := map[v2IssueListTextKey]string{}
	var sets []v2IssueFilterSet
	for _, changedAfter := range []bool{false, true} {
		for _, ancestor := range []bool{false, true} {
			for _, key := range []bool{false, true} {
				sets = append(sets, v2IssueFilterSet{Ancestor: ancestor, Key: key, ChangedAfter: changedAfter})
			}
		}
	}
	sets = append(sets, v2IssueFilterSet{ChangedAfter: true, ProjectScan: true})
	for _, set := range sets {
		if set.ChangedAfter {
			texts[v2IssueListTextKey{filters: set, examined: true}] = issueChangedAfterExaminedV2Query(set)
		}
		for _, pinned := range []bool{false, true} {
			for _, routes := range []bool{false, true} {
				key := v2IssueListTextKey{filters: set, pinned: pinned, routes: routes}
				switch {
				case !set.hasFilter():
					texts[key] = issueListingQuery(issueListFiltersV2WithAccess, issuePriorityFilterTermsV2WithAccess,
						issueListFiltersV2WithAccessParameters, pinned, !routes, true, false, issueLastEventIDColumn("i"))
				case set.ChangedAfter:
					texts[key] = issueChangedAfterListingV2Query(set, pinned, routes)
				default:
					texts[key] = issueFilteredListingV2Query(set, pinned, routes)
				}
				if set.ChangedAfter {
					continue
				}
				for _, terms := range v2IssueFilterTermsForms(set.hasFilter()) {
					key := v2IssueListTextKey{filters: set, pinned: pinned, routes: routes, continued: true, terms: terms}
					texts[key] = issueContinuedListingV2Query(set, pinned, terms, routes)
				}
			}
		}
	}
	texts[v2IssueListTextKey{continued: true, keptKeys: true}] = issueRouteStatusContinuedV2Query()
	return texts
}

// v2IssueListBuiltByKey and the four plain /api/v2 statement variables are initialized as package
// vars (before any init or test var such as priority_list_harness_test.go's listingStatements
// reads them).
var (
	v2IssueListBuiltByKey = buildV2IssueListTexts()

	listIssuesV2Query           = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: false, routes: true}]
	listPinnedIssuesV2Query     = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: true, routes: true}]
	listIssuesV2PageQuery       = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: false, routes: false}]
	listPinnedIssuesV2PageQuery = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: true, routes: false}]
)

// V2IssueListTexts returns every statement text the /api/v2 issue-list builder wrote, keyed by its
// inventory name (v2IssueListTextKey.name), so tests can hold every generated text to the access
// rule.
func (s *server) V2IssueListTexts() map[string]string {
	texts := make(map[string]string, len(v2IssueListBuiltByKey))
	for key, text := range v2IssueListBuiltByKey {
		texts[key.name()] = text
	}
	return texts
}

// issueFilteredCandidateColumns are the columns of an issue a filtered /api/v2 text carries from
// the set it starts from through its filters: each column a filter, the reader's access, the
// lifecycle order of the page and the route read take. A changed_after text carries the issue's
// last_event_id beside them, which its order takes, from issue_last_event.
const issueFilteredCandidateColumns = `key, project_key, parent_key, status, priority, rank, labels, repo, route, updated_at, created_at, closed_at`

// issueFilteredCandidateColumnsOf is issueFilteredCandidateColumns, each named as a column of alias.
func issueFilteredCandidateColumnsOf(alias string) string {
	return alias + "." + strings.ReplaceAll(issueFilteredCandidateColumns, ", ", ", "+alias+".")
}

// issueLastEventIDColumn is the last_event_id column of the issue aliased alias: the id of its
// newest event, read from issue_last_event by the issue's key, one probe of that table's primary
// key, and null where the issue has no row, which is an issue with no event.
func issueLastEventIDColumn(alias string) string {
	return `(select l.last_event_id from issue_last_event l where l.key = ` + alias + `.key) as last_event_id`
}

// issueFilteredRouteColumns are the columns `filtered` answers of each issue in a filtered /api/v2
// text's page or routes read, and in the routes form of a first page's key statement
// (issueContinuedListingV2Query): the key, the columns of issueListOrder and the route.
const issueFilteredRouteColumns = `i.key, i.status, i.rank, i.created_at, i.route`

// issueFilteredStartTerms writes the terms of the set a filtered /api/v2 text starts from in place
// of `issues i`, which end in `candidates`, and returns chainTerm, which writes each walk up the
// parent chains in the text: the walk named chain up the parent chains of the issues from names.
// Under ancestor= it joins the walk's own rows (refs.IssueChainTermOver over ancestor_nodes), so a
// chain reads no issue outside the subtree and the anchor's own chain. Otherwise it reads each
// parent from issues by its key (refs.IssueChainTermByKey), so the walk of a page's subjects, or of
// the rows the filter chain tests, probes issues_pkey for their parents alone on every plan. A
// changed_after set's candidates carry each issue's last_event_id (issueLastEventIDColumn), read by
// the issue's key for the issues of the set alone. A set with neither ancestor= nor key= starts
// from no such term: terms is empty, and a changed_after text then walks issue_last_event itself
// (issueChangedCandidatesTerm). chain says whether the text climbs parent chains at all: a first
// page's key statement without the priority and advances terms climbs none, so under ancestor=
// it leaves out the anchor's chain and ancestor_nodes, and chainTerm is nil.
func issueFilteredStartTerms(f v2IssueFilterSet, anchorParam, keyParam string, chain bool) (terms string, chainTerm func(chain, from string) string) {
	// lastEvent is the candidates' last_event_id column of the issue aliased alias, which a
	// changed_after set's candidates alone carry.
	lastEvent := func(alias string) string {
		if !f.ChangedAfter {
			return ""
		}
		return ",\n\t\t       " + issueLastEventIDColumn(alias)
	}
	switch {
	case f.Ancestor:
		candidateWhere := ""
		if f.Key {
			candidateWhere = fmt.Sprintf("\n\t\twhere w.key = any(%s::text[])", keyParam)
		}
		overAncestorNodes := func(chain, from string) string {
			return refs.IssueChainTermOver(chain, from, "ancestor_nodes")
		}
		// ancestor_walk starts at depth 0 (the anchor itself by issues_pkey) and walks down
		// issues_parent_key to depth parentDepthCap. ancestor_all keeps depth > 0 (the anchor is
		// never answered). anchor_chain climbs strictly above depth 0 (0 reads of issues for a
		// root; 3 reads for an issue 3 below its root), gated on ancestor_all being non-empty.
		walk := fmt.Sprintf(`ancestor_walk as (
		select %[3]s,
		       0 as depth
		from issues i
		where i.key = %[1]s
		union
		select %[4]s,
		       w.depth + 1
		from ancestor_walk w
		join issues c on c.parent_key = w.key
		where w.depth < %[2]s and c.key <> %[1]s
	), ancestor_all as materialized (
		select distinct on (w.key) %[5]s
		from ancestor_walk w
		where w.depth > 0
		order by w.key, w.depth
	)`, anchorParam, parentDepthCapSQL, issueFilteredCandidateColumnsOf("i"), issueFilteredCandidateColumnsOf("c"),
			issueFilteredCandidateColumns)
		candidates := fmt.Sprintf(`candidates as materialized (
		select %s%s
		from ancestor_all w%s
	)`, issueFilteredCandidateColumns, lastEvent("w"), candidateWhere)
		if !chain {
			return walk + `, ` + candidates, nil
		}
		return walk + `, ` + fmt.Sprintf(`anchor_chain as materialized (
		select p.key, p.parent_key, p.project_key, p.priority, p.repo, 1 as depth
		from ancestor_walk root
		join issues p on p.key = root.parent_key
		where root.depth = 0 and root.parent_key is not null and exists (select 1 from ancestor_all)
		union all
		select p.key, p.parent_key, p.project_key, p.priority, p.repo, a.depth + 1
		from anchor_chain a
		join issues p on p.key = a.parent_key
		where a.depth < %[1]s
	), ancestor_nodes as materialized (
		select distinct on (key) key, parent_key, project_key, priority, repo
		from (
			select key, parent_key, project_key, priority, repo from ancestor_walk
			union all
			select key, parent_key, project_key, priority, repo from anchor_chain
		) u
		order by key
	)`, parentDepthCapSQL) + `, ` + candidates, overAncestorNodes
	case f.Key:
		return fmt.Sprintf(`candidates as materialized (
		select %s%s
		from unnest(%s::text[]) as req(key)
		join issues i on i.key = req.key
	)`, issueFilteredCandidateColumnsOf("i"), lastEvent("i"), keyParam), refs.IssueChainTermByKey
	}
	return "", refs.IssueChainTermByKey
}

// issueFilteredMatchTerms writes base_matched, the filter chain (the walk chainTerm writes, from
// issueFilteredStartTerms) and filtered over from (a term of candidate rows aliased i):
// base_matched holds the row-local filters, the pinned join and the reader's access, and filtered
// tests priority= and advances= (with own=) on base_matched's own rows through their parent chains
// alone, never by the project-wide priority_candidates or advancing terms; filtered answers
// filteredColumns. The chain is gated on either filter being active, so a request without
// priority= or advances= reads no chain for its filters. A routes text leaves out the move read
// (issueMovedJoin), so $14 (moved) stands as a constant guard to keep the parameter types
// ($1..$19) of the paged and the routes texts the same.
//
// priority and advances say which of the two filters' terms and arms the text holds: every text
// but a first page's key statement holds both, and a key statement those its request needs, at
// least one (issueContinuedListingV2Query); a filter left out holds its parameters to their types
// (issuePriorityTypeGuard, issueAdvancesTypeGuard).
//
// cursorOrder is the order of a cursor read (changedAfterOrderOf), in which from comes:
// base_matched keeps it, since a materialized term's scan is in order only where its own query
// orders it, and filtered is left for the page to inline, so the page reads base_matched, and
// through it from, in that order and stops at its limit. Without one, filtered is materialized,
// read whole by the page's sort and by its count.
func issueFilteredMatchTerms(from, pinnedJoin string, chainTerm func(chain, from string) string, routes bool, filteredColumns, cursorOrder string, priority, advances bool) string {
	materialized, ordered := " materialized", ""
	if cursorOrder != "" {
		materialized, ordered = "", "\n\t\torder by "+cursorOrder
	}
	baseMatched := `base_matched as materialized (
		select i.*
		from ` + from + pinnedJoin + `
		where ` + issueFilteredRowFilter(routes) + ordered + `
	)`

	filterChainSeed := `base_matched i where (` + issueFilterChainGate + `)`
	terms := []string{chainTerm("filter_chain", filterChainSeed)}
	var arms []string
	guards := ""
	if priority {
		terms = append(terms, `filter_priority_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from filter_chain c
		where c.priority_open and (cardinality($7::smallint[]) > 0 or $8::boolean)
	), filter_priority as (
		select c.start as key, max(c.priority) as priority
		from filter_priority_chain c
		where c.priority is not null
		group by c.start
	)`)
		arms = append(arms, `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from filter_priority where priority = any($7::smallint[]))
		       or ($8::boolean and i.priority is null and i.key not in (select key from filter_priority)))`)
	} else {
		guards += issuePriorityTypeGuard
	}
	if advances {
		terms = append(terms, `filter_advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from filter_chain c
		where cardinality($11::text[]) > 0 or $12::boolean or $13::boolean
	), filter_advances_current as (
		`+prioritystore.AdvancesTupleRead(`, t.asserted`, `and t.from_id in (select issue_key from filter_advances_chain)`)+`
	), filter_advances as (
		select c.start as key,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as own_ids,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited_ids
		from filter_advances_chain c
		left join filter_advances_current cu on cu.from_id = c.issue_key
		left join `+prioritystore.AdvancesLiveJoin+`
		group by c.start
	)`)
		arms = append(arms, `((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (
		           i.key in (select key from filter_advances where own_ids && $11::text[] or inherited_ids && $11::text[])
		           or ($13::boolean and i.key in (select key from filter_advances where cardinality(own_ids) > 0 or cardinality(inherited_ids) > 0))
		           or ($12::boolean and i.key not in (select key from filter_advances where cardinality(own_ids) > 0 or cardinality(inherited_ids) > 0))
		       ))
		       or ($15::boolean and i.key in (
		           select fa.key from filter_advances fa
		           where exists (
		               select 1 from unnest(fa.own_ids) as p
		               where not (p = any(fa.inherited_ids))
		                 and ($13::boolean or p = any($11::text[]))
		           )
		       )))`)
	} else {
		guards += issueAdvancesTypeGuard
	}

	filtered := `filtered as` + materialized + ` (
		select ` + filteredColumns + `
		from base_matched i
		where ` + strings.Join(arms, "\n\t\t  and ") + guards + `
	)`
	return baseMatched + `, ` + strings.Join(terms, ", ") + `, ` + filtered
}

// issuePriorityTypeGuard and issueAdvancesTypeGuard hold the parameters of the priority filter
// ($7, $8) and of the advances filter ($11, $12, $13 and $15, own) to their types in a first page's
// key statement that holds none of that filter's terms: a constant arm, as issueMovedTypeGuard is,
// so every form of key statement binds the same parameter types ($1..$19) and one argument list
// binds them all.
const (
	issuePriorityTypeGuard = "\n\t\t  and ($7::smallint[] is null or $8::boolean or true)"
	issueAdvancesTypeGuard = "\n\t\t  and ($11::text[] is null or $12::boolean or $13::boolean or $15::boolean or true)"
)

// issueMovedTypeGuard holds $14 (moved) to its type in a text that reads no move (issueMovedJoin):
// a constant arm, so the text binds the same parameter types ($1..$19) as the paged text of its
// set, which reads the move for its page's summaries.
const issueMovedTypeGuard = "\n\t\t  and ($14::boolean or true)"

// issueFilteredRowFilter is the filters of a filtered /api/v2 text that one issue row (aliased i)
// decides alone: the project, the reader's access ($19), the statuses, the parent, the windows, the
// labels and open, each the arm the plain texts read (issueListStatusFilter and those beside it).
// base_matched holds its rows to it, and a changed_after page's walk counts the examined issues
// that pass it (issueChangedCandidatesTerm), so the two never disagree. A routes text leaves out
// the move read (issueMovedJoin), so it holds $14 to its type alone (issueMovedTypeGuard).
func issueFilteredRowFilter(routes bool) string {
	movedTypeGuard := ""
	if routes {
		movedTypeGuard = issueMovedTypeGuard
	}
	return issueListProjectFilterV2 + `
		  and ` + issueListAccessFilterV2 + `
		  and ` + issueListStatusFilter + `
		  and ` + issueListParentFilter + `
		  and ` + issueListUpdatedFromFilter + `
		  and ` + issueListUpdatedToFilter + `
		  and ` + issueListLabelFilter + `
		  and ` + issueListOpenFilter + `
		  and ` + issueListClosedFilter + movedTypeGuard
}

// issueFilteredSummaryTerms are the terms that resolve each page item's inherited values (its
// `advances` relations, components, repository and priority) over the page's own parent chains,
// the walk named chain.
func issueFilteredSummaryTerms(chain string) string {
	return issueAdvancesTermsOn(chain, prioritystore.AdvancesLiveJoin) + `, ` +
		issueComponentsTermsOn(chain) + `, ` +
		refs.IssueRepoTermsOn(chain) + `, ` +
		refs.IssuePriorityTermsOn(chain)
}

// issueFilteredSubjectsSeed is the FROM list the page's parent chains start from: the page's keys
// joined to the walk's own rows under ancestor=, so a chain reads no issue the walk did not, and to
// issues otherwise.
func issueFilteredSubjectsSeed(f v2IssueFilterSet) string {
	if f.Ancestor {
		return "subjects s join ancestor_nodes i on i.key = s.key"
	}
	return "subjects s join issues i on i.key = s.key"
}

// issueFilteredListingV2Query writes one arm-free /api/v2 listing statement for a non-empty subset
// of the starting filters `ancestor=` and `key=` (a changed_after set has its own,
// issueChangedAfterListingV2Query), pinned or not, either paged (full summaries with
// `last_event_id` and `total`) or routes-only (candidate keys and routes in `issueListOrder` for
// two-step `route_status` filtering).
//
// Parameters:
//
//	$1  projects text[]
//	$2  statuses text[]
//	$3  parent text
//	$4  updated_from timestamptz
//	$5  labels text[]
//	$6  open boolean
//	$7  priorities smallint[]
//	$8  unset_priority boolean
//	$9  closed_from timestamptz
//	$10 closed_to timestamptz
//	$11 advances text[]
//	$12 no_advances boolean
//	$13 any_advances boolean
//	$14 moved boolean
//	$15 own boolean
//	$16 labels_from text
//	$17 labels_to text
//	$18 updated_to timestamptz
//	$19 viewer jsonb (access.VisibilityArgument)
//	then in order: anchor text (if f.Ancestor), keys text[] (if f.Key),
//	login text (if pinned), limit int and offset int (if !routes).
func issueFilteredListingV2Query(f v2IssueFilterSet, pinned, routes bool) string {
	param := nextParameters(issueListFiltersV2WithAccessParameters)
	anchorParam, keyParam := "", ""
	if f.Ancestor {
		anchorParam = param()
	}
	if f.Key {
		keyParam = param()
	}
	pinnedJoin := ""
	if pinned {
		pinnedJoin = issuePinnedJoin(param())
	}
	startTerms, chainTerm := issueFilteredStartTerms(f, anchorParam, keyParam, true)
	terms := startTerms + `, ` +
		issueFilteredMatchTerms("candidates i", pinnedJoin, chainTerm, routes, issueFilteredRouteColumns, "", true, true)

	if routes {
		return `with recursive ` + terms + `
	select i.key, i.route
	from filtered i
	order by ` + issueListOrder + `
`
	}

	const chain = "subjects_chain"
	limit, offset := param(), param()
	pageTerms := fmt.Sprintf(`page as (
		select i.key from filtered i
		order by %s
		limit %s offset %s
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select f.key from filtered f limit 1), false where not exists (select 1 from page)
	)`, issueListOrder, limit, offset)
	columns := "(select count(*) from filtered) as total, listed.in_page,\n\t       " +
		issueSummaryColumns(issueAdvancesColumns) + ",\n\t       " + issueLastEventIDColumn("i")

	return `with recursive ` + terms + `, ` + pageTerms + `, subjects as (
		select key from listed
	), ` + chainTerm(chain, issueFilteredSubjectsSeed(f)) + `, ` + issueFilteredSummaryTerms(chain) + `
	select ` + columns + `
	from listed join issues i on i.key = listed.key
	` + issueSummaryJoins(issueProgressLateral, true) + `
	order by ` + issueListOrder + `
`
}

// changedAfterExamined is how many issues one changed_after read examines at most, in the order of
// last_event_id, then key, whatever filters it combines (spec v11's rule): a filter that few
// changed issues match cannot make one read examine every change after the cursor.
const changedAfterExamined = 1000

// changedAfterOrderOf is the order of a changed_after read over the row aliased alias, which
// carries an issue's key and the id of its newest event (last_event_id): that id, then the key, the
// order the index issue_last_event_last_event_id holds. The read orders so the issues aliased `i`
// from the walk of issue_last_event or from its candidates, the walk's entries of issue_last_event
// aliased `l` (issueChangedCandidatesTerm, whose one-project walk orders by the project first) and
// the page's items.
func changedAfterOrderOf(alias string) string {
	return alias + ".last_event_id, " + alias + ".key"
}

// issueFilterChainGate is true where a request names priority= or advances=, which a filtered text
// tests through the filter chain of its rows (issueFilteredMatchTerms).
const issueFilterChainGate = `cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean`

// issueChangedCandidatesTerm writes changed_candidates, the at most changedAfterExamined issues a
// changed_after read examines: those with last_event_id above the cursor and not above the horizon,
// in changedAfterOrderOf's order. Under ancestor= or key= it keeps them from candidates, the set
// the read starts from, whose rows carry their last_event_id (issueFilteredStartTerms), so it
// reads no change of another issue.
//
// With neither, it walks issue_last_event one entry a step, each step the next entry after the one
// before (`order by ... limit 1`): over every project through its index
// issue_last_event_last_event_id, which holds changedAfterOrderOf's order, or for one project
// (f.ProjectScan, which answerChangedAfterIssueListV2 sets only where projectsParam holds one
// project) through issue_last_event_project_last_event_id. Where issueRows says the read tests the
// examined issues (the page statement and the routes read), each step joins the entry's issue by
// key, so the walk reads the rows of the examined issues alone, also one another filter or the
// reader's access rejects; the examined count tests none and reads the entries alone. A step of one
// entry is a plan the planner serves with an index in its order, whatever it estimates of the
// range: a range read in one statement could be served by a bitmap scan and a sort, which reads
// every change after the cursor before the limit. The one-project step's scope is
// `l.project_key = any(...)` and its order l.project_key, then changedAfterOrderOf's. An equality
// on project_key would put the column in an equivalence class with the project, and the planner
// drops such a column from the order, so issue_last_event_last_event_id would hold the step's
// order too, and a generic plan, which does not know the project, could walk that index with the
// project as a filter and read every other project's entries between two of this one's. `= any`
// makes no equivalence class, so the project stays in the order, which
// issue_last_event_project_last_event_id (project_key, last_event_id, key) alone holds, and over
// its one project it keeps the entries the equality keeps. The walk ends at changedAfterExamined
// steps, at the horizon, or, where goOn is given, once goOn is false of the step before: a page's
// walk counts in `passed` the examined issues that pass passes (the filters a row decides alone)
// and stops once its page could be filled, so a dense page of 50 reads 50 entries.
func issueChangedCandidatesTerm(f v2IssueFilterSet, projectsParam, cursorParam, horizonParam, passes, goOn string, issueRows bool) string {
	if f.Ancestor || f.Key {
		return fmt.Sprintf(`changed_candidates as materialized (
		select %s, i.last_event_id
		from candidates i
		where i.last_event_id > %s and i.last_event_id <= %s
		order by %s
		limit %d
	)`, issueFilteredCandidateColumnsOf("i"), cursorParam, horizonParam, changedAfterOrderOf("i"), changedAfterExamined)
	}
	scope, order := "", changedAfterOrderOf("l")
	if f.ProjectScan {
		scope = " and l.project_key = any(" + projectsParam + "::text[])"
		order = "l.project_key, " + order
	}
	if passes == "" {
		passes = "false"
	}
	stop := ""
	if goOn != "" {
		stop = "\n\t\t  and (" + goOn + ")"
	}
	step := func(after string) string {
		entry := `select l.key, l.last_event_id
			from issue_last_event l
			where ` + after + ` and l.last_event_id <= ` + horizonParam + scope + `
			order by ` + order + `
			limit 1`
		if !issueRows {
			return entry
		}
		return `select ` + issueFilteredCandidateColumnsOf("i") + `, l.last_event_id
			from (` + entry + `) l
			join issues i on i.key = l.key`
	}
	return `changed_candidates as (
		select i.*, 1 as examined, (case when ` + passes + ` then 1 else 0 end) as passed
		from (` + step("l.last_event_id > "+cursorParam) + `) i
		union all
		select i.*, w.examined + 1, w.passed + (case when ` + passes + ` then 1 else 0 end)
		from changed_candidates w
		cross join lateral (` + step("(l.last_event_id, l.key) > (w.last_event_id, w.key)") + `) i
		where w.examined < ` + strconv.Itoa(changedAfterExamined) + stop + `
	)`
}

// issueChangedAfterListingV2Query writes one changed_after statement for f, pinned or not: paged,
// the page statement, which reads changed_candidates in its order and stops once limit issues pass
// every other filter and the reader's access or once changedAfterExamined are examined, whichever
// comes first, and computes nothing over the examined (no count, no aggregate), then reads the
// summaries of the page's items alone; or routes, the keys-and-routes read of a route_status
// request, every candidate of the examined that the other filters and the reader's access keep,
// in changedAfterOrderOf's order, whose page the roster's reach chooses in Go. Where priority= or
// advances= is given, the walk examines on to changedAfterExamined, since the filter chain decides
// those.
//
// Parameters: $1 to $19 as issueFilteredListingV2Query's; then in order anchor text (if
// f.Ancestor), keys text[] (if f.Key), the cursor bigint, the horizon bigint, login text (if
// pinned) and limit int (if !routes). A changed_after read takes no offset.
func issueChangedAfterListingV2Query(f v2IssueFilterSet, pinned, routes bool) string {
	param := nextParameters(issueListFiltersV2WithAccessParameters)
	anchorParam, keyParam := "", ""
	if f.Ancestor {
		anchorParam = param()
	}
	if f.Key {
		keyParam = param()
	}
	cursorParam, horizonParam := param(), param()
	pinnedJoin, pinnedPasses := "", ""
	if pinned {
		login := param()
		pinnedJoin = issuePinnedJoin(login)
		pinnedPasses = "\n\t\t  and exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = " + login + " and s.pinned)"
	}
	limitParam, passes, goOn := "", "", ""
	if !routes {
		limitParam = param()
		passes = "(" + issueFilteredRowFilter(false) + pinnedPasses + ")"
		goOn = "w.passed < " + limitParam + " or " + issueFilterChainGate
	}
	startTerms, chainTerm := issueFilteredStartTerms(f, anchorParam, keyParam, true)
	order := changedAfterOrderOf("i")
	terms := issueChangedCandidatesTerm(f, "$1", cursorParam, horizonParam, passes, goOn, true) + `, ` +
		issueFilteredMatchTerms("changed_candidates i", pinnedJoin, chainTerm, routes, "i.key, i.route, i.last_event_id", order, true, true)
	if startTerms != "" {
		terms = startTerms + `, ` + terms
	}

	if routes {
		return `with recursive ` + terms + `
	select i.key, i.route, i.last_event_id
	from filtered i
	order by ` + order + `
`
	}

	const chain = "subjects_chain"
	return `with recursive ` + terms + `, page as (
		select i.key, i.last_event_id from filtered i
		order by ` + order + `
		limit ` + limitParam + `
	), subjects as (
		select key from page
	), ` + chainTerm(chain, issueFilteredSubjectsSeed(f)) + `, ` + issueFilteredSummaryTerms(chain) + `
	select ` + issueSummaryColumns(issueAdvancesColumns) + `,
	       page.last_event_id
	from page join issues i on i.key = page.key
	` + issueSummaryJoins(issueProgressLateral, true) + `
	order by ` + changedAfterOrderOf("page") + `
`
}

// issueChangedAfterExaminedV2Query writes the second statement of a changed_after read whose page
// did not fill: it counts the issues the read examined (changed_candidates, at most
// changedAfterExamined entries of issue_last_event, which it reads alone, or rows of the set the
// read starts from) and takes their largest last_event_id, from which changed_through and
// changed_complete come (changedAfterCursor). It runs in the page statement's transaction, so both
// read one snapshot.
//
// Parameters, in order: anchor text (if f.Ancestor), keys text[] (if f.Key), projects text[] (if
// f.ProjectScan, which holds the one project), the cursor bigint and the horizon bigint.
func issueChangedAfterExaminedV2Query(f v2IssueFilterSet) string {
	param := nextParameters(0)
	anchorParam, keyParam, projectsParam := "", "", ""
	if f.Ancestor {
		anchorParam = param()
	}
	if f.Key {
		keyParam = param()
	}
	if f.ProjectScan {
		projectsParam = param()
	}
	cursorParam, horizonParam := param(), param()
	startTerms, _ := issueFilteredStartTerms(f, anchorParam, keyParam, true)
	terms := issueChangedCandidatesTerm(f, projectsParam, cursorParam, horizonParam, "", "", false)
	if startTerms != "" {
		terms = startTerms + `, ` + terms
	}
	return `with recursive ` + terms + `
	select count(*), coalesce(max(i.last_event_id), 0)
	from changed_candidates i
`
}

// v2IssueRouteCandidate is one candidate row read by the first step of a `route_status` listing
// beside a new /api/v2 filter: its key and route alone, already ordered in `issueListOrder`, and
// under changed_after its last_event_id, in changedAfterOrderOf's order.
type v2IssueRouteCandidate struct {
	key         string
	route       *string
	lastEventID int64
}

// dedupeTrimmedKeys trims each raw key and returns each non-empty key once in stable order.
func dedupeTrimmedKeys(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		k := strings.TrimSpace(entry)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

// intersectKeySlices keeps keys present in both slices, preserving a's order.
func intersectKeySlices(a, b []string) []string {
	inB := make(map[string]struct{}, len(b))
	for _, k := range b {
		inB[k] = struct{}{}
	}
	out := make([]string, 0, min(len(a), len(b)))
	for _, k := range a {
		if _, ok := inB[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// scanIssueSummariesV2 runs an unpaged /api/v2 listing query (plain list with route_status), or a
// changed_after page statement, whose rows lead with no total, through q, and returns its rows
// with the rows closed.
func scanIssueSummariesV2(ctx context.Context, q queryer, listQuery string, arguments []any) ([]issueListItemV2, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []issueListItemV2{}
	for rows.Next() {
		var row issueListRowV2
		if err := rows.Scan(row.targets()...); err != nil {
			return nil, err
		}
		issue, err := row.resolve()
		if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// scanIssuePageV2 runs a paged /api/v2 listing query through q and returns the page's rows and
// total count: q is the pool on every read but a first page with continuation=true, whose
// statements all run on its transaction (readContinuedFirstPage).
func scanIssuePageV2(ctx context.Context, q queryer, listQuery string, arguments []any) ([]issueListItemV2, int, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	issues := []issueListItemV2{}
	total := 0
	for rows.Next() {
		var row issueListRowV2
		var inPage bool
		if err := rows.Scan(row.targets(&total, &inPage)...); err != nil {
			return nil, 0, err
		}
		if !inPage {
			continue
		}
		issue, err := row.resolve()
		if err != nil {
			return nil, 0, err
		}
		issues = append(issues, issue)
	}
	return issues, total, rows.Err()
}

// scanIssueRouteCandidatesV2 reads candidate keys and routes for two-step route_status filtering
// beside a new /api/v2 filter through q, with each candidate's last_event_id where changedAfter
// says the text answers it.
func scanIssueRouteCandidatesV2(ctx context.Context, q queryer, listQuery string, arguments []any, changedAfter bool) ([]v2IssueRouteCandidate, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	candidates := []v2IssueRouteCandidate{}
	for rows.Next() {
		var cand v2IssueRouteCandidate
		targets := []any{&cand.key, &cand.route}
		if changedAfter {
			targets = append(targets, &cand.lastEventID)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		candidates = append(candidates, cand)
	}
	return candidates, rows.Err()
}

// resolveRosterForListing loads the Envoy route roster for a listing of either version that holds
// at least one routed issue, refusing 503 when a judged route_status filter cannot be evaluated.
func (s *server) resolveRosterForListing(w http.ResponseWriter, r *http.Request, routeStatus string) (routeRoster, bool) {
	judged := routeStatus != "" && routeStatus != model.RouteUnknown
	var roster routeRoster
	var err error
	if judged {
		// A filter for a judged state cannot be cut from an answer it could not read: a failed
		// read of the stored answer is the database's failure and is answered as one, and only
		// a listener that did not answer is the listener's.
		if roster, err = s.readRouteRoster(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return routeRoster{}, false
		}
	} else {
		roster = s.routeRosterOrUnknown(r.Context())
	}
	if judged && !roster.answered {
		// No route can be judged, so a filter for a judged state refuses rather than answer
		// a list that would read as "every route reaches someone" (or "nobody's does").
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return routeRoster{}, false
		}
		// A read whose own client left while it waited on the shared roster fetch is answered
		// the same 503, but its line says 499: the client's leaving is no fault of the
		// listener's (accesslog.ClosedByClient; readRouteRoster wraps the request's context
		// error).
		accesslog.ClosedByClient(w, roster.err)
		writeError(w, r, apicode.EnvoyUnavailable,
			"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues")
		return routeRoster{}, false
	}
	return roster, true
}

// enrichIssueListV2 attaches Envoy route reach to routed rows of items (if any) and, when
// routeStatus is non-empty, drops rows whose route does not stand in routeStatus.
func (s *server) enrichIssueListV2(w http.ResponseWriter, r *http.Request, items []issueListItemV2, routeStatus string) ([]issueListItemV2, bool) {
	var roster routeRoster
	if slices.ContainsFunc(items, func(item issueListItemV2) bool { return item.Route != nil }) {
		var ok bool
		if roster, ok = s.resolveRosterForListing(w, r, routeStatus); !ok {
			return nil, false
		}
	}
	return applyRouteRoster(items, roster, routeStatus), true
}

// applyRouteRoster attaches roster's route reach to each of items, none to an item with no route,
// and, when routeStatus is non-empty, keeps in their order only the items whose route stands in
// routeStatus.
func applyRouteRoster(items []issueListItemV2, roster routeRoster, routeStatus string) []issueListItemV2 {
	for i := range items {
		items[i].IssueRouteReach = roster.reach(items[i].Route)
	}
	if routeStatus != "" {
		items = slices.DeleteFunc(items, func(item issueListItemV2) bool {
			return item.RouteStatus == nil || *item.RouteStatus != routeStatus
		})
	}
	return items
}

// v2IssueListRead is one /api/v2 issue-list request as its texts bind it: the set of filters its
// texts are built for (none of the list's own filters for the plain list, whose texts its page and
// a first page with continuation=true read through it too), the parameters $1 to $19 every such
// text binds first (common, issueFilteredListingV2Query's), and what the texts bind after them;
// and terms, the form of key statement its filters need where it is a first page with
// continuation=true (v2IssueFilterTermsOf).
type v2IssueListRead struct {
	filters     v2IssueFilterSet
	terms       v2IssueFilterTerms
	common      []any
	anchor      string
	keys        []string
	projects    []string
	viewer      []byte
	moved       bool
	pinned      bool
	login       string
	routeStatus string
	page        pageQuery
}

// text is the builder's text of read's filters, pinned or not, paged or routes.
func (read v2IssueListRead) text(routes bool) string {
	return v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, pinned: read.pinned, routes: routes}]
}

// arguments are the parameters of read's paged or routes text: common, then the anchor, the keys,
// a changed_after read's cursor and horizon, the pinned login, and the page: limit and offset, or
// under changed_after the limit alone; a routes text takes no page.
func (read v2IssueListRead) arguments(routes bool, cursor, horizon int64) []any {
	arguments := slices.Grow(slices.Clone(read.common), 6)
	if read.filters.Ancestor {
		arguments = append(arguments, read.anchor)
	}
	if read.filters.Key {
		arguments = append(arguments, read.keys)
	}
	if read.filters.ChangedAfter {
		arguments = append(arguments, cursor, horizon)
	}
	if read.pinned {
		arguments = append(arguments, read.login)
	}
	switch {
	case routes:
	case read.filters.ChangedAfter:
		arguments = append(arguments, read.page.Limit)
	default:
		arguments = append(arguments, read.page.Limit, read.page.Offset)
	}
	return arguments
}

// examinedArguments are the parameters of read's examined text (issueChangedAfterExaminedV2Query).
func (read v2IssueListRead) examinedArguments(cursor, horizon int64) []any {
	arguments := make([]any, 0, 5)
	if read.filters.Ancestor {
		arguments = append(arguments, read.anchor)
	}
	if read.filters.Key {
		arguments = append(arguments, read.keys)
	}
	if read.filters.ProjectScan {
		arguments = append(arguments, read.projects)
	}
	return append(arguments, cursor, horizon)
}

// readPageSummaries reads, through q, the summaries of pageKeys alone through the key-set text, in
// issueListOrder: the second step of a route_status read beside one of the list's own filters,
// every filter and the reader's access having run in its first step; the read of a first page's
// items by the keys its key statement answered (readContinuedFirstPage); and the read of a later
// page's kept keys (answerLaterIssueListV2). None runs a filter of the list again. The key-set
// text holds the access clause, so every statement enforces it; it binds viewer, the reader's
// visibility (access.VisibilityArgument), and moved alone of the list's parameters. q is the pool
// on every read but a first page with continuation=true, whose statements all run on its
// transaction (readContinuedFirstPage).
func readPageSummaries(ctx context.Context, q queryer, viewer []byte, moved bool, pageKeys []string) ([]issueListItemV2, error) {
	arguments := []any{
		[]string{}, []string{}, "",
		(*time.Time)(nil), []string{}, false,
		[]int16{}, false,
		(*time.Time)(nil), (*time.Time)(nil),
		[]string{}, false, false,
		moved, false, "", "",
		(*time.Time)(nil),
		viewer,
		pageKeys,
		len(pageKeys), 0,
	}
	items, _, err := scanIssuePageV2(ctx, q, v2IssueListBuiltByKey[v2IssueListTextKey{filters: v2IssueFilterSet{Key: true}}], arguments)
	return items, err
}

// keptRouteCandidates keeps, in their order, the candidates whose route stands in routeStatus by
// roster's reach, at most limit of them where limit is above 0.
func keptRouteCandidates(candidates []v2IssueRouteCandidate, roster routeRoster, routeStatus string, limit int) []v2IssueRouteCandidate {
	kept := make([]v2IssueRouteCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if limit > 0 && len(kept) == limit {
			break
		}
		reach := roster.reach(candidate.route)
		if reach.RouteStatus != nil && *reach.RouteStatus == routeStatus {
			kept = append(kept, candidate)
		}
	}
	return kept
}

// routeCandidateKeys are the keys of candidates, in their order.
func routeCandidateKeys(candidates []v2IssueRouteCandidate) []string {
	keys := make([]string, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.key
	}
	return keys
}

// routeStatusPageOf is the route_status page of read's list beside one of the list's own filters,
// from candidates, the keys and routes its first step read under every other filter and the
// reader's access: kept, the keys of every candidate whose route stands in read's route_status by
// roster's reach (keptRouteCandidates), in their order, which the list's total counts; and items,
// the summaries of the page's keys of kept alone, read through q by the key-set text
// (readPageSummaries), each with roster's reach, and nil, with no statement sent, where the page
// holds no key. answerFilteredIssueListV2 answers it.
func routeStatusPageOf(ctx context.Context, q queryer, read v2IssueListRead, candidates []v2IssueRouteCandidate, roster routeRoster) (kept []string, items []issueListItemV2, err error) {
	kept = routeCandidateKeys(keptRouteCandidates(candidates, roster, read.routeStatus, 0))
	pageKeys := pageOf(kept, read.page).Items
	if len(pageKeys) == 0 {
		return kept, nil, nil
	}
	if items, err = readPageSummaries(ctx, q, read.viewer, read.moved, pageKeys); err != nil {
		return nil, nil, err
	}
	return kept, applyRouteRoster(items, roster, ""), nil
}

// answerFilteredIssueListV2 runs a /api/v2 issue-list read with at least one new starting filter
// (ancestor=, key=, or ref= resolved to a key set) and no changed_after. When read.routeStatus is
// set, it reads candidates' keys and routes first, applies the Envoy roster in Go to choose the
// page's keys, and reads full summaries for the page's keys alone through the key-set text
// (routeStatusPageOf).
func (s *server) answerFilteredIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead) {
	if read.routeStatus == "" {
		items, total, err := scanIssuePageV2(r.Context(), s.deps.Store.Pool, read.text(false), read.arguments(false, 0, 0))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items, ok := s.enrichIssueListV2(w, r, items, "")
		if !ok {
			return
		}
		WriteJSON(w, http.StatusOK, newIssueListPageV2(items, total, read.page))
		return
	}

	// Step 1: read candidates' keys and routes alone (under every other filter and reader access).
	candidates, err := scanIssueRouteCandidatesV2(r.Context(), s.deps.Store.Pool, read.text(true), read.arguments(true, 0, 0), false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roster routeRoster
	if slices.ContainsFunc(candidates, func(c v2IssueRouteCandidate) bool { return c.route != nil }) {
		var ok bool
		if roster, ok = s.resolveRosterForListing(w, r, read.routeStatus); !ok {
			return
		}
	}
	kept, items, err := routeStatusPageOf(r.Context(), s.deps.Store.Pool, read, candidates, roster)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newIssueListPageV2(items, len(kept), read.page))
}

// changedAfterCursor is a changed_after page's cursor members where its page did not fill, from
// the count of the issues the read examined and their largest last_event_id
// (issueChangedAfterExaminedV2Query): complete, through the horizon, where the read ran out of
// issues at or below the horizon before it examined changedAfterExamined, or where the largest it
// examined is the horizon's own; otherwise not complete, through the largest it examined.
func changedAfterCursor(examined, largest, horizon int64) (through int64, complete bool) {
	if examined < changedAfterExamined || largest >= horizon {
		return horizon, true
	}
	return largest, false
}

// writeChangedAfterPageV2 answers a changed_after page (newChangedAfterPageV2) and, while it is
// not complete, adds Link: <its next target>; rel="next" (changedAfterNextLink) with Header().Add,
// so a Link value another layer set stays beside it.
func writeChangedAfterPageV2(w http.ResponseWriter, r *http.Request, items []issueListItemV2, query pageQuery, through int64, complete bool) {
	if !complete {
		w.Header().Add("Link", changedAfterNextLink(r, through))
	}
	WriteJSON(w, http.StatusOK, newChangedAfterPageV2(items, query, through, complete))
}

// answerChangedAfterIssueListV2 runs a changed_after read from cursor (the cursor's contract,
// spec v8 to v11). It reads the commit-safe horizon H first (sinceHorizon), so no statement
// examines an issue above it, and answers a cursor at or above H, or a key set left empty, with no
// item, changed_through H and changed_complete true. The page statement and, where the page did
// not fill, the examined count run in one `repeatable read, read only` transaction, so both read
// one snapshot. A page that filled answers its last item's last_event_id as changed_through,
// complete only when that is H; any other answers changedAfterCursor. total is null: a count would
// read each issue changed after the cursor. A page that is not complete links its next cursor
// (writeChangedAfterPageV2), and writes no continuation: a changed_after read keeps its own cursor
// (dispatch://INFRA-7641/spec R1).
//
// With route_status, the routes text reads every candidate of the examined that the other filters
// and the reader's access keep, and the examined count, in the transaction; the roster is read only
// once it has ended (Dispatch calls the listener outside a transaction), so whether the page fills
// is known only then, which is why the count always runs beside the candidates. The page's
// summaries are then read for its keys alone and answered in changedAfterOrderOf's order.
func (s *server) answerChangedAfterIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, cursor int64) {
	ctx := r.Context()
	horizon, err := s.sinceHorizon(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if cursor >= horizon || (read.filters.Key && len(read.keys) == 0) {
		writeChangedAfterPageV2(w, r, nil, read.page, horizon, true)
		return
	}
	if !read.filters.Ancestor && !read.filters.Key && len(read.projects) == 1 {
		read.filters.ProjectScan = true
	}
	examinedText := v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, examined: true}]
	readExamined := func(tx pgx.Tx) (through int64, complete bool, err error) {
		var examined, largest int64
		if err := tx.QueryRow(ctx, examinedText, read.examinedArguments(cursor, horizon)...).Scan(&examined, &largest); err != nil {
			return 0, false, err
		}
		through, complete = changedAfterCursor(examined, largest, horizon)
		return through, complete, nil
	}

	if read.routeStatus == "" {
		var items []issueListItemV2
		var through int64
		var complete bool
		err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			if items, err = scanIssueSummariesV2(ctx, tx, read.text(false), read.arguments(false, cursor, horizon)); err != nil {
				return err
			}
			if len(items) == read.page.Limit {
				through = *items[len(items)-1].LastEventID
				complete = through >= horizon
				return nil
			}
			through, complete, err = readExamined(tx)
			return err
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items, ok := s.enrichIssueListV2(w, r, items, "")
		if !ok {
			return
		}
		writeChangedAfterPageV2(w, r, items, read.page, through, complete)
		return
	}

	var candidates []v2IssueRouteCandidate
	var examinedThrough int64
	var examinedComplete bool
	err = pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if candidates, err = scanIssueRouteCandidatesV2(ctx, tx, read.text(true), read.arguments(true, cursor, horizon), true); err != nil {
			return err
		}
		examinedThrough, examinedComplete, err = readExamined(tx)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roster routeRoster
	if slices.ContainsFunc(candidates, func(c v2IssueRouteCandidate) bool { return c.route != nil }) {
		var ok bool
		if roster, ok = s.resolveRosterForListing(w, r, read.routeStatus); !ok {
			return
		}
	}
	kept := keptRouteCandidates(candidates, roster, read.routeStatus, read.page.Limit)
	through, complete := examinedThrough, examinedComplete
	if len(kept) == read.page.Limit {
		through = kept[len(kept)-1].lastEventID
		complete = through >= horizon
	}
	if len(kept) == 0 {
		writeChangedAfterPageV2(w, r, nil, read.page, through, complete)
		return
	}
	pageKeys := make([]string, len(kept))
	position := make(map[string]int, len(kept))
	for index, candidate := range kept {
		pageKeys[index] = candidate.key
		position[candidate.key] = index
	}
	items, err := readPageSummaries(ctx, s.deps.Store.Pool, read.viewer, read.moved, pageKeys)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	slices.SortFunc(items, func(a, b issueListItemV2) int { return position[a.Key] - position[b.Key] })
	for i := range items {
		items[i].IssueRouteReach = roster.reach(items[i].Route)
	}
	writeChangedAfterPageV2(w, r, items, read.page, through, complete)
}

// checkV2KeyBound enforces the raw-occurrence bound on repeated `key=` parameters.
func checkV2KeyBound(raw []string) error {
	if len(raw) > contracts.MaxIssuePageLimit {
		return errorf(apicode.InvalidQuery, "key names %d issues; it names at most %d", len(raw), contracts.MaxIssuePageLimit)
	}
	return nil
}
