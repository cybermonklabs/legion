package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	SearchKeywordListRows     = 300
	SearchKeywordListWideRows = 100000
	searchKeywordListScan     = searchTotalCap + 1
	searchKeywordListShort    = SearchKeywordListRows + 50
	searchKeywordListUnsure   = 1000
	SearchKeywordListMatches  = 120
	searchKeywordListDeeper   = 4
)

const (
	searchKeywordListUnwritten  = "unwritten_rows"
	searchKeywordListAnswered   = "answered_kinds"
	searchKeywordListPathPrefix = "one-"
	searchKeywordListReadOrder  = "order by list, first, second, written_at desc, id, kind"

	searchKeywordListFirstBatch      = `set local pg_textsearch.default_limit = 16000`
	searchKeywordListLargeFirstBatch = `set local pg_textsearch.default_limit = 100000`
	searchKeywordListFirstBatchReset = `set local pg_textsearch.default_limit to default`
)

type searchKeywordListDepths struct {
	rows, scan, kindRows, kindScan, looked, titles int
	again, counted, batched                        bool
}

var searchKeywordListProductionDepths = searchKeywordListDepths{
	rows:     SearchKeywordListRows,
	scan:     searchKeywordListScan,
	kindRows: contracts.SearchKindDepth,
	looked:   searchConditionListed,
	kindScan: contracts.SearchKindDepth,
}

var searchKeywordListCountedDepths = searchKeywordListDepths{
	rows:    SearchKeywordListRows,
	scan:    searchKeywordListShort,
	counted: true,
}

func (d searchKeywordListDepths) deeper() searchKeywordListDepths {
	if d.again {
		d.scan *= searchKeywordListDeeper
	}
	d.kindScan *= searchKeywordListDeeper
	d.again = true
	return d
}

func searchKeywordListKindIndex(kind string, path searchBM25Path, missing store.SearchIndexSet) (index string, own bool) {
	own = path != searchBM25Wide && !missing.Has(searchBM25KindIndex(kind))
	if own {
		return searchBM25KindIndex(kind), own
	}
	return searchBM25Index, own
}

const (
	searchKeywordListLengths  = "bm25_lengths"
	searchKeywordListOneChunk = 262144
	searchKeywordListItemText = "select candidate_text.text from search_items candidate_text where candidate_text.ctid = c.item"
)

func searchKeywordListLengthSteps() string {
	steps := make([]string, 256)
	for at := range steps {
		step := at
		if at >= 24+8 {
			step = 24 + ((at-24)&7|8)<<((at-24)>>3-1)
		}
		steps[at] = strconv.Itoa(step)
	}
	return searchKeywordListLengths + " as materialized (select '{" + strings.Join(steps, ",") + "}'::int[] as steps)"
}

func searchKeywordListLengthOf(words string) string {
	const steps = "(select steps from " + searchKeywordListLengths + ")"
	return "(" + steps + ")[width_bucket(" + words + ", " + steps + ")]"
}

func searchKeywordListScoreOf(probe, held, byText string) string {
	return fmt.Sprintf(`coalesce(case when (select bool_and(probe_known.idf is not null and (probe_known.idf = 0 or probe_known.avgdl is not null) and probe_known.stamp is not null and probe_known.lexeme <> '`+searchBM25ProbePadding+`') from %[1]s probe_known) then
   (select -coalesce(sum(probe_stat.idf * %[2]s * probe_stat.qf), 0)
      from (with held_row as materialized (%[3]s) select * from held_row) held
     cross join %[1]s probe_stat
     cross join lateral (select held.counts[array_position(held.lexemes, probe_stat.lexeme)] as n offset 0) held_count
     where held_count.n is not null) end, %[4]s)`,
		probe, searchBM25TermWeight("held_count.n", "held.length", "probe_stat.avgdl"), held, byText)
}

func searchKeywordListCounted(text string) string {
	return fmt.Sprintf(`select tally.lexemes, tally.counts, %[2]s as length
      from (%[1]s) whole
     cross join lateral (select array_agg(part.lexeme) as lexemes, array_agg(part.n) as counts, coalesce(sum(part.n), 0)::int as words
                           from (select u.lexeme, coalesce(array_length(u.positions, 1), 1) as n
                                   from unnest(to_tsvector((select search_items_bm25_config()), whole.text)) u) part) tally
     where octet_length(whole.text) <= %[3]d
    union all
    select tally.lexemes, tally.counts, tally.length
      from (%[1]s) whole cross join lateral search_items_bm25_terms_of(whole.text) tally
     where octet_length(whole.text) > %[3]d`, text, searchKeywordListLengthOf("tally.words"), searchKeywordListOneChunk)
}

