package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueListItemV2 is one row of GET /api/v2/issues and GET /api/v2/projects/{key}/issues:
// model.IssueSummary beside the id of the issue's newest event, null where the issue has none.
// model.IssueSummary and /api/v1 answers do not change.
type issueListItemV2 struct {
	model.IssueSummary
	LastEventID *int64 `json:"last_event_id"`
}

// issueListPageV2 is one page of GET /api/v2/issues and GET /api/v2/projects/{key}/issues:
// the list envelope whose total can be null (logPage), over issueListItemV2 rows.
type issueListPageV2 struct {
	logPage[issueListItemV2]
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

// issueListRowV2 scans one /api/v2 listing row: issueSummaryRow followed by issues.last_event_id.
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

// v2IssueFilterSet names the subset of new /api/v2 starting filters a statement text is built for.
// A later slice adds ChangedAfter here so the builder writes one arm-free text per subset.
type v2IssueFilterSet struct {
	Ancestor bool
	Key      bool
}

func (f v2IssueFilterSet) hasFilter() bool {
	return f.Ancestor || f.Key
}

func (f v2IssueFilterSet) prefix() string {
	switch {
	case f.Ancestor && f.Key:
		return "ancestor_key"
	case f.Ancestor:
		return "ancestor"
	case f.Key:
		return "key"
	default:
		return "plain"
	}
}

// v2IssueListTextKey identifies one compiled statement text in v2IssueListTexts.
type v2IssueListTextKey struct {
	filters v2IssueFilterSet
	pinned  bool
	routes  bool // for plain: unpaged (route_status); for filtered: keys-and-routes only
}

func (k v2IssueListTextKey) name() string {
	name := k.filters.prefix()
	if k.pinned {
		name += "_pinned"
	}
	switch {
	case !k.filters.hasFilter() && k.routes:
		name += "_unpaged"
	case k.routes:
		name += "_routes"
	default:
		name += "_paged"
	}
	return name
}

// Plain /api/v2 filter clauses: identical to the pre-access /api/v2 filters ($1..$19) plus $20
// bound to access.VisibilityArgument(viewer) for access.ProjectClause.
var (
	issueListFiltersV2WithAccess = issueListFiltersV2 + `
		  and ` + access.ProjectClause("i.project_key", "$20")
	issuePriorityFilterTermsV2WithAccess = issuePriorityFilterTermsOver(
		issueListProjectFilterV2 + ` and ` + access.ProjectClause("i.project_key", "$20"),
	)
)

const issueListFiltersV2WithAccessParameters = issueListFiltersV2Parameters + 1

// v2IssueListTextsBundle holds every /api/v2 issue-list statement text built at package init,
// indexed both by structured key (for handler dispatch) and by name (for the access inventory).
type v2IssueListTextsBundle struct {
	byKey  map[v2IssueListTextKey]string
	byName map[string]string
}

func buildV2IssueListTexts() v2IssueListTextsBundle {
	bundle := v2IssueListTextsBundle{
		byKey:  map[v2IssueListTextKey]string{},
		byName: map[string]string{},
	}
	sets := []v2IssueFilterSet{
		{Ancestor: false, Key: false},
		{Ancestor: false, Key: true},
		{Ancestor: true, Key: false},
		{Ancestor: true, Key: true},
	}
	for _, set := range sets {
		for _, pinned := range []bool{false, true} {
			for _, routes := range []bool{false, true} {
				key := v2IssueListTextKey{filters: set, pinned: pinned, routes: routes}
				var sqlText string
				if !set.hasFilter() {
					sqlText = issuePlainListingV2Query(pinned, !routes)
				} else {
					sqlText = issueFilteredListingV2Query(set, pinned, routes)
				}
				bundle.byKey[key] = sqlText
				bundle.byName[key.name()] = sqlText
			}
		}
	}
	return bundle
}

// v2IssueListBuilt and the four plain /api/v2 statement variables are initialized as package vars
// (before any init or test var such as priority_list_harness_test.go's listingStatements reads them).
var (
	v2IssueListBuilt       = buildV2IssueListTexts()
	v2IssueListBuiltByKey  = v2IssueListBuilt.byKey
	v2IssueListBuiltByName = v2IssueListBuilt.byName

	listIssuesV2Query           = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: false, routes: true}]
	listPinnedIssuesV2Query     = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: true, routes: true}]
	listIssuesV2PageQuery       = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: false, routes: false}]
	listPinnedIssuesV2PageQuery = v2IssueListBuiltByKey[v2IssueListTextKey{pinned: true, routes: false}]
)

