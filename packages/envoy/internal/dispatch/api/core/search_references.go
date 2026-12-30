package core

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (p SearchParameters) onlyKey() string {
	if p.Versions != nil || p.KeywordsOnly || p.Kinds == SearchNoKind&^(1<<searchIssueKind) {
		return ""
	}
	keys, _ := searchKeyForms(p.Text)
	if len(keys) != 1 || !strings.EqualFold(strings.TrimSpace(p.Text), keys[0]) {
		return ""
	}
	return keys[0]
}

func searchKeyProjectReadable(key, viewer string) string {
	return `exists (select from projects p where p.key = ` + access.KeyProjectSQL(key) + ` and ` + access.ProjectClause("p.key", viewer) + `)`
}

var searchReferencesScan = []string{
	searchClientConnectionCheck,
	`set local plan_cache_mode = force_generic_plan`,
}

var searchReferencesParams = searchBM25Params{status: 3, author: 4, since: 5, until: 6, seen: 7, viewer: 8}

const (
	searchReferencesKey   = "$1"
	searchReferencesKinds = "$9::text[]"
	searchReferencesLinks = "$10"
)

type searchReferencesStatements struct{ issue, items string }

var searchReferencesByScope = [...]func() searchReferencesStatements{
	searchOneProject:      sync.OnceValue(func() searchReferencesStatements { return searchReferencesIn(searchOneProject) }),
	searchSeveralProjects: sync.OnceValue(func() searchReferencesStatements { return searchReferencesIn(searchSeveralProjects) }),
}

func searchReferencesIn(projects searchProjectScope) searchReferencesStatements {
	seen, viewer := searchParam(searchReferencesParams.seen), searchParam(searchReferencesParams.viewer)
	filters := searchBM25FiltersOn(projects, 0, searchReferencesParams, "")
	return searchReferencesStatements{
		issue: `
select ` + searchKeyProjectReadable(searchReferencesKey, viewer) + `,
       (select coalesce(s.kind = any(` + searchReferencesKinds + `)` + filters + `, false)
          from (select 'issue' as kind, i.key as id, i.key as issue_key, i.created_by as author, i.created_at as written_at,
                       'issue' as node_kind, i.key as node_id
                  from issues i
                 where i.key = ` + searchReferencesKey + ` and ` + access.ProjectClause("i.project_key", viewer) + `
                   and ` + refs.VisibleKind("issue", "i.key", seen) + `) s)`,
		items: refs.ReferencingItems(searchReferencesKey, seen, searchReferencesLinks) + `,
		referencing (kind, id, referenced_at) as (
			select case r.kind when 'artifact' then 'document' else r.kind end, r.id, r.referenced_at from referencing_items r
		)
select s.kind, s.id
  from (select * from referencing where kind = any(` + searchReferencesKinds + `) order by referenced_at desc, kind, id offset 0) r
  cross join lateral (
    select s.kind, s.id from search_items s where s.kind = r.kind and s.id = r.id` + filters + `
    offset 0) s
 order by r.referenced_at desc, r.kind, r.id
 limit ` + strconv.Itoa(searchTotalCap+1),
	}
}

type searchReference struct{ Kind, ID string }