func searchKeywordListScore() string {
	return searchKeywordListScoreBy(searchBM25ProbeName, searchBM25TextScore(searchBM25Index))
}

func searchKeywordListScoreBy(probe, byText string) string {
	return searchKeywordListScoreOf(probe, `select stored_terms.lexemes || '{}'::text[] as lexemes, stored_terms.counts || '{}'::int[] as counts, stored_terms.length
      from search_items_bm25_terms stored_terms
     where stored_terms.kind = c.kind and stored_terms.id = c.id and stored_terms.stamp = (select probe_stamp.stamp from `+probe+` probe_stamp limit 1)
    union all
    `+searchKeywordListCounted(searchKeywordListItemText)+`
    limit 1`, byText)
}

const (
	searchKeywordListLongText = 65536
	searchKeywordListOwnProbe = "own_probes"
	searchKeywordListNoted    = "exists (select from search_items_unwritten u where u.kind = s.kind and u.id = s.id)"
)

func searchKeywordListOwnProbes(kinds []string) string {
	probes := make([]string, len(kinds))
	for at, kind := range kinds {
		probes[at] = "select " + store.QuoteLiteral(kind) + " as kind, own_probe.* from (\n" + searchBM25ProbeOf(searchBM25KindIndex(kind)) + ") own_probe"
	}
	return searchKeywordListOwnProbe + " as materialized (\n  " + strings.Join(probes, "\n  union all\n  ") + ")"
}

func searchKeywordListOwnProbeOf(kind string) string {
	return "(select own.* from " + searchKeywordListOwnProbe + " own where own.kind = " + kind + ")"
}

func searchKeywordListUnseen(probe string) string {
	return "(select coalesce(0.08 * max(probe_error.avgdl) + 24, 0) / 16777216 from " + probe + " probe_error)"
}

func searchKeywordListOwnTextScore() string {
	return searchBM25TextScoreIn(searchBM25CandidateText, store.QuoteLiteral(searchBM25KindIndex(""))+" || c.kind")
}

var searchKeywordListMiscounted = fmt.Sprintf(`case when octet_length(s.text) >= %[1]d and (select count(*) from %[2]s) = 1
                             then coalesce((select stored_terms.length from search_items_bm25_terms stored_terms where stored_terms.kind = s.kind and stored_terms.id = s.id), %[1]d) >= search_items_bm25_fieldnorm(%[1]d)
                             else false end`, searchKeywordListLongText, searchBM25ProbeName)

type searchKeywordListIndexScan struct {
	index, text, tests string
	rows               int
	unseen             string
	batched            bool
}

func (s searchKeywordListIndexScan) limited() string {
	query := "to_bm25query($1, " + store.QuoteLiteral(s.index) + ")"
	if s.batched {
		query = "(select " + query + ")"
	}
	return fmt.Sprintf(`(select read.*, case when count(*) over () = %[4]d then max(read.index_score) over () end as unread
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length(s.text) as bytes, `+searchKeywordListMiscounted+` as miscounted, `+searchKeywordListNoted+` as noted, bm25_get_current_score() as index_score
           from search_items s
          where %[3]s
          order by %[2]s <@> %[1]s
          limit %[4]d) read)`, query, s.text, s.tests, s.rows)
}

func (s searchKeywordListIndexScan) settled() string {
	apart := fmt.Sprintf("(select coalesce(2 * abs(%s) * (1.3 + 0.9 * sum(probe_word.qf)) * ((sum(probe_word.qf) + 10)::float8 / 4194304 + %s), 0) from %s probe_word)",
		searchBM25TextScoreOf("$1", s.index), s.unseen, searchBM25ProbeName)
	return fmt.Sprintf(`(select read.kind, read.id, read.written_at, read.item, read.name, read.bytes, read.miscounted, read.noted, read.index_score,
        nth_value(case when not (read.miscounted or read.noted) then read.index_score end, %[4]d) over (order by read.miscounted or read.noted, read.index_score rows between unbounded preceding and unbounded following) + %[5]s as unread
   from (select ordered.*, count(*) filter (where not (ordered.miscounted or ordered.noted)) over (order by ordered.index_score range between unbounded preceding and %[5]s preceding) as better
           from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, octet_length(s.text) as bytes, `+searchKeywordListMiscounted+` as miscounted, `+searchKeywordListNoted+` as noted, %[2]s <@> to_bm25query($1, %[1]s) as index_score
                   from search_items s
                  where %[3]s
                  order by %[2]s <@> to_bm25query($1 || '', %[1]s)) ordered) read
  where read.better < %[4]d)`, store.QuoteLiteral(s.index), s.text, s.tests, s.rows, apart)
}

const searchKeywordListUncutText = 131072

var searchKeywordListOneText = []string{"comment", "ask", "message"}