// V2IssueListTexts returns a copy of every statement text the /api/v2 issue-list builder wrote,
// keyed by its inventory name, so tests can hold every generated text to the access rule.
func (s *server) V2IssueListTexts() map[string]string {
	return maps.Clone(v2IssueListBuiltByName)
}

// issuePlainListingV2Query builds one plain /api/v2 listing statement (no ancestor= or key=):
// the same shape as issueListingQuery, carrying access.ProjectClause in matched ($20) and reading
// i.last_event_id as its final column.
func issuePlainListingV2Query(pinned, paged bool) string {
	parameter := issueListFiltersV2WithAccessParameters + 1
	pinnedJoin := ""
	if pinned {
		pinnedJoin = fmt.Sprintf("\n\t\tjoin user_issue_state s on s.issue_key = i.key and s.login = $%d and s.pinned", parameter)
		parameter++
	}
	const chain = "subjects_chain"
	rowColumns, rows, from, seed := issueListRowColumns+", i.last_event_id", "filtered", "filtered i", "filtered i"
	pageTerms, columns := "", issueSummaryColumns(issueAdvancesColumns)+",\n\t       i.last_event_id"
	if paged {
		rowColumns, rows = `i.key, i.status, i.rank, i.created_at`, "listed"
		from, seed = "listed join issues i on i.key = listed.key", "subjects s join issues i on i.key = s.key"
		pageTerms = fmt.Sprintf(`, page as (
		select i.key from filtered i
		order by %s
		limit $%d offset $%d
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select f.key from filtered f limit 1), false where not exists (select 1 from page)
	)`, issueListOrder, parameter, parameter+1)
		columns = "(select count(*) from filtered) as total, listed.in_page,\n\t       " + columns
	}
	terms := issueAdvancesTermsOn(chain, issueAdvancesLive) + `, ` +
		issueComponentsTermsOn(chain) + `, ` +
		refs.IssueRepoTermsOn(chain) + `, ` +
		refs.IssuePriorityTermsOn(chain)
	return `with recursive ` + issueAdvancesFilterTerms + `, ` + issuePriorityFilterTermsV2WithAccess + `, ` +
		issueListFiltered(issueListFiltersV2WithAccess, rowColumns, pinnedJoin) + pageTerms + `, subjects as (
		select key from ` + rows + `
	), ` + refs.IssueChainTerm(chain, seed) + `, ` + terms + `
	select ` + columns + `
	from ` + from + `
	` + issueSummaryJoins(true) + `
	order by ` + issueListOrder + `
`
}

// issueFilteredChainTerm writes a parent-chain climb named chain starting from `from` (which names
// each subject as `i`) and climbing parent rows from `sourceTable` (either `ancestor_nodes` for
// `ancestor=` texts, reading zero extra rows from `issues`, or `issues` for `key=`-only texts).
// It mirrors refs.IssueChainTerm's columns and stop flags verbatim so refs.IssueRepoTermsOn,
// refs.IssuePriorityTermsOn, issueComponentsTermsOn and issueAdvancesTermsOn work over it.
func issueFilteredChainTerm(chain, from, sourceTable string) string {
	return chain + ` as (
		select i.key as start, i.key, i.parent_key, i.project_key, i.priority, i.repo,
		       true as in_project, true as repo_open, true as priority_open, 0 as depth
		from ` + from + `
		union all
		select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
		       c.in_project and ` + refs.IssueParentInProject + `,
		       c.repo_open and c.repo is null and ` + refs.IssueParentInProject + `,
		       c.priority_open and c.priority is null,
		       c.depth + 1
		from ` + chain + ` c join ` + sourceTable + ` p on p.key = c.parent_key
		where c.depth < ` + parentDepthCapSQL + `
	)`
}