func (s *Server) runReferencesSearch(ctx context.Context, trace *SearchTrace, parameters SearchParameters) (response displaymodel.SearchResponse, taken bool, err error) {
	key := parameters.onlyKey()
	if key == "" {
		return displaymodel.SearchResponse{}, false, nil
	}
	started, bound, step := time.Now(), s.StatementBound(), trace.start(searchStepKeys)
	defer func() {
		if err != nil {
			err = SearchFailed(ctx, SearchEndedAt(err, bound))
		}
		if taken || err != nil {
			parameters.noteShape(ctx, searchShapeReferences)
			step.endWith(ctx, err)
		}
		response.TookMS = time.Since(started).Milliseconds()
	}()
	tx, err := s.BeginSearchScan(ctx, searchReferencesScan, bound)
	if err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if ctx, parameters.Viewer, err = SnapshotViewerOf(ctx, tx); err != nil {
		return displaymodel.SearchResponse{}, false, err
	}
	kinds := parameters.Kinds.ranked()
	if parameters.Kinds == 0 {
		kinds = SearchIndexedKinds[:]
	}
	statements := searchReferencesByScope[parameters.projectScope()]()
	arguments := []any{key, parameters.projectArgument(), parameters.Status, parameters.Author, parameters.Since, parameters.Until,
		refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer), kinds}
	var projectReadable bool
	var issueListed *bool
	if err := tx.QueryRow(ctx, statements.issue, arguments...).Scan(&projectReadable, &issueListed); err != nil || !projectReadable {
		return displaymodel.SearchResponse{}, false, err
	}
	if issueListed == nil {
		return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: parameters.Limit, Offset: parameters.Offset}, true, nil
	}
	step.end(SearchOutcomeOK)
	step = trace.start(searchStepReferences)
	var listed []searchReference
	if *issueListed {
		listed = append(listed, searchReference{Kind: SearchIndexedKinds[searchIssueKind], ID: key})
	}
	rows, err := tx.Query(ctx, statements.items, append(arguments, pmdoc.LinkKinds())...)
	if err != nil {
		return displaymodel.SearchResponse{}, true, err
	}
	if listed, err = pgx.AppendRows(listed, rows, pgx.RowToStructByPos[searchReference]); err != nil {
		return displaymodel.SearchResponse{}, true, err
	}
	response, err = s.readReferencesPage(ctx, tx, parameters, key, listed)
	return response, true, err
}

func (s *Server) readReferencesPage(ctx context.Context, tx pgx.Tx, parameters SearchParameters, key string, listed []searchReference) (displaymodel.SearchResponse, error) {
	total := min(len(listed), searchTotalCap)
	from := min(parameters.Offset, total)
	page := listed[from:min(from+parameters.Limit, total)]
	kinds, ids, ranks := make([]string, len(page)), make([]string, len(page)), make([]float64, len(page))
	for index, item := range page {
		kinds[index], ids[index] = item.Kind, item.ID
		ranks[index] = 1 / float64(searchFusionK+from+index+1)
		if item == (searchReference{Kind: SearchIndexedKinds[searchIssueKind], ID: key}) {
			ranks[index] = searchOwnKeyLead + 0.5
		}
	}
	arguments := []any{parameters.Text, "", parameters.Limit, parameters.queryReading().FirstTerm(), headlineOptions, 0,
		kinds, ids, []string{}, "", "", nil, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer)}
	arguments = append(appendSearchOrigins(ctx, arguments, parameters.Trees), ranks, total, len(listed) > total)
	rows, err := tx.Query(ctx, searchReferencesPage, arguments...)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	defer rows.Close()
	return s.scanVisibleSearchRows(ctx, tx, rows, parameters, searchSnippetQuery{term: parameters.queryReading().FirstTerm()})
}

var searchReferencesPage = searchQOpenerIn(9, searchSince, false, searchOneProject) + `keyword_top as (
  select '` + searchListKeyword + `' as list, t.kind, t.id, null::timestamptz as written_at, t.rank as r
    from unnest($7::text[], $8::text[], $` + strconv.Itoa(searchSeenParam+4) + `::float8[]) as t(kind, id, rank)
),
` + searchKindsCTE(searchBM25Legs(searchOneProject, searchSince, 0), "", searchSeenParam) + `legs_unique as (
  select * from kinds
),
fused as (
  select kind, id, false as own_lead, r as score, null::text as passage_id, null::float8 as passage_score from kinds
),
totals as (
  select $` + strconv.Itoa(searchSeenParam+5) + `::bigint as total, $` + strconv.Itoa(searchSeenParam+5) + `::bigint as reachable,
         $` + strconv.Itoa(searchSeenParam+6) + `::boolean as capped
),
` + searchPresentPageAndTail(searchSeenParam)
