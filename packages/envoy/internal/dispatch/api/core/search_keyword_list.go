package core

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	SearchKeywordListRows     = 300
	SearchKeywordListWideRows = 100000
	SearchKeywordListDeepest  = 6400
	searchKeywordListScan     = searchTotalCap + 1
	searchKeywordListKindScan = 120
	searchKeywordListDeeper   = 4
)

const (
	searchKeywordListUnwritten  = "unwritten_rows"
	searchKeywordListPathPrefix = "one-"
	searchKeywordListReadOrder  = "order by list, first, second, written_at desc, id, kind"
)

type searchKeywordListDepths struct {
	rows, scan, kindRows, kindScan int
	countsKinds                    bool
}

var searchKeywordListProductionDepths = searchKeywordListDepths{
	rows:     SearchKeywordListRows,
	scan:     searchKeywordListScan,
	kindRows: contracts.SearchKindDepth,
	kindScan: searchKeywordListKindScan,
}

func (d searchKeywordListDepths) countingKinds() searchKeywordListDepths {
	d.kindScan, d.countsKinds = searchKeywordListScan, true
	return d
}

func (d searchKeywordListDepths) deeper() searchKeywordListDepths {
	d.scan = min(d.scan*searchKeywordListDeeper, SearchKeywordListDeepest)
	d.kindScan = min(d.kindScan*searchKeywordListDeeper, SearchKeywordListDeepest)
	return d
}

type searchKeywordListIndex struct {
	name, text, exact string
	exactError        float64
}

func searchKeywordListSharedIndex() searchKeywordListIndex {
	return searchKeywordListIndex{name: searchBM25Index, text: "(s.text || '')", exact: searchKeywordListScore(), exactError: searchBM25StoredScoreError}
}

func searchKeywordListKindIndex(kind string, path searchBM25Path, missing store.SearchIndexSet) (index searchKeywordListIndex, kindTest string) {
	kindTest = "s.kind = " + store.QuoteLiteral(kind)
	if own := searchBM25KindIndex(kind); path != searchBM25Wide && !missing.Has(own) {
		return searchKeywordListIndex{name: own, text: "s.text", exact: searchBM25TextScore(own)}, kindTest
	}
	return searchKeywordListSharedIndex(), "(" + kindTest + ") is true"
}

func searchKeywordListScore() string {
	return "coalesce(" + searchBM25TermsScore("c.kind", "c.id") + ", " + searchBM25TextScore(searchBM25Index) + ")"
}

const searchKeywordListLongText = 65536

func searchKeywordListScanned(index searchKeywordListIndex, tests string, scan int) string {
	return fmt.Sprintf(`select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length(s.text) as bytes,
                                               bm25_get_current_score() as index_score
                                          from search_items s
                                         where %[3]s
                                         order by %[2]s <@> to_bm25query($1, %[1]s)
                                         limit %[4]d`, store.QuoteLiteral(index.name), index.text, tests, scan)
}