// issueFilteredListingV2Query writes one arm-free /api/v2 listing statement for a non-empty subset
// of the new starting filters (`ancestor=`, `key=`, or both), pinned or not, either paged (full
// summaries with `last_event_id` and `total`) or routes-only (candidate keys and routes in
// `issueListOrder` for two-step `route_status` filtering).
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
	nextParam := 20
	anchorParam := ""
	if f.Ancestor {
		anchorParam = fmt.Sprintf("$%d", nextParam)
		nextParam++
	}
	keyParam := ""
	if f.Key {
		keyParam = fmt.Sprintf("$%d", nextParam)
		nextParam++
	}
	pinnedJoin := ""
	if pinned {
		pinnedJoin = fmt.Sprintf("\n\t\tjoin user_issue_state s on s.issue_key = i.key and s.login = $%d and s.pinned", nextParam)
		nextParam++
	}
	limitParam, offsetParam := "", ""
	if !routes {
		limitParam = fmt.Sprintf("$%d", nextParam)
		offsetParam = fmt.Sprintf("$%d", nextParam+1)
	}

	const candidateCols = `key, project_key, parent_key, status, priority, rank, labels, repo, route, updated_at, created_at, closed_at`

	// 1. Starting set CTEs (never `from issues i` whole-table scan, no nullable filter arm).
	var startTerms string
	chainSource := "issues"
	switch {
	case f.Ancestor:
		chainSource = "ancestor_nodes"
		candidateWhere := ""
		if f.Key {
			candidateWhere = fmt.Sprintf("\n\t\twhere w.key = any(%s::text[])", keyParam)
		}
		// ancestor_walk starts at depth 0 (the anchor itself by issues_pkey) and walks down
		// issues_parent_key to depth parentDepthCap. ancestor_all keeps depth > 0 (the anchor is
		// never answered). anchor_chain climbs strictly above depth 0 (0 reads of issues for a
		// root; 3 reads for an issue 3 below its root), gated on ancestor_all being non-empty.
		startTerms = fmt.Sprintf(`ancestor_walk as (
		select i.key, i.project_key, i.parent_key, i.status, i.priority, i.rank,
		       i.labels, i.repo, i.route, i.updated_at, i.created_at, i.closed_at,
		       0 as depth
		from issues i
		where i.key = %[1]s
		union
		select c.key, c.project_key, c.parent_key, c.status, c.priority, c.rank,
		       c.labels, c.repo, c.route, c.updated_at, c.created_at, c.closed_at,
		       w.depth + 1
		from ancestor_walk w
		join issues c on c.parent_key = w.key
		where w.depth < %[2]s and c.key <> %[1]s
	), ancestor_all as materialized (
		select distinct on (w.key) %[3]s
		from ancestor_walk w
		where w.depth > 0
		order by w.key, w.depth
	), anchor_chain as materialized (
		select p.key, p.parent_key, p.project_key, p.priority, p.repo, 1 as depth
		from ancestor_walk root
		join issues p on p.key = root.parent_key
		where root.depth = 0 and root.parent_key is not null and exists (select 1 from ancestor_all)
		union all
		select p.key, p.parent_key, p.project_key, p.priority, p.repo, a.depth + 1
		from anchor_chain a
		join issues p on p.key = a.parent_key
		where a.depth < %[2]s
	), ancestor_nodes as materialized (
		select distinct on (key) key, parent_key, project_key, priority, repo
		from (
			select key, parent_key, project_key, priority, repo from ancestor_walk
			union all
			select key, parent_key, project_key, priority, repo from anchor_chain
		) u
		order by key
	), candidates as materialized (
		select %[3]s
		from ancestor_all w%[4]s
	)`, anchorParam, parentDepthCapSQL, candidateCols, candidateWhere)
	case f.Key:
		startTerms = fmt.Sprintf(`candidates as materialized (
		select i.key, i.project_key, i.parent_key, i.status, i.priority, i.rank,
		       i.labels, i.repo, i.route, i.updated_at, i.created_at, i.closed_at
		from unnest(%s::text[]) as req(key)
		join issues i on i.key = req.key
	)`, keyParam)
	}

	// 2. Apply row-local filters, pinned join, and reader access clause to candidates.
	// When routes is true, issueMovedJoin is omitted so $14 (moved) is referenced as a constant
	// guard to keep PostgreSQL parameter types ($1..$19) identical across paged and routes texts.
	movedTypeGuard := ""
	if routes {
		movedTypeGuard = "\n\t\t  and ($14::boolean or true)"
	}
	baseMatched := `base_matched as materialized (
		select i.*
		from candidates i` + pinnedJoin + `
		where ` + issueListProjectFilterV2 + `
		  and ` + access.ProjectClause("i.project_key", "$19") + `
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = $3)
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and ($5::text[] = '{}' or (select array_agg(translate(label, $16::text, $17::text)) from unnest(i.labels) as label) @> $5)
		  and ` + issueListOpenFilter + `
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)` + movedTypeGuard + `
	)`

	// 3. Test priority= and advances= (with own=) on base_matched's own rows through their parent
	// chains only — never by project-wide priority_candidates or advancing terms. The chain is
	// gated on either filter being active so requests without priority= or advances= pay nothing.
	filterChainSeed := `base_matched i where (cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)`
	filterChainTerms := issueFilteredChainTerm("filter_chain", filterChainSeed, chainSource) + `, filter_priority_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from filter_chain c
		where c.priority_open and (cardinality($7::smallint[]) > 0 or $8::boolean)
	), filter_priority as (
		select c.start as key, max(c.priority) as priority
		from filter_priority_chain c
		where c.priority is not null
		group by c.start
	), filter_advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from filter_chain c
		where cardinality($11::text[]) > 0 or $12::boolean or $13::boolean
	), filter_advances_current as (
		` + prioritystore.AdvancesTupleRead(`, t.asserted`, `and t.from_id in (select issue_key from filter_advances_chain)`) + `
	), filter_advances as (
		select c.start as key,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as own_ids,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited_ids
		from filter_advances_chain c
		left join filter_advances_current cu on cu.from_id = c.issue_key
		left join ` + issueAdvancesLive + `
		group by c.start
	)`

	filtered := `filtered as materialized (
		select i.key, i.status, i.rank, i.created_at, i.route
		from base_matched i
		where ((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from filter_priority where priority = any($7::smallint[]))
		       or ($8::boolean and i.priority is null and i.key not in (select key from filter_priority)))
		  and ((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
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
		       )))
	)`

	if routes {
		return `with recursive ` + startTerms + `, ` + baseMatched + `, ` + filterChainTerms + `, ` + filtered + `
	select i.key, i.route
	from filtered i
	order by ` + issueListOrder + `
`
	}

	const chain = "subjects_chain"
	pageTerms := fmt.Sprintf(`page as (
		select i.key from filtered i
		order by %s
		limit %s offset %s
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select f.key from filtered f limit 1), false where not exists (select 1 from page)
	)`, issueListOrder, limitParam, offsetParam)

	subjectsSeed := "subjects s join issues i on i.key = s.key"
	if f.Ancestor {
		subjectsSeed = "subjects s join ancestor_nodes i on i.key = s.key"
	}
	summaryTerms := issueAdvancesTermsOn(chain, issueAdvancesLive) + `, ` +
		issueComponentsTermsOn(chain) + `, ` +
		refs.IssueRepoTermsOn(chain) + `, ` +
		refs.IssuePriorityTermsOn(chain)
	columns := "(select count(*) from filtered) as total, listed.in_page,\n\t       " +
		issueSummaryColumns(issueAdvancesColumns) + ",\n\t       i.last_event_id"

	return `with recursive ` + startTerms + `, ` + baseMatched + `, ` + filterChainTerms + `, ` + filtered + `, ` +
		pageTerms + `, subjects as (
		select key from listed
	), ` + issueFilteredChainTerm(chain, subjectsSeed, chainSource) + `, ` + summaryTerms + `
	select ` + columns + `
	from listed join issues i on i.key = listed.key
	` + issueFilteredSummaryJoins() + `
	order by ` + issueListOrder + `
`
}