func searchKeywordListHeld(kinds ...string) string {
	held := `s.search @@ ` + searchBM25AnyWord("$1")
	var oneText []string
	for _, kind := range kinds {
		if slices.Contains(searchKeywordListOneText, kind) {
			oneText = append(oneText, store.QuoteLiteral(kind))
		}
	}
	if len(oneText) == 0 {
		return held
	}
	return fmt.Sprintf(`(s.kind in (%s) and octet_length(s.text) < %d or %s)`, strings.Join(oneText, ", "), searchKeywordListUncutText, held)
}

type searchKeywordListSources struct {
	scans         []string
	scored        string
	exact, unseen string
	ofKind        bool
	rows          int
	guesses       bool
	counted       bool
}

func (from searchKeywordListSources) among(row string) string {
	if from.ofKind {
		return "partition by " + row + ".kind "
	}
	return ""
}

func searchKeywordListCandidates(from searchKeywordListSources) string {
	uncounted := ""
	if !from.ofKind && !from.counted {
		uncounted = fmt.Sprintf("w.scanned <= %d or ", searchTotalCap)
	}
	candidates := fmt.Sprintf(`select w.*, case when w.known is null and w.alike > 1 then `+searchKeywordListWords()+` end as words,
                w.unread is not null and (%[8]scoalesce(w.unread * (1 + w.unseen) <= w.cut, true)) as open
           from (select w.*, count(*) over (partition by w.low, w.high) as alike
           from (select c.*, nth_value(c.high, %[4]d) over (%[5]sorder by c.high rows between unbounded preceding and unbounded following) as cut,
                        nth_value(c.low, %[4]d) over (%[5]sorder by c.low rows between unbounded preceding and unbounded following) as inside
                   from (select c.*, c.value * (1 + c.margin) as low, c.value * (1 - c.margin) as high
                           from (select c.*, coalesce(c.known, c.guess) as value,
                                        case when c.known is not null then 0 else c.unseen end as margin,
                                        count(*) filter (where c.from_scan) over (%[5]s) as scanned, max(c.scan_unread) over (%[5]s) as unread
                                   from (select c.*, c.rounding + %[6]s as unseen
                                   from (select c.*, ((select sum(probe_word.qf) from %[7]s probe_word) + 10)::float8 / 4194304 as rounding
                                           from (select c.kind, c.id, c.written_at, c.item, c.name, c.bytes, true as from_scan, c.unread as scan_unread,
                                                        case when not c.noted then c.index_score end as guess,
                                                        case when not c.noted and (c.again or c.miscounted) then %[3]s end as known
                                                   from (select distinct on (e.item) e.*, count(*) over (partition by e.item) > 1 as again
                                                           from (%[1]s) e
                                                          order by e.item, e.index_score desc) c
                                                 union all
                                                 select c.kind, c.id, c.written_at, c.item, c.name, null::int, false, null::float8, null::float8, case when c.many then %[3]s else 0 end
                                                   from (%[2]s) c) c) c) c) c) c) w
          where w.value is not null and (w.cut is null or w.low <= w.cut)) w
         offset 0`,
		strings.Join(from.scans, "\nunion all\n"), from.scored, from.exact, from.rows, from.among("c"), from.unseen, searchBM25ProbeName, uncounted)
	if from.guesses {
		return `(select c.kind, c.id, c.written_at, c.item, c.name, true as body, c.known, c.low, c.high, c.words, c.open, case when row_number() over (` + from.among("c") + `) = 1 then c.scanned end as matched
   from (` + candidates + `) c)`
	}
	return fmt.Sprintf(`(select best.kind, best.id, best.written_at, best.item, best.name, true as body, null::float8 as known, best.low, best.words, best.open, case when best.place = 1 then best.scanned end as matched
   from (select c.*, row_number() over (%sorder by c.score, c.written_at desc, c.id) as place from (%s) c) best
  where best.place <= %d)`, from.among("c"), searchKeywordListSettled(candidates, from.exact, "coalesce(c.high >= c.inside, false) and ", from.ofKind), from.rows)
}

func searchKeywordListWords() string {
	const oneWord = "(select count(*) from " + searchBM25ProbeName + ") = 1"
	counts := func(vector string) string {
		return `(select array_agg(ts_rank('{1,1,1,1}', ` + vector + `, asked.word))
                                                       from unnest((select array_agg(array_to_tsvector(array[probe_word.lexeme])::text::tsquery) from ` + searchBM25ProbeName + ` probe_word)) asked(word))`
	}
	return `(case when w.bytes > search_items_bm25_min_bytes()
                                              then (select array[stored_terms.length::float4] from search_items_bm25_terms stored_terms
                                                     where ` + oneWord + ` and stored_terms.kind = w.kind and stored_terms.id = w.id)
                                              else (select case when held.kind <> 'document' then ` + counts("held.search") + `
                                                                when title.words is not null then ` + counts("held.search") + ` || ` + counts("title.words") + ` end
                                                      from search_items held
                                                     cross join lateral (select case when held.kind = 'document' then to_tsvector('english', ` + store.SearchDocumentHeadIn("held.text", "held.node_id") + `) end as words offset 0) title
                                                     where held.ctid = w.item) end)`
}