func searchKeywordListCandidates(index searchKeywordListIndex, tests, unwritten string, rows, scan int, guesses bool) string {
	unseen := "c.rounding + " + strconv.FormatFloat(index.exactError, 'f', -1, 64)
	candidates := fmt.Sprintf(`select w.*, case when w.known is null and w.alike > 1 then `+searchKeywordListWords("w")+` end as words,
                w.all_entries = %[5]d and (w.scanned < %[8]d or coalesce(w.last * (1 + w.unseen) <= w.cut, true)) as open
           from (select w.*, count(*) over (partition by w.low, w.high) as alike
           from (select c.*, nth_value(c.high, %[4]d) over (order by c.high rows between unbounded preceding and unbounded following) as cut,
                        nth_value(c.low, %[4]d) over (order by c.low rows between unbounded preceding and unbounded following) as inside
                   from (select c.*, c.value * (1 + c.margin) as low, c.value * (1 - c.margin) as high
                           from (select c.*, coalesce(c.known, c.guess) as value, %[6]s as unseen,
                                        case when c.known is not null then 0 when c.bytes > search_items_bm25_min_bytes() then %[6]s else c.rounding end as margin,
                                        count(*) filter (where c.from_scan) over () as scanned, max(c.index_score) filter (where c.from_scan) over () as last,
                                        max(c.entries) over () as all_entries
                                   from (select c.*, ((select sum(probe_word.qf) from %[7]s probe_word) + 10)::float8 / 4194304 as rounding
                                           from (select c.kind, c.id, c.written_at, c.item, c.name, c.bytes, true as from_scan, c.entries, c.index_score,
                                                        case when not c.noted then c.index_score end as guess,
                                                        case when not c.noted and (c.again or c.bytes >= %[9]d and (select count(*) from %[7]s) = 1
                                                               and coalesce((select stored_terms.length from search_items_bm25_terms stored_terms where stored_terms.kind = c.kind and stored_terms.id = c.id), %[9]d) >= search_items_bm25_fieldnorm(%[9]d))
                                                             then %[3]s end as known
                                                   from (select distinct on (e.item) e.*, count(*) over (partition by e.item) > 1 as again, count(*) over () as entries,
                                                                exists (select from search_items_unwritten u where u.kind = e.kind and u.id = e.id) as noted
                                                           from (%[1]s) e
                                                          order by e.item, e.index_score desc) c
                                                 union all
                                                 select c.kind, c.id, c.written_at, c.item, c.name, null::int, false, null::bigint, null::float8, null::float8, %[3]s
                                                   from %[2]s c) c) c) c) c) w
          where w.value is not null and (w.cut is null or w.low <= w.cut)) w`,
		searchKeywordListScanned(index, tests, scan), unwritten, index.exact, rows, scan, unseen, searchBM25ProbeName, min(scan, searchTotalCap+1), searchKeywordListLongText)
	if guesses {
		return `(select c.kind, c.id, c.written_at, c.item, c.name, true as body, c.known, c.low, c.high, c.words, c.open, case when row_number() over () = 1 then c.scanned end as matched
   from (` + candidates + `) c)`
	}
	return fmt.Sprintf(`(select best.kind, best.id, best.written_at, best.item, best.name, true as body, null::float8 as known, best.low, best.words, best.open, case when row_number() over () = 1 then best.scanned end as matched
   from (select c.* from (%s) c order by c.score, c.written_at desc, c.id limit %d) best)`, searchKeywordListSettled(candidates, index.exact, "coalesce(c.high >= c.inside, false) and "), rows)
}

func searchKeywordListWords(row string) string {
	const oneWord = "(select count(*) from " + searchBM25ProbeName + ") = 1"
	return strings.ReplaceAll(`(select case when long.class is not null and `+oneWord+` then array[long.class] else array[long.class] || (
                                               select array_agg(ts_rank('{1,1,1,0}', held.search, asked.word)) from search_items held
                                                cross join unnest((select array_agg(array_to_tsvector(array[probe_word.lexeme])::text::tsquery) from `+searchBM25ProbeName+` probe_word)) asked(word)
                                                where held.ctid = c.item) end
                                          from (select (select stored_terms.length::float4 from search_items_bm25_terms stored_terms
                                                         where c.bytes > search_items_bm25_min_bytes() and stored_terms.kind = c.kind and stored_terms.id = c.id) as class) long)`, " c.", " "+row+".")
}

func searchKeywordListSettled(rows, exact, only string) string {
	const (
		group  = "c.low, c.high, c.words, case when c.words is null then c.kind || c.id end"
		same   = "over (partition by " + group + ")"
		beside = "over (order by " + group + " groups between "
	)
	return `select c.*, coalesce(c.known, case when c.contested then max(c.found) ` + same + ` else c.low end) as score, c.known is null and not c.contested as rough
           from (select c.*, case when c.contested and c.first = 1 then ` + exact + ` end as found
                   from (select c.*, row_number() ` + same + ` as first,
                                ` + only + `c.known is null and (coalesce(max(c.high) ` + beside + `unbounded preceding and 1 preceding) >= c.low, false)
                                  or coalesce(min(c.low) ` + beside + `1 following and 1 following) <= c.high, false)) as contested
                           from (` + rows + `) c) c
                 offset 0) c`
}

func searchKeywordListScored(rows string) string {
	const same = "over (partition by c.kind, c.low, c.words, case when c.words is null then c.id end)"
	return `select c.*, coalesce(c.known, max(c.found) ` + same + `) as score
           from (select c.*, case when c.known is null and c.first = 1 then ` + searchKeywordListScore() + ` end as found
                   from (select c.*, row_number() ` + same + ` as first from (` + rows + `) c) c
                 offset 0) c`
}

func searchKeywordListCounts(kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchKeywordListDepths) bool {
	return (path == searchBM25Wide && kinds == 0 || depths.countsKinds) && !missing.Has(searchBM25CountIndex) && !missing.Has(searchBM25NewestIndex)
}

func searchKeywordListReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchKeywordListDepths, parts searchQueryParts) (read string, names bool) {
	p := searchBM25ReadParams(window)
	viewer, must, nameQuery := searchParam(p.viewer), searchParam(p.must), searchBM25NameQuery(p)
	label := searchBM25Label(projects)
	anyWord := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	filters := searchBM25Filters(projects, kinds, p)
	if !parts.words {
		if missing.Has(searchBM25NewestIndex) {
			return "", false
		}
		return `select list, kind, id, written_at, false as open, null::bigint as matched
  from (` + searchBM25NewestSQL(kinds, label, filters, searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(viewer))) + `) lists
 ` + searchKeywordListReadOrder, false
	}
	everyRow := anyWord + filters + " and not " + searchBM25StatusItem(p)
	few, ranked := searchBM25TitleTests(nameQuery)
	readsTitles := searchBM25ReadsTitles(missing)
	conditionDepths := searchBM25Depths{cutoff: depths.kindRows, candidates: searchBM25ConditionCandidateLimit}
	ctes := []string{searchBM25Probe(), searchKeywordListUnwritten + ` as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name
    from search_items_unwritten u
    join search_items s on s.kind = u.kind and s.id = u.id
   where ` + everyRow + `
  offset 0)`}
	var best, conditions, whole, counted, named, titles []string
	guesses := path == searchBM25Wide
	everyKind := guesses && kinds == 0
	if everyKind {
		best = append(best, searchKeywordListCandidates(searchKeywordListSharedIndex(), everyRow, searchKeywordListUnwritten, depths.rows, depths.scan, guesses))
	}
	for at, kind := range SearchIndexedKinds {
		if kinds&(1<<at) != 0 {
			continue
		}
		kindFilters := searchBM25FiltersOf(projects, p, "s.search", kind)
		if !everyKind {
			if kind == "comment" {
				kindFilters += " and not " + searchBM25StatusComment(viewer)
			}
			index, kindTest := searchKeywordListKindIndex(kind, path, missing)
			unwritten := "(select noted.* from " + searchKeywordListUnwritten + " noted where noted.kind = " + store.QuoteLiteral(kind) + ")"
			candidates := searchKeywordListCandidates(index, kindTest+" and "+anyWord+kindFilters, unwritten, depths.kindRows, depths.kindScan, guesses)
			if parts.conditions && path != searchBM25Wide && !missing.Has(searchBM25CountIndex) {
				condition, _ := searchBM25ConditionFirst(kind, anyWord, kindFilters, must, "", conditionDepths)
				conditions = append(conditions, condition)
				answered := searchBM25ConditionGate(must, conditionDepths.candidates) + " and " + searchKeywordListHoldsAll("condition_"+kind, conditionDepths.cutoff)
				whole = append(whole, answered)
				counted = append(counted, "case when "+answered+" then (select count(*) from condition_"+kind+") else 0 end")
				candidates = searchKeywordListMatchesFirst("condition_"+kind, answered, candidates)
			}
			if path == searchBM25Author {
				author := searchParam(p.author)
				authored, _ := searchBM25AuthorFirst(kind, anyWord, kindFilters, author, must, "", depths.kindRows)
				ctes = append(ctes, authored)
				candidates = searchKeywordListMatchesFirst("author_"+kind, author+" <> '' and "+searchKeywordListHoldsAll("author_"+kind, depths.kindRows), "("+candidates+")")
			}
			best = append(best, candidates)
		}
		if readsTitles && searchBM25Named(kind) {
			named = append(named, kind)
			titles = append(titles, searchBM25RankedTitleScan(kind, anyWord, kindFilters, nameQuery, ranked))
		}
	}
	if len(best) == 0 {
		return "", false
	}
	if len(named) > 0 {
		titles = append(titles, searchBM25FewTitlesScan(named, anyWord, searchBM25FiltersOf(projects, p, "s.search", named...), nameQuery, few))
	}
	if len(conditions) > 0 {
		ctes = append(append(ctes, searchBM25ConditionCandidates(must, conditionDepths.candidates)), conditions...)
	}
	among, rows := "", depths.rows
	if kinds != 0 {
		among, rows = "partition by r.kind ", depths.kindRows
	}
	counts, projected := searchKeywordListCounts(kinds, missing, path, depths), ""
	if kinds&(1<<searchCommentKind) == 0 {
		projected = "status_comments"
		limit := rows
		if counts {
			limit = searchTotalCap + 1
		}
		whole = append(whole, searchKeywordListHoldsAll(projected, limit-1))
		counted = append(counted, "(select count(*) from "+projected+")")
		ctes = append(ctes, projected+" as materialized "+searchBM25RankProjectedComments(projects, p, searchBM25Index, limit, searchBM25FiltersOf(projects, p, "", "comment")))
	}
	matched := "null::bigint"
	switch {
	case counts:
		counted = append(counted, "coalesce(max(matched) over (), 0)")
		matched = "least(" + strings.Join(counted, " + ") + ", " + strconv.Itoa(searchTotalCap+1) + ")::bigint"
	case len(conditions) > 0:
		matched = "case when " + strings.Join(whole, " and ") + " then " + strings.Join(counted, " + ") + " end"
	}
	return "with " + strings.Join(ctes, ",\n     ") + `
select list, kind, id, written_at, open, ` + matched + ` as matched
  from (` + searchKeywordListRanked(searchKeywordListBest(best, projected, among, rows, guesses), titles, nameQuery, guesses) + `) lists
 ` + searchKeywordListReadOrder, len(named) > 0
}