// issueFilteredSummaryJoins is issueSummaryJoins(true) with issueProgressLateral in place of the
// grouped `where c.parent_key in (select key from subjects)` subquery: a filtered /api/v2 page has
// at most 250 items, and the correlated lateral always probes issues_parent_key per page item
// rather than risking a hash semi-join sequential scan of issues on smaller corpora.
func issueFilteredSummaryJoins() string {
	return `left join (
		select l.issue_key, array_agg(l.target_key order by l.target_key) as keys
		from issue_links l
		where l.kind = 'blocked_by' and l.issue_key in (select key from subjects)
		group by l.issue_key
	) blockers on blockers.issue_key = i.key
	left join (
		select a.issue_key, a.id::text as id
		from artifacts a
		where a.is_primary and a.issue_key in (select key from subjects)
	) spec on spec.issue_key = i.key
	left join (
		select a.issue_key, count(*) as total
		from asks a
		where a.state = 'open' and a.issue_key in (select key from subjects)
		group by a.issue_key
	) open_asks on open_asks.issue_key = i.key` +
		issueProgressLateral + `
	` + issueListAdvancesJoin + `
	` + issueComponentsJoin + `
	` + refs.IssueRepoJoin + `
	` + refs.IssuePriorityJoin + `
	` + issueMovedJoin
}