func searchKeywordListSettled(rows, exact, only string, ofKind bool) string {
	apart, among := "partition by ", ""
	if ofKind {
		apart, among = "partition by c.kind, ", "partition by c.kind "
	}
	const group = "c.low, c.high, c.words, case when c.words is null then c.kind || c.id end"
	same, beside := "over ("+apart+group+")", "over ("+among+"order by "+group+" groups between "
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

func searchKeywordListCounts(kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path) bool {
	return path == searchBM25Wide && kinds == 0 && !missing.Has(searchBM25CountIndex) && !missing.Has(searchBM25NewestIndex)
}

func searchKeywordListReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchKeywordListDepths, parts searchQueryParts) (read string, names bool) {
	p := searchBM25ReadParams(window)
	viewer := searchParam(p.viewer)
	label := searchBM25Label(projects)
	asksWords := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and `
	anyWord := asksWords + `s.search @@ ` + searchBM25AnyWord("$1")
	filters := searchBM25Filters(projects, kinds, p)
	if !parts.words {
		if missing.Has(searchBM25NewestIndex) {
			return "", false
		}
		read = `select list, kind, id, written_at, false as open, null::bigint as matched
  from (` + searchBM25NewestSQL(kinds, label, filters, searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(viewer))) + `) lists
 ` + searchKeywordListReadOrder
		if kinds == 0 {
			read += "\n limit " + strconv.Itoa(depths.rows)
		}
		return read, false
	}
	everyRow := anyWord + filters + " and not " + searchBM25StatusItem(p)
	readsTitles := searchBM25ReadsTitles(missing)
	ctes := []string{searchBM25Probe(), searchKeywordListLengthSteps(), searchKeywordListUnwritten + ` as materialized (
  select noted.*
    from search_items_unwritten u
   cross join lateral (select s.kind, s.id, s.written_at, s.ctid as item, s.name
                         from search_items s
                        where s.kind = u.kind and s.id = u.id and ` + everyRow + `
                       offset 0) noted)`}
	from := searchKeywordListSources{ofKind: true, rows: depths.kindRows, guesses: path == searchBM25Wide, counted: depths.counted}
	if from.guesses && kinds == 0 {
		from.ofKind, from.rows = false, depths.rows
		scan := searchKeywordListIndexScan{index: searchBM25Index, text: "(s.text || '')", rows: depths.scan, batched: depths.batched, unseen: searchKeywordListUnseen(searchBM25ProbeName),
			tests: asksWords + searchKeywordListHeld(SearchIndexedKinds[:]...) + filters + " and not " + searchBM25StatusItem(p)}
		from.scans = []string{scan.limited()}
		if depths.again {
			from.scans = []string{scan.settled()}
		}
	}
	var complete searchKeywordListComplete
	conditions := searchReadsConditionRows(parts, path, missing)
	if conditions {
		complete.gates = append(complete.gates, searchKeywordListGate{"condition", searchConditionRowsListed("held.kind", depths.looked)})
		after := p.viewer
		if readsTitles && kinds&searchNamedKinds != searchNamedKinds {
			after++
		}
		ctes = append(ctes, searchConditionRowsCTE(after))
	}
	author := searchParam(p.author)
	if path == searchBM25Author {
		complete.gates = append(complete.gates, searchKeywordListGate{"author", author + " <> '' and held.matches <= " + strconv.Itoa(SearchKeywordListMatches)})
	}
	nameQuery := searchBM25NameQuery(p)
	few, ranked := searchBM25TitleTests(nameQuery)
	if depths.titles > 0 {
		few, ranked = searchBM25TitleTestsOf(nameQuery, searchKeywordListTitlesHeld, depths.titles)
	}
	var ownKinds, named, titles []string
	for at, kind := range SearchIndexedKinds {
		if kinds&(1<<at) != 0 {
			continue
		}
		kindFilters := searchBM25FiltersOf(projects, p, "s.search", kind)
		if from.ofKind {
			if kind == "comment" {
				kindFilters += " and not " + searchBM25StatusComment(viewer)
			}
			index, own := searchKeywordListKindIndex(kind, path, missing)
			text, kindTest, unseen := "(s.text || '')", "(s.kind = "+store.QuoteLiteral(kind)+") is true", searchKeywordListUnseen(searchBM25ProbeName)
			if own {
				text, kindTest, unseen = "s.text", "s.kind = "+store.QuoteLiteral(kind), searchKeywordListUnseen(searchKeywordListOwnProbeOf(store.QuoteLiteral(kind)))
				ownKinds = append(ownKinds, kind)
			}
			tests := asksWords + searchKeywordListHeld(kind) + kindFilters
			if conditions {
				ctes, tests = append(ctes, searchConditionRowsMatches(kind, depths.looked)), searchConditionRowsTests(kind, tests)
			}
			if path == searchBM25Author {
				ctes = append(ctes, searchBM25AuthorMatches(kind, anyWord, kindFilters, author, searchParam(p.must), SearchKeywordListMatches+1))
			}
			complete.kinds = append(complete.kinds, kind)
			scan := searchKeywordListIndexScan{index: index, text: text, tests: kindTest + " and " + tests, rows: depths.kindScan, unseen: unseen}
			from.scans = append(from.scans, complete.unanswered(kind, scan.settled()))
		}
		if readsTitles && searchBM25Named(kind) {
			named = append(named, kind)
			if depths.titles > 0 {
				titles = append(titles, searchKeywordListRankedTitles(kind, label, kindFilters, nameQuery, ranked))
			} else {
				titles = append(titles, searchBM25RankedTitleScan(kind, label, kindFilters, nameQuery, ranked))
			}
		}
	}
	if filters := searchBM25FiltersOf(projects, p, "s.search", named...); len(named) > 0 && depths.titles > 0 {
		ctes = append(ctes, searchKeywordListTitleNames(nameQuery, depths.titles))
		titles = append(titles, searchKeywordListListedTitles(named, label, filters, nameQuery, few))
	} else if len(named) > 0 {
		titles = append(titles, searchBM25FewTitlesScan(named, label, filters, nameQuery, few))
	}
	if len(from.scans) == 0 {
		return "", false
	}
	if len(complete.gates) > 0 {
		ctes = append(ctes, complete.answered())
	}
	from.scored = complete.scored(from.rows)
	if len(ownKinds) > 0 {
		ctes = append(ctes, searchKeywordListOwnProbes(ownKinds))
	}
	from.exact, from.unseen = searchKeywordListExact(ownKinds)
	among, rows := "", depths.rows
	if kinds != 0 {
		among, rows = "partition by r.kind ", depths.kindRows
	}
	counts, projected, projectedCount := searchKeywordListCounts(kinds, missing, path) && !depths.counted, "", ""
	if kinds&(1<<searchCommentKind) == 0 {
		projected = "status_comments"
		limit := rows
		if counts {
			limit = searchTotalCap + 1
		}
		projectedCount = " + (select count(*) from " + projected + ")"
		ctes = append(ctes, projected+" as materialized "+searchBM25RankProjectedComments(projects, p, searchKeywordListScoreOf(searchBM25ProbeName, searchKeywordListCounted("select normalized.text"), searchBM25TextScoreOf("normalized.text", searchBM25Index)), limit, searchBM25FiltersOf(projects, p, "", "comment")))
	}
	matched := "null::bigint"
	if counts {
		matched = fmt.Sprintf("least(coalesce(max(matched) over (), 0)%s, %d)::bigint", projectedCount, searchTotalCap+1)
	}
	return "with " + strings.Join(ctes, ",\n     ") + `
select list, kind, id, written_at, open, ` + matched + ` as matched
  from (` + searchKeywordListRanked(searchKeywordListBest(searchKeywordListCandidates(from), projected, among, rows, depths.kindRows, from.guesses), titles, nameQuery, from.guesses) + `) lists
 ` + searchKeywordListReadOrder, len(named) > 0
}

type searchKeywordListGate struct{ source, holds string }

type searchKeywordListComplete struct {
	gates []searchKeywordListGate
	kinds []string
}

func (c searchKeywordListComplete) answered() string {
	var held, gates []string
	for _, gate := range c.gates {
		gates = append(gates, "(held.source <> "+store.QuoteLiteral(gate.source)+" or "+gate.holds+")")
		for _, kind := range c.kinds {
			held = append(held, fmt.Sprintf("select %s as kind, %s as source, (select count(*) from %s_%s) as matches", store.QuoteLiteral(kind), store.QuoteLiteral(gate.source), gate.source, kind))
		}
	}
	return fmt.Sprintf(`%s as materialized (
  select distinct on (held.kind) held.kind, held.source, held.matches
    from (%s) held
   where %s
   order by held.kind, held.source)`, searchKeywordListAnswered, strings.Join(held, "\n          union all "), strings.Join(gates, "\n     and "))
}

func (c searchKeywordListComplete) unanswered(kind, scan string) string {
	if len(c.gates) == 0 {
		return "(" + scan + ")"
	}
	return fmt.Sprintf(`(select ordered.* from (%s) ordered
  where (select count(*) from %s held where held.kind = %s) = 0)`, scan, searchKeywordListAnswered, store.QuoteLiteral(kind))
}

func (c searchKeywordListComplete) scored(rows int) string {
	const noted = "select noted.*, true as many from " + searchKeywordListUnwritten + " noted"
	if len(c.gates) == 0 {
		return noted
	}
	var matches []string
	for _, gate := range c.gates {
		for _, kind := range c.kinds {
			matches = append(matches, fmt.Sprintf(`select c.kind, c.id, c.written_at, c.item, c.name from %[1]s_%[2]s c
  where (select count(*) from %[3]s held where held.kind = %[4]s and held.source = %[5]s) = 1`, gate.source, kind, searchKeywordListAnswered, store.QuoteLiteral(kind), store.QuoteLiteral(gate.source)))
		}
	}
	return fmt.Sprintf(`%s where noted.kind <> all (array(select held.kind from %s held))
union all
select c.*, count(*) over (partition by c.kind) > %d as many from (%s) c`, noted, searchKeywordListAnswered, rows, strings.Join(matches, "\nunion all\n"))
}

func searchKeywordListExact(ownKinds []string) (exact, unseen string) {
	exact, unseen = searchKeywordListScore(), searchKeywordListUnseen(searchBM25ProbeName)
	if len(ownKinds) == 0 {
		return exact, unseen
	}
	probe := searchKeywordListOwnProbeOf("c.kind")
	own, ownUnseen := searchKeywordListScoreBy(probe, searchKeywordListOwnTextScore()), searchKeywordListUnseen(probe)
	if len(ownKinds) == len(SearchIndexedKinds) {
		return own, ownUnseen
	}
	isOwn := "c.kind in (" + store.QuoteLiterals(ownKinds) + ")"
	return "case when " + isOwn + " then " + own + " else " + exact + " end", "case when " + isOwn + " then " + ownUnseen + " else " + unseen + " end"
}

func searchKeywordListBest(candidates, projected, among string, rows, kindRows int, guesses bool) string {
	rough := ""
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
		candidates, rough = searchKeywordListSettled(candidates, searchKeywordListScore(), "", false), ", listed.rough"
	} else {
		candidates = searchKeywordListScored(candidates)
	}
	first, kept := "", ""
	if projected != "" && among == "" && !guesses {
		candidates = "select k.*, row_number() over (partition by k.kind order by k.score, k.written_at desc, k.id) as of_kind\n           from (" + candidates + ") k"
		first, kept = fmt.Sprintf("r.of_kind > %d, ", kindRows), fmt.Sprintf(" and listed.of_kind <= %d", kindRows)
	}
	return fmt.Sprintf(`(select listed.kind, listed.id, listed.written_at, listed.item, listed.name, listed.body, listed.score, listed.any_open as open, listed.all_matched as matched%[4]s
   from (select r.*, bool_or(r.open) over () as any_open, sum(r.matched) over () as all_matched,
                row_number() over (%[2]sorder by %[5]sr.score, r.written_at desc, r.id) as place
           from (%[1]s) r) listed
  where listed.place <= %[3]d%[6]s)`, candidates, among, rows, rough, first, kept)
}

func searchKeywordListRanked(best string, titles []string, titleName string, guesses bool) string {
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
			store.QuoteLiteral(searchListTitle), titleName, store.QuoteLiteral(searchBM25NameIndex), score)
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

const searchKeywordListRowsKept = `select coalesce(sum(items), 0) >= $2, coalesce(bool_or(listed), false)
  from search_word_projects where project_key = any($1::text[])`

const searchKeywordListRowsReached = `select count(*) >= $2
  from (select from search_items s where s.project_key = any($1::text[]) limit $2) counted`

func (p SearchParameters) keywordListPath(ctx context.Context, tx pgx.Tx, projects []string, deadline time.Time) (searchBM25Path, error) {
	limit := cmp.Or(p.wideRows, SearchKeywordListWideRows)
	var wide, recounted bool
	if err := tx.QueryRow(ctx, searchKeywordListRowsKept, projects, limit).Scan(&wide, &recounted); err != nil {
		return 0, fmt.Errorf("read the number of search_items rows of the search's projects: %w", err)
	}
	if err := setSearchRemainingBound(ctx, tx, p, deadline, 0); err != nil {
		return 0, err
	}
	if recounted {
		if err := tx.QueryRow(ctx, searchKeywordListRowsReached, projects, limit).Scan(&wide); err != nil {
			return 0, fmt.Errorf("count the search_items rows of the search's projects: %w", err)
		}
		if err := setSearchRemainingBound(ctx, tx, p, deadline, 0); err != nil {
			return 0, err
		}
	}
	if wide {
		return searchBM25Wide, nil
	}
	return searchBM25Narrow, nil
}

func searchTotalFilledSQL(projects searchProjectScope, seesEveryRow bool) string {
	const viewer = "$3"
	readable := func(column string) string {
		return projects.of(column) + " and " + access.ProjectClause(column, viewer)
	}
	unsure := `select from search_items_queue
            union all
           select from artifact_deletions removed where removed.deleted_at is not null`
	hidden, sure, held := "", "", "held.items"
	if !seesEveryRow {
		unsure = `select from (select waiting.kind, waiting.item_id as id from search_items_queue waiting
                           union all
                          select 'document', removed.artifact_id::text from artifact_deletions removed where removed.deleted_at is not null) named
             join search_items s on s.kind = named.kind and s.id = named.id
            where ` + readable("s.project_key")
		hidden = fmt.Sprintf(`,
     hidden as materialized (select s.search from public.comments c join search_items s on s.kind = 'comment' and s.id = c.id::text
                              where `+refs.ViewerHidesProjectsSQL(viewer)+` and `+refs.StatusCommentAuthorSQL("c.author")+`
                                and `+readable("s.project_key")+` limit %d + 1)`, searchKeywordListUnsure)
		sure = fmt.Sprintf(" and (select count(*) <= %d from hidden)", searchKeywordListUnsure)
		held = "held.items - (select count(*) from hidden where hidden.search @@ quote_literal(held.word)::tsquery)"
	}
	return fmt.Sprintf(`with unsure as materialized (select count(*) as rows from (`+unsure+` limit %[1]d + 1) read),
     removed as materialized (select coalesce(sum(change.removed), 0) as rows from search_word_changes change where `+readable("change.project_key")+`)`+hidden+`
select coalesce(max(`+held+`), 0) > %[2]d + (select unsure.rows from unsure) + (select removed.rows from removed)
       and (select unsure.rows <= %[1]d from unsure)`+sure+`
  from (select kept.word, sum(kept.items) as items
          from search_word_counts kept
         where kept.word = any(tsvector_to_array(to_tsvector('english', $1)))
           and `+readable("kept.project_key")+`
         group by kept.word) held`, searchKeywordListUnsure, searchTotalCap)
}

var searchTotalFilled = func() (statements [searchSeveralProjects + 1][2]string) {
	for projects := range statements {
		statements[projects] = [2]string{searchTotalFilledSQL(searchProjectScope(projects), false), searchTotalFilledSQL(searchProjectScope(projects), true)}
	}
	return statements
}()

func (p SearchParameters) keywordListCounted(ctx context.Context, tx pgx.Tx, engine searchEngine, path searchBM25Path, until time.Time) (filled bool, err error) {
	if p.lists != searchOneKeywordList || engine.parts() != searchWordsAlone || !searchKeywordListCounts(p.Kinds.candidateKinds(), p.missingIndexes, path) {
		return false, nil
	}
	statements := searchTotalFilled[p.projectScope()]
	read := statements[0]
	if access.SeesEveryRow(p.Viewer) {
		read = statements[1]
	}
	if err := tx.QueryRow(ctx, read, engine.ranked, p.projectArgument(), access.VisibilityArgument(p.Viewer)).Scan(&filled); err != nil {
		return false, fmt.Errorf("read whether a word of the search fills its total: %w", err)
	}
	return filled, setSearchRemainingBound(ctx, tx, p, until, 0)
}

type searchKeywordLists uint8

const (
	searchKindLists searchKeywordLists = iota
	searchKindListsByOwnRows
	searchOneKeywordList
)

func (s *Server) searchKeywordLists(ctx context.Context, read store.SearchRead) searchKeywordLists {
	switch {
	case !s.Deps.SearchOneKeywordList || read.Builtin || read.Missing.Has(searchBM25Index):
		return searchKindLists
	case !s.searchKeywordListReady(ctx):
		return searchKindListsByOwnRows
	}
	return searchOneKeywordList
}

func (s *Server) searchReaderIn(ctx context.Context, tx pgx.Tx, parameters SearchParameters) (context.Context, SearchParameters, error) {
	ctx, viewer, err := SnapshotViewerOf(ctx, tx)
	if err != nil {
		return ctx, parameters, err
	}
	parameters.Viewer = viewer
	if parameters.everyProjectOfARestrictedMember() && !s.Deps.SearchOneListRestricted {
		parameters.lists = searchKindLists
	}
	return ctx, parameters, nil
}

const searchKeywordListReadyFailedLine = "dispatch search: read whether the BM25 count fill is finished and search_items_unwritten exists; until a read answers, a search makes a keyword list for each kind"

func (s *Server) searchKeywordListReady(ctx context.Context) bool {
	return s.KeywordListReady.state(asof.WithoutCut(ctx), s.Clock(), s.Deps.Store.KeywordListReady, searchKeywordListReadyFailedLine) == fillDone
}

func (p SearchParameters) readPathName(path searchBM25Path) string {
	switch {
	case p.builtin:
		return searchBuiltinPath
	case p.lists == searchOneKeywordList:
		return searchKeywordListPathPrefix + path.String()
	}
	return path.String()
}

func (p SearchParameters) keywordListFirstBatch() string {
	switch withoutComments := p.Kinds.candidateKinds()&(1<<searchCommentKind) != 0; {
	case p.lists != searchOneKeywordList:
		return ""
	case p.filtered() && withoutComments:
		return searchKeywordListLargeFirstBatch
	case p.filtered() || withoutComments:
		return searchKeywordListFirstBatch
	}
	return ""
}

func keywordListArguments(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, path searchBM25Path, names bool, authored *int64, until time.Time) (arguments []any, matched *int64, err error) {
	arguments = searchBM25ReadArguments(parameters, engine, names)
	if !searchReadsConditionRows(engine.parts(), path, parameters.missingIndexes) {
		return arguments, authored, nil
	}
	found, err := parameters.conditionRows(ctx, tx, engine, path, authored, until)
	return append(arguments, found.kinds, found.items), cmp.Or(authored, found.matched), err
}

func readKeywordList(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, path searchBM25Path, statement string, names bool, until time.Time) (searchBM25Read, error) {
	arguments, matched, err := keywordListArguments(ctx, tx, parameters, read.engine, path, names, read.matched, until)
	if err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.matched = matched
	depths := searchKeywordListProductionDepths
	counts := searchKeywordListCounts(parameters.Kinds.candidateKinds(), parameters.missingIndexes, path)
	counted, err := parameters.keywordListCounted(ctx, tx, read.engine, path, until)
	if err != nil {
		return searchBM25Read{path: read.path}, err
	}
	if counted {
		depths = searchKeywordListCountedDepths
		depths.batched = parameters.countedBatch
		read.matched = new(int64(searchTotalCap + 1))
		statement, _ = parameters.keywordListRead(path, depths, read.engine.parts())
	}
	batch := 0
	if wanted := parameters.keywordListBatchRows(path, read.engine, depths); wanted > 0 {
		if batch, err = parameters.keywordListBatch(ctx, tx, read.engine, wanted, until); err != nil {
			return searchBM25Read{path: read.path}, err
		}
	}
	for {
		if batch > 0 {
			if _, err := tx.Exec(ctx, searchKeywordListBatchOf(batch)); err != nil {
				return searchBM25Read{path: read.path}, err
			}
			batch *= searchKeywordListDeeper
		}
		rows, err := tx.Query(ctx, statement, arguments...)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		answered, open, err := scanKeywordList(rows, read.engine)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		answered.path = read.path
		switch {
		case read.matched != nil:
			answered.matched = read.matched
		case counts && len(answered.ids) == 0:
			answered.matched = new(int64)
		}
		if !open {
			return answered, nil
		}
		if err := setSearchRemainingBound(ctx, tx, parameters, until, 0); err != nil {
			return searchBM25Read{path: read.path}, err
		}
		depths = depths.deeper()
		statement, _ = parameters.keywordListRead(path, depths, read.engine.parts())
	}
}

func scanKeywordList(rows pgx.Rows, engine searchEngine) (read searchBM25Read, open bool, err error) {
	defer rows.Close()
	read = searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		var deeper bool
		if err := rows.Scan(&list, &kind, &id, &written, &deeper, &read.matched); err != nil {
			return searchBM25Read{}, false, err
		}
		open = open || deeper
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, false, err
	}
	return read, open, nil
}

func (p SearchParameters) keywordListRead(path searchBM25Path, depths searchKeywordListDepths, parts searchQueryParts) (read string, names bool) {
	window := searchSince
	if p.Until != nil {
		window = searchUntil
	}
	depths.looked, depths.titles = cmp.Or(p.lookedRows, depths.looked), p.listedTitles
	return searchKeywordListReadSQL(p.projectScope(), window, p.Kinds.candidateKinds(), p.missingIndexes, path, depths, parts)
}

func searchPageCut(lists searchKeywordLists) string {
	if lists == searchOneKeywordList {
		return "pos <= $7 or list = " + store.QuoteLiteral(searchListKeyword)
	}
	return "pos <= $7"
}