func searchKeywordListHoldsAll(matches string, cutoff int) string {
	return "(select count(*) from " + matches + ") <= " + strconv.Itoa(cutoff)
}

func searchKeywordListMatchesFirst(matches, answered, ordered string) string {
	return `(select answered.kind, answered.id, answered.written_at, answered.item, answered.name, answered.body, answered.score as known, null::float8 as low, null::float4[] as words, false as open, null::bigint as matched
   from ` + matches + ` answered
  where ` + answered + `)
union all
(select ordered.*
   from ` + ordered + ` ordered
  where not (` + answered + `))`
}

func searchKeywordListBest(best []string, projected, among string, rows int, guesses bool) string {
	candidates, rough := strings.Join(best, "\nunion all\n"), ""
	if projected != "" {
		known := "p.first, p.first"
		if guesses {
			known += ", p.first"
		}
		candidates += `
         union all
         select p.kind, p.id, p.written_at, null::tid, '', true, ` + known + ", null, false, null from " + projected + " p"
	}
	if guesses {
		candidates, rough = searchKeywordListSettled(candidates, searchKeywordListScore(), ""), ", listed.rough"
	} else {
		candidates = searchKeywordListScored(candidates)
	}
	return fmt.Sprintf(`(select listed.kind, listed.id, listed.written_at, listed.item, listed.name, listed.body, listed.score, listed.any_open as open, listed.all_matched as matched%[4]s
   from (select r.*, bool_or(r.open) over () as any_open, sum(r.matched) over () as all_matched,
                row_number() over (%[2]sorder by r.score, r.written_at desc, r.id) as place
           from (%[1]s) r) listed
  where listed.place <= %[3]d)`, candidates, among, rows, rough)
}