// v2IssueRouteCandidate is one candidate row read by the first step of a `route_status` listing
// beside a new /api/v2 filter: its key and route alone, already ordered in `issueListOrder`.
type v2IssueRouteCandidate struct {
	key   string
	route *string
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

// scanIssueSummariesV2 runs an unpaged /api/v2 listing query (plain list with route_status) and
// returns its rows with the pooled connection already released.
func (s *server) scanIssueSummariesV2(ctx context.Context, listQuery string, arguments []any) ([]issueListItemV2, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listQuery, arguments...)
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

// scanIssuePageV2 runs a paged /api/v2 listing query and returns the page's rows and total count.
func (s *server) scanIssuePageV2(ctx context.Context, listQuery string, arguments []any) ([]issueListItemV2, int, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listQuery, arguments...)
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
// beside a new /api/v2 filter.
func (s *server) scanIssueRouteCandidatesV2(ctx context.Context, listQuery string, arguments []any) ([]v2IssueRouteCandidate, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	candidates := []v2IssueRouteCandidate{}
	for rows.Next() {
		var cand v2IssueRouteCandidate
		if err := rows.Scan(&cand.key, &cand.route); err != nil {
			return nil, err
		}
		candidates = append(candidates, cand)
	}
	return candidates, rows.Err()
}

// resolveRosterForListing loads the Envoy route roster for a listing that holds at least one
// routed issue, refusing 503 when a judged route_status filter cannot be evaluated.
func (s *server) resolveRosterForListing(w http.ResponseWriter, r *http.Request, routeStatus string) (routeRoster, bool) {
	judged := routeStatus != "" && routeStatus != model.RouteUnknown
	var roster routeRoster
	var err error
	if judged {
		if roster, err = s.readRouteRoster(r.Context()); err != nil {
			s.writeHandlerError(w, r, err)
			return routeRoster{}, false
		}
	} else {
		roster = s.routeRosterOrUnknown(r.Context())
	}
	if judged && !roster.answered {
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return routeRoster{}, false
		}
		writeError(w, r, apicode.EnvoyUnavailable,
			"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues")
		return routeRoster{}, false
	}
	return roster, true
}

// enrichIssueListV2 attaches Envoy route reach to routed rows of items (if any) and, when
// routeStatus is non-empty, drops rows whose route does not stand in routeStatus.
func (s *server) enrichIssueListV2(w http.ResponseWriter, r *http.Request, items []issueListItemV2, routeStatus string) ([]issueListItemV2, bool) {
	if slices.ContainsFunc(items, func(item issueListItemV2) bool { return item.Route != nil }) {
		roster, ok := s.resolveRosterForListing(w, r, routeStatus)
		if !ok {
			return nil, false
		}
		for i := range items {
			items[i].IssueRouteReach = roster.reach(items[i].Route)
		}
	}
	if routeStatus != "" {
		items = slices.DeleteFunc(items, func(item issueListItemV2) bool {
			return item.RouteStatus == nil || *item.RouteStatus != routeStatus
		})
	}
	return items, true
}

// answerFilteredIssueListV2 runs a /api/v2 issue-list read with at least one new starting filter
// (ancestor=, key=, or ref= resolved to a key set). When routeStatus is set, it reads candidates'
// keys and routes first, applies the Envoy roster in Go to choose the page's keys, and reads full
// summaries for the page's keys alone through the key-set text.
func (s *server) answerFilteredIssueListV2(
	w http.ResponseWriter, r *http.Request,
	filterSet v2IssueFilterSet,
	anchor string, keySet []string,
	projects, statuses, labels []string,
	parent string,
	updatedFrom, updatedTo, closedFrom, closedTo *time.Time,
	open bool,
	priorities []int16, unsetPriority bool,
	advances []string, noAdvances, anyAdvances bool,
	moved, own, pinned bool,
	labelsFrom, labelsTo string,
	viewerArg []byte,
	login, routeStatus string,
	page pageQuery,
) {
	commonArgs := []any{
		projects, statuses, parent,
		store.MicrosecondCeiling(updatedFrom), labels, open,
		priorities, unsetPriority,
		store.MicrosecondCeiling(closedFrom), store.MicrosecondCeiling(closedTo),
		advances, noAdvances, anyAdvances,
		moved, own, labelsFrom, labelsTo,
		store.MicrosecondCeiling(updatedTo),
		viewerArg,
	}
	buildArgs := func(fs v2IssueFilterSet, anc string, ks []string, isPinned bool, isRoutes bool, limit, offset int) []any {
		args := append(slices.Clone(commonArgs), nil)[:len(commonArgs)]
		if fs.Ancestor {
			args = append(args, anc)
		}
		if fs.Key {
			args = append(args, ks)
		}
		if isPinned {
			args = append(args, login)
		}
		if !isRoutes {
			args = append(args, limit, offset)
		}
		return args
	}

	if routeStatus == "" {
		query := v2IssueListBuiltByKey[v2IssueListTextKey{filters: filterSet, pinned: pinned, routes: false}]
		args := buildArgs(filterSet, anchor, keySet, pinned, false, page.Limit, page.Offset)
		items, total, err := s.scanIssuePageV2(r.Context(), query, args)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items, ok := s.enrichIssueListV2(w, r, items, "")
		if !ok {
			return
		}
		WriteJSON(w, http.StatusOK, newIssueListPageV2(items, total, page))
		return
	}

	// Step 1: read candidates' keys and routes alone (under every other filter and reader access).
	routesQuery := v2IssueListBuiltByKey[v2IssueListTextKey{filters: filterSet, pinned: pinned, routes: true}]
	routesArgs := buildArgs(filterSet, anchor, keySet, pinned, true, 0, 0)
	candidates, err := s.scanIssueRouteCandidatesV2(r.Context(), routesQuery, routesArgs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var roster routeRoster
	if slices.ContainsFunc(candidates, func(c v2IssueRouteCandidate) bool { return c.route != nil }) {
		var ok bool
		if roster, ok = s.resolveRosterForListing(w, r, routeStatus); !ok {
			return
		}
	}
	keptKeys := make([]string, 0, len(candidates))
	for _, c := range candidates {
		reach := roster.reach(c.route)
		if reach.RouteStatus != nil && *reach.RouteStatus == routeStatus {
			keptKeys = append(keptKeys, c.key)
		}
	}
	total := len(keptKeys)
	start := min(page.Offset, total)
	end := start + min(page.Limit, total-start)
	pageKeys := keptKeys[start:end]
	if len(pageKeys) == 0 {
		WriteJSON(w, http.StatusOK, newIssueListPageV2(nil, total, page))
		return
	}

	// Step 2: read full summaries of the page's keys alone through the key-set text.
	// Every filter and access check already ran in Step 1; we still bind viewerArg on the key-set
	// text so every statement enforces access.ProjectClause.
	summaryArgs := []any{
		[]string{}, []string{}, "",
		(*time.Time)(nil), []string{}, false,
		[]int16{}, false,
		(*time.Time)(nil), (*time.Time)(nil),
		[]string{}, false, false,
		moved, false, "", "",
		(*time.Time)(nil),
		viewerArg,
		pageKeys,
		len(pageKeys), 0,
	}
	summaryQuery := v2IssueListBuiltByKey[v2IssueListTextKey{filters: v2IssueFilterSet{Key: true}, pinned: false, routes: false}]
	items, _, err := s.scanIssuePageV2(r.Context(), summaryQuery, summaryArgs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for i := range items {
		items[i].IssueRouteReach = roster.reach(items[i].Route)
	}
	WriteJSON(w, http.StatusOK, newIssueListPageV2(items, total, page))
}

// checkV2KeyBound enforces the raw-occurrence bound on repeated `key=` parameters.
func checkV2KeyBound(raw []string) error {
	if len(raw) > contracts.MaxIssuePageLimit {
		return errorf(apicode.InvalidQuery, "key names %d issues; it names at most %d", len(raw), contracts.MaxIssuePageLimit)
	}
	return nil
}