func searchKeywordListRanked(best string, titles []string, nameQuery string, guesses bool) string {
	title, score, rough, sure := "", "cs.score", "", ""
	if guesses {
		score, rough, sure = "case when c.rough then "+searchKeywordListScore()+" else cs.score end", ", bool_or(rough) as rough", ", false as rough"
	}
	if len(titles) > 0 {
		best += `
union all
select titled.*, false as open, null as matched` + sure + ` from (` + strings.Join(titles, "\nunion all\n") + `) titled`
		title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), %[4]s
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[2]s)`,
			store.QuoteLiteral(searchListTitle), nameQuery, store.QuoteLiteral(searchBM25NameIndex), score)
	}
	return fmt.Sprintf(`select v.list, c.kind, c.id, c.written_at, v.first, v.second, c.open, c.matched
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item, min(score) as score, bool_or(open) as open, max(matched) as matched%[5]s
                  from (%[1]s) candidates
                 group by kind, id) c
         cross join lateral (select coalesce(c.score, %[2]s) as score offset 0) cs
         cross join lateral (select %[3]s as list, cs.score as first, null::float8 as second
                              where c.body%[4]s) v`,
		best, searchKeywordListScore(), store.QuoteLiteral(searchListKeyword), title, rough)
}

const searchKeywordListRowsReached = `select count(*) >= $2
  from (select from search_items s where s.project_key = any($1::text[]) limit $2) counted`

func (p SearchParameters) keywordListPath(ctx context.Context, tx pgx.Tx, projects []string) (searchBM25Path, error) {
	var wide bool
	if err := tx.QueryRow(ctx, searchKeywordListRowsReached, projects, cmp.Or(p.wideRows, SearchKeywordListWideRows)).Scan(&wide); err != nil {
		return 0, fmt.Errorf("count the search_items rows of the search's projects: %w", err)
	}
	if wide {
		return searchBM25Wide, nil
	}
	return searchBM25Narrow, nil
}

func (p SearchParameters) oneKeywordList() bool {
	return !p.kindLists && !p.builtin && !p.missingIndexes.Has(searchBM25Index)
}

type searchReadPath struct {
	name string
	open bool
}

func (p SearchParameters) readPathName(path searchBM25Path) string {
	if p.oneKeywordList() {
		return searchKeywordListPathPrefix + path.String()
	}
	return path.String()
}

const (
	searchIndexCacheOff   = `set local pg_textsearch.memtable_cache_enabled = off`
	searchIndexCacheReset = `set local pg_textsearch.memtable_cache_enabled to default`
)

func (p SearchParameters) keywordListScan(scan []string) []string {
	if p.oneKeywordList() {
		return append(scan, searchIndexCacheOff)
	}
	return scan
}

func (p SearchParameters) keywordListReset(reset string) string {
	if p.oneKeywordList() {
		return reset + "; " + searchIndexCacheReset
	}
	return reset
}

func (pair *searchStatements) buildKeywordListReads(kinds SearchKinds, missing store.SearchIndexSet) {
	read := func(projects searchProjectScope, window searchWindow, path searchBM25Path) (string, bool) {
		return searchKeywordListReadSQL(projects, window, kinds, missing, path, searchKeywordListProductionDepths, searchWordsAlone)
	}
	for path := range searchBM25Paths {
		pair.bm25Read[path], pair.bm25ReadNames[path] = read(searchOneProject, searchSince, path)
		pair.bm25ReadSeveral[path], _ = read(searchSeveralProjects, searchSince, path)
		pair.bm25ReadUntil[path], _ = read(searchOneProject, searchUntil, path)
		pair.bm25ReadSeveralUntil[path], _ = read(searchSeveralProjects, searchUntil, path)
		pair.bm25ReadReaders[path], _ = read(searchReadersProjects, searchSince, path)
		pair.bm25ReadReadersUntil[path], _ = read(searchReadersProjects, searchUntil, path)
	}
}

func readKeywordList(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, statement string, names bool) (searchBM25Read, error) {
	path := searchBM25Narrow
	switch read.path.name {
	case parameters.readPathName(searchBM25Wide):
		path = searchBM25Wide
	case parameters.readPathName(searchBM25Author):
		path = searchBM25Author
	}
	arguments := searchBM25ReadArguments(parameters, read.engine, names)
	depths := searchKeywordListProductionDepths
	if parameters.scanCounts && read.engine.conditions != "" && read.matched == nil {
		depths = depths.countingKinds()
		statement, _ = parameters.keywordListRead(path, depths, read.engine.parts())
	}
	counts := searchKeywordListCounts(parameters.Kinds.candidateKinds(), parameters.missingIndexes, path, depths)
	for {
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		answered, err := scanKeywordList(rows, read.engine)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		answered.path.name = read.path.name
		switch {
		case read.matched != nil:
			answered.matched = read.matched
		case counts && len(answered.ids) == 0:
			answered.matched = new(int64)
		}
		if !answered.path.open {
			return answered, nil
		}
		depths = depths.deeper()
		next, _ := parameters.keywordListRead(path, depths, read.engine.parts())
		if next == statement {
			return answered, nil
		}
		statement = next
	}
}

func scanKeywordList(rows pgx.Rows, engine searchEngine) (searchBM25Read, error) {
	defer rows.Close()
	read := searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		var open bool
		if err := rows.Scan(&list, &kind, &id, &written, &open, &read.matched); err != nil {
			return searchBM25Read{}, err
		}
		read.path.open = read.path.open || open
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, err
	}
	return read, nil
}

func (p SearchParameters) keywordListRead(path searchBM25Path, depths searchKeywordListDepths, parts searchQueryParts) (read string, names bool) {
	window := searchSince
	if p.Until != nil {
		window = searchUntil
	}
	return searchKeywordListReadSQL(p.keywordScope(), window, p.Kinds.candidateKinds(), p.missingIndexes, path, depths, parts)
}

func searchPageCut(oneKeywordList bool) string {
	if oneKeywordList {
		return "pos <= $7 or list = " + store.QuoteLiteral(searchListKeyword)
	}
	return "pos <= $7"
}
