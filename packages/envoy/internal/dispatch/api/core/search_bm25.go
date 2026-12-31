package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	searchBM25Index       = "search_items_bm25"
	searchBM25NameIndex   = "search_items_name_bm25"
	searchBM25CountIndex  = "search_items_search"
	searchBM25NewestIndex = "search_items_kind_written_at"
)

func searchBM25KindIndex(kind string) string     { return "search_items_bm25_" + kind }
func searchBM25KindNameIndex(kind string) string { return "search_items_name_bm25_" + kind }

func searchBM25Named(kind string) bool { return kind == "issue" || kind == "document" }

const (
	searchListKeyword = "keyword"
	searchListTitle   = "title"
)

const searchTotalCap = contracts.SearchTotalCap

type searchBM25Params struct {
	words, must, status, author, since, until, seen, viewer, top, addIssue, count, vectors int
	rerank                                                                                 bool
	lists                                                                                  searchKeywordLists
}

func searchBM25ParamsFor(base, seen int, window searchWindow) searchBM25Params {
	p := searchBM25Params{status: base + 1, author: base + 2, since: base + 3, seen: seen, viewer: seen + 1, words: seen + 4, must: seen + 5, top: seen + 6, addIssue: seen + 10, count: seen + 11}
	if window == searchUntil {
		p.until = base + 4
	}
	return p
}

func (p searchBM25Params) withVectors(missing store.SearchIndexSet) searchBM25Params {
	p.vectors = p.count + 1
	if missing.Has(searchBM25CountIndex) {
		p.vectors = p.count
	}
	return p
}

func searchBM25ReadParams(window searchWindow) searchBM25Params {
	p := searchBM25Params{words: 1, must: 3, status: 4, author: 5, since: 6, seen: 7}
	if window == searchUntil {
		p.until, p.seen = 7, 8
	}
	p.viewer = p.seen + 1
	return p
}

func searchBM25Filters(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	return searchBM25FiltersOn(projects, kinds, p, "s.search")
}

func searchBM25FiltersOn(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, vector string) string {
	return searchBM25FiltersBy(searchBM25OwnerFilter(projects, searchParam(p.viewer))+searchBM25KindFilter(kinds), p, vector)
}

func searchBM25FiltersOf(projects searchProjectScope, p searchBM25Params, vector string, kinds ...string) string {
	return searchBM25FiltersBy(searchBM25OwnerFilterOf(projects, searchParam(p.viewer), kinds...), p, vector)
}

func searchBM25FiltersBy(owner string, p searchBM25Params, vector string) string {
	written := `case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end`
	filter := `
     and ` + owner + `
     and ($` + strconv.Itoa(p.status) + ` = '' or exists (select from issues i where i.key = s.issue_key and i.status = $` + strconv.Itoa(p.status) + `))
     and ` + searchBM25AuthorFilter(p) + `
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	if vector != "" {
		filter += "\n     and " + searchBM25Condition(p, vector)
	}
	return filter + "\n     and " + refs.VisibleEnd(SearchRowKinds, "s.node_kind", "s.node_id", true, searchParam(p.seen))
}

func searchBM25Condition(p searchBM25Params, vector string) string {
	must := searchParam(p.must)
	return "(" + must + " = '' or " + vector + " @@ " + must + "::tsquery)"
}

func searchBM25OwnerFilter(projects searchProjectScope, viewer string) string {
	return searchBM25OwnerFilterOf(projects, viewer, SearchIndexedKinds[:]...)
}

func searchBM25OwnerFilterOf(projects searchProjectScope, viewer string, kinds ...string) string {
	var filter strings.Builder
	filter.WriteString("(case s.kind")
	for _, kind := range kinds {
		filter.WriteString("\n\t  when " + store.QuoteLiteral(kind) + " then " + searchBM25OwnerTest(projects, viewer, kind))
	}
	return filter.String() + "\n\t  else false end)"
}

func searchBM25OwnerTest(projects searchProjectScope, viewer, kind string) string {
	switch kind {
	case "issue":
		return `exists (select from issues i where i.key = s.id and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)`
	case "document":
		return `exists (select from artifacts a
	    join projects p on p.key = a.project_key
	    where a.id = ` + store.CastableUUID("s.id") + `
	      and (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ` + projects.ofReadableBy("a.project_key", viewer) + ` offset 0)`
	case "comment":
		return `exists (select from comments c
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.id = ` + store.CastableUUID("s.id") + ` and c.deleted_at is null and ` + projects.ofOwnedReadableBy("coalesce(i.project_key, a.project_key)", "a.session_id", viewer) + ` offset 0)`
	case "ask":
		return `exists (select from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
	    left join issues i on i.key = k.issue_key
	    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	    where k.id = ` + store.CastableUUID("s.id") + ` and ` + projects.ofOwnedReadableBy("coalesce(i.project_key, a.project_key)", "a.session_id", viewer) + ` offset 0)`
	case "message":
		return `exists (select from messages m join issues i on i.key = m.issue_key
	    where m.id = ` + store.CastableUUID("s.id") + ` and m.deleted_at is null and ` + projects.ofReadableBy("i.project_key", viewer) + ` offset 0)`
	}
	return "false"
}

func searchBM25KindFilter(kinds SearchKinds) string {
	if kinds == 0 {
		return ""
	}
	var asked []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) == 0 {
			asked = append(asked, store.QuoteLiteral(kind))
		}
	}
	if len(asked) == 0 {
		return "\n     and false"
	}
	return "\n     and s.kind in (" + strings.Join(asked, ", ") + ")"
}

func searchBM25NameQuery(p searchBM25Params) string { return "$" + strconv.Itoa(p.viewer+1) }

func searchBM25DocumentNameQuery(p searchBM25Params) string { return "$" + strconv.Itoa(p.viewer+2) }

func searchBM25TitleName(p searchBM25Params, kind string) string {
	if kind == "document" {
		return searchBM25DocumentNameQuery(p)
	}
	return searchBM25NameQuery(p)
}

const searchBM25NameGap = `''' '':100'::tsvector`

func searchBM25DocumentVector() string {
	return `(select case when ` + searchNameFits("w.search", "n.name") + ` then n.name || w.search else w.search end
        from (select setweight(s.search, 'D', '{}'::text[]) as search offset 0) w,
             (select to_tsvector('english', a.name)
                     || coalesce(` + searchBM25NameGap + ` || to_tsvector('english', nullif(regexp_replace(a.name, '\.(md|markdown)$', '', 'i'), a.name)), '')
                     || ` + searchBM25NameGap + ` as name
                from artifacts a where a.id = ` + store.CastableUUID("s.id") + `) n)`
}

func searchBM25ConditionAfter(scan, condition string) string {
	return `(select t.kind, t.id, t.written_at, t.item, t.name, t.body, t.score
   from ` + scan + ` t
   join search_items s on s.ctid = t.item
  where ` + condition + `)`
}

func searchBM25ReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet, path searchBM25Path, depths searchBM25Depths) (read string, names bool) {
	titles := searchBM25ReadsTitles(missing)
	p := searchBM25ReadParams(window)
	viewer := searchParam(p.viewer)
	rawComment := " and not " + searchBM25StatusComment(viewer)
	filters, unkinded := searchBM25Filters(projects, kinds, p), searchBM25Filters(projects, 0, p)
	label := searchBM25Label(projects)
	anyWord := label + ` and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	allKindMissing := missing.Has(searchBM25Index)
	var scans, named, scored, conditions, ctes []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		bodyFilters, conditionFilters := filters, unkinded
		if kind == "comment" {
			bodyFilters += rawComment
			conditionFilters += rawComment
		}
		if body, ok := searchBM25BodyScan(kind, anyWord, bodyFilters, path, missing, depths.rescore); ok {
			scored = append(scored, kind)
			if searchBM25ReadsKindIndex(path, missing) && !missing.Has(searchBM25CountIndex) {
				var condition string
				condition, body = searchBM25ConditionFirst(kind, anyWord, conditionFilters, searchParam(p.must), body, depths)
				conditions = append(conditions, condition)
			}
			if path == searchBM25Author {
				var authored string
				authored, body = searchBM25AuthorFirst(kind, anyWord, conditionFilters, searchParam(p.author), searchParam(p.must), body, depths.cutoff)
				ctes = append(ctes, authored)
			}
			scans = append(scans, body)
		}
		if titles && searchBM25Named(kind) {
			named = append(named, kind)
		}
	}
	for _, kind := range named {
		scans = append(scans, searchBM25TitleScans(kind, label, p,
			func(vector string) string { return searchBM25FiltersOn(projects, kinds, p, vector) },
			func(vector string) string { return searchBM25FiltersOn(projects, 0, p, vector) })...)
	}
	var lists []string
	if len(scans) > 0 {
		score := "coalesce(c.score, " + searchBM25TermsScore("c.kind", "c.id") + ", " + searchBM25TextScore(searchBM25Index) + ")"
		if allKindMissing {
			score = "coalesce(c.score, " + searchBM25KindScore(scored) + ")"
		} else {
			ctes = append(ctes, searchBM25Probe())
		}
		title := ""
		if titles {
			title = fmt.Sprintf(`
                             union all
                             select %[1]s, bm25_text_bm25query_score(c.name, to_bm25query(%[2]s, %[3]s)), cs.score
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[2]s)`,
				store.QuoteLiteral(searchListTitle), searchBM25TitleNameOfRow(p), store.QuoteLiteral(searchBM25NameIndex))
		}
		lists = append(lists, fmt.Sprintf(`select v.list, c.kind, c.id, c.written_at, v.first, v.second
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item, min(score) as score
                  from (%[1]s) candidates
                 group by kind, id) c
         cross join lateral (select %[2]s as score offset 0) cs
         cross join lateral (select %[3]s as list, cs.score as first, null::float8 as second
                              where c.body%[4]s) v`,
			strings.Join(scans, "\nunion all\n"), score, store.QuoteLiteral(searchListKeyword), title))
	}
	if kinds&(1<<searchCommentKind) == 0 {
		index := searchBM25Index
		if allKindMissing {
			index = searchBM25KindIndex("comment")
		}
		if !missing.Has(index) {
			lists = append(lists, searchBM25RankProjectedComments(projects, p, searchBM25TextScoreOf("normalized.text", index), contracts.SearchKindDepth, searchBM25FiltersOn(projects, 0, p, "")))
		}
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, label, filters,
			searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(viewer))))
	}
	if len(lists) == 0 {
		return "", false
	}
	if len(conditions) > 0 {
		ctes = append(append(ctes, searchBM25ConditionCandidates(searchParam(p.must), depths.candidates)), conditions...)
	}
	with := ""
	if len(ctes) > 0 {
		with = "with " + strings.Join(ctes, ",\n     ") + "\n"
	}
	return with + `select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + searchBM25ReadOrder, titles && len(scans) > 0
}

const searchBM25ReadOrder = "order by list, first, second, written_at desc, kind, id"

func searchBM25Label(projects searchProjectScope) string {
	return "(" + projects.of("s.project_key") + ") is true"
}

func searchBM25ReadsTitles(missing store.SearchIndexSet) bool {
	return !missing.Has(searchBM25NameIndex) && !missing.Has(searchBM25KindNameIndex("issue")) && !missing.Has(searchBM25KindNameIndex("document"))
}

type searchBM25Path int

const (
	searchBM25Wide searchBM25Path = iota
	searchBM25Narrow
	searchBM25Author
	searchBM25Paths
)

func (p searchBM25Path) String() string {
	switch p {
	case searchBM25Wide:
		return "wide"
	case searchBM25Narrow:
		return "narrow"
	case searchBM25Author:
		return "author"
	}
	return ""
}

const searchBM25WideShare = 0.08

const searchBM25ProjectShares = `select coalesce(sum(m.frequency), 0)::float8
  from pg_class c
  join pg_namespace n on n.oid = c.relnamespace
  join pg_stats s on s.schemaname = n.nspname and s.tablename = c.relname and s.attname = 'project_key'
 cross join lateral unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(project, frequency)
 where c.oid = 'search_items'::regclass
   and m.project = any($1::text[])`

const SearchBM25RescoreDepth = 20

const searchBM25ConditionCutoff = contracts.SearchKindDepth

const searchBM25ConditionCandidateLimit = 100000

type searchBM25Depths struct {
	rescore, cutoff, candidates int
}

var searchBM25ProductionDepths = searchBM25Depths{
	rescore:    SearchBM25RescoreDepth,
	cutoff:     searchBM25ConditionCutoff,
	candidates: searchBM25ConditionCandidateLimit,
}

func searchBM25BodyScan(kind, anyWord, filters string, path searchBM25Path, missing store.SearchIndexSet, rescore int) (string, bool) {
	quoted := store.QuoteLiteral(kind)
	scan := func(index, ordered, columns, kindTest string) string {
		return fmt.Sprintf(`select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, %[6]s
   from search_items s
  where %[1]s and %[2]s%[3]s
  order by %[5]s <@> to_bm25query($1, %[4]s)
  limit %[7]d`, kindTest, anyWord, filters, store.QuoteLiteral(index), ordered, columns, contracts.SearchKindDepth)
	}
	if !searchBM25ReadsKindIndex(path, missing) {
		return searchBM25RescoredScan(scan(searchBM25Index, "(s.text || '')", "bm25_get_current_score() as score, s.text",
			"(s.kind = "+quoted+") is true"), rescore), true
	}
	index := searchBM25KindIndex(kind)
	if missing.Has(index) {
		return "", false
	}
	score := "null::float8"
	if missing.Has(searchBM25Index) {
		score = "bm25_get_current_score()"
	}
	return "(" + scan(index, "s.text", score+" as score", "s.kind = "+quoted) + ")", true
}

func searchBM25ReadsKindIndex(path searchBM25Path, missing store.SearchIndexSet) bool {
	return path != searchBM25Wide || missing.Has(searchBM25Index)
}

func searchBM25ConditionFirst(kind, anyWord, filters, must, ordered string, depths searchBM25Depths) (condition, scan string) {
	return searchBM25ConditionMatches(kind, anyWord, filters, must, depths.candidates, strconv.Itoa(depths.cutoff+1)),
		searchBM25MatchesOrScan("condition_"+kind, searchBM25ConditionGate(must, depths.candidates), ordered, depths.cutoff)
}

func searchBM25ConditionMatches(kind, anyWord, filters, must string, candidates int, limit string) string {
	return searchBM25Matching("condition_"+kind, searchBM25ConditionGate(must, candidates)+"\n     and "+searchBM25CandidatesOf(kind), kind, anyWord, filters, limit)
}

func searchBM25Matching(name, chosen, kind, anyWord, filters, limit string) string {
	return fmt.Sprintf(`%[1]s as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where %[2]s
     and (s.kind = %[3]s) is true and %[4]s%[5]s
   limit %[6]s)`, name, chosen, store.QuoteLiteral(kind), anyWord, filters, limit)
}

func searchBM25MatchesOrScan(name, gate, ordered string, cutoff int) string {
	answered := fmt.Sprintf(`%[1]s and (select count(*) from %[2]s) <= %[3]d`, gate, name, cutoff)
	return fmt.Sprintf(`(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from %[1]s matched
  where %[2]s)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from %[3]s ordered
  where not (%[2]s))`, name, answered, ordered)
}

const searchBM25ConditionCandidatesName = "condition_candidates"

func searchBM25ConditionCandidates(must string, limit int) string {
	return fmt.Sprintf(`%[1]s as materialized (
  select w.kind, w.item from public.%[2]s(%[4]s, %[5]d, %[6]s) w
   where %[3]s)`, searchBM25ConditionCandidatesName, searchConditionWordsFunction, searchBM25ConditionBounded(must),
		searchBM25ConditionWordsQuery(must), limit+1, searchConditionWordsBudgetLiteral)
}

const searchConditionWordsBudget = 500 * time.Millisecond

var searchConditionWordsBudgetLiteral = fmt.Sprintf(`'%d milliseconds'::interval`, searchConditionWordsBudget.Milliseconds())

const searchConditionWordsFunction = "search_condition_words"

func searchBM25ConditionWordsQuery(must string) string {
	return searchBM25ConditionPositive(must) + `::tsquery`
}

func searchBM25ConditionPositive(must string) string {
	return `querytree(regexp_replace(` + must + `, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery)`
}

func searchBM25CandidatesOf(kind string) string {
	return `s.ctid = any(array(select c.item from ` + searchBM25ConditionCandidatesName + ` c where c.kind = ` +
		store.QuoteLiteral(kind) + `))`
}

func searchBM25ConditionGate(must string, limit int) string {
	return fmt.Sprintf(`%[1]s and (select count(*) <= %[3]d and count(*) = count(c.kind) from %[2]s c)`,
		searchBM25ConditionBounded(must), searchBM25ConditionCandidatesName, limit)
}

func searchBM25ConditionBounded(must string) string {
	return fmt.Sprintf(`%[1]s <> '' and %[2]s <> 'T'`, must, searchBM25ConditionPositive(must))
}

func searchBM25RescoredScan(scan string, depth int) string {
	return fmt.Sprintf(`(select c.kind, c.id, c.written_at, c.item, c.name, c.body, c.score
   from (select b.kind, b.id, b.written_at, b.item, b.name, b.body,
                case when row_number() over (order by b.score, b.written_at desc, b.id) <= %[2]d
                     then coalesce(%[3]s, %[4]s) else b.score end as score
           from (%[1]s) b) c
  order by c.score, c.written_at desc, c.id
  limit %[5]d)`, scan, depth, searchBM25TermsScore("b.kind", "b.id"), searchBM25TextScoreOf("b.text", searchBM25Index), contracts.SearchKindDepth)
}

func searchBM25KindScore(scored []string) string {
	if len(scored) == 0 {
		return `null::float8`
	}
	var score strings.Builder
	score.WriteString("case c.kind")
	for _, kind := range scored {
		fmt.Fprintf(&score, " when %s then %s",
			store.QuoteLiteral(kind), searchBM25TextScore(searchBM25KindIndex(kind)))
	}
	score.WriteString(" end")
	return score.String()
}

const searchBM25CandidateText = `(select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item)`

func searchBM25TextScore(index string) string {
	return searchBM25TextScoreOf(searchBM25CandidateText, index)
}

func searchBM25TextScoreOf(text, index string) string {
	return searchBM25TextScoreIn(text, store.QuoteLiteral(index))
}

func searchBM25TextScoreIn(text, index string) string {
	return `bm25_text_bm25query_score(` + text + `, to_bm25query($1, ` + index + `))`
}

const (
	searchBM25ProbeName    = "bm25_probe"
	searchBM25ProbePadding = "zzqxzz"
)

func searchBM25Probe() string {
	return searchBM25ProbeName + " as materialized (\n" + searchBM25ProbeOf(searchBM25Index) + ")"
}

func searchBM25ProbeOf(indexName string) string {
	index := store.QuoteLiteral(indexName)
	score := func(text, query string) string {
		return `abs(bm25_text_bm25query_score(` + text + `, to_bm25query(` + query + `, ` + index + `)))`
	}
	factor := func(tf, length string) string { return searchBM25TermWeight(tf, length, "probe_avgdl.avgdl") }
	return fmt.Sprintf(`  with probe_config as (select search_items_bm25_config() as config),
       probe_indexed as (select probe_option.option_value::regconfig as config
                           from pg_catalog.pg_class probe_class
                          cross join lateral pg_catalog.pg_options_to_table(probe_class.reloptions) probe_option
                          where probe_class.oid = pg_catalog.to_regclass(%[6]s) and probe_option.option_name = 'text_config'),
       probe_words as (select probe_word.lexeme, coalesce(array_length(probe_word.positions, 1), 1) as qf
                         from probe_config cross join lateral unnest(to_tsvector(probe_config.config, $1)) probe_word),
       probe_tokens as (select distinct on (probe_debug.lexemes[1]) probe_debug.lexemes[1] as lexeme, probe_debug.token,
                               probe_parts.parts, probe_parts.length, %[1]s as s
                          from probe_config cross join lateral ts_debug(probe_config.config, $1) probe_debug
                         cross join lateral (select array_agg(probe_part.lexeme) as parts,
                                                    sum(coalesce(array_length(probe_part.positions, 1), 1)) as length
                                               from unnest(to_tsvector(probe_config.config, probe_debug.token)) probe_part) probe_parts
                         where array_length(probe_debug.lexemes, 1) = 1 and probe_debug.lexemes[1] in (select lexeme from probe_words)
                         order by probe_debug.lexemes[1], length(probe_debug.token)),
       probe_average as (select 0.9 * (40 / nullif(probe_pair.s1, 0) - 1 / nullif(probe_pair.s2, 0))
                                / nullif(1.3 * (1 / nullif(probe_pair.s2, 0) - 1 / nullif(probe_pair.s1, 0)), 0) as avgdl
                           from (select probe_token.s as s1, %[2]s as s2
                                   from probe_tokens probe_token
                                  where probe_token.parts = array[probe_token.lexeme] and probe_token.s > 0
                                  order by probe_token.s desc limit 1) probe_pair),
       probe_avgdl as (select (select avgdl from probe_average) as avgdl),
       probe_single as (select probe_token.lexeme, probe_token.s / %[3]s as idf
                          from probe_tokens probe_token cross join probe_avgdl
                         where probe_token.parts = array[probe_token.lexeme]),
       probe_solved as (select probe_token.lexeme,
                               case when probe_token.s = 0 then 0 else coalesce(probe_known.idf,
                                        (probe_token.s - (select coalesce(sum(probe_other.idf * %[4]s * probe_piece.n), 0)
                                                            from (select probe_vector.lexeme, coalesce(array_length(probe_vector.positions, 1), 1) as n
                                                                    from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector) probe_piece
                                                            join probe_single probe_other on probe_other.lexeme = probe_piece.lexeme
                                                           where probe_piece.lexeme <> probe_token.lexeme))
                                        / nullif(%[5]s * probe_own.n, 0)) end as idf
                          from probe_tokens probe_token cross join probe_avgdl
                          left join probe_single probe_known on probe_known.lexeme = probe_token.lexeme
                         cross join lateral (select coalesce(array_length(probe_vector.positions, 1), 1) as n
                                               from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector
                                              where probe_vector.lexeme = probe_token.lexeme) probe_own)
  select probe_query.lexeme, probe_query.qf, probe_solved.idf, probe_avgdl.avgdl,
         (select case when (select probe_index.config from probe_indexed probe_index) = probe_config.config then search_items_bm25_fingerprint(probe_config.config) end
            from probe_config) as stamp
    from probe_words probe_query cross join probe_avgdl left join probe_solved on probe_solved.lexeme = probe_query.lexeme`,
		score("probe_debug.token", "probe_debug.token"),
		score("probe_token.token || repeat(' "+searchBM25ProbePadding+"', 39)", "probe_token.token"),
		factor("1", "1"), factor("probe_piece.n", "probe_token.length"), factor("probe_own.n", "probe_token.length"),
		store.QuoteLiteral("public."+indexName))
}

func searchBM25TermsScore(kind, id string) string {
	return fmt.Sprintf(`(select -coalesce((select sum(probe_stat.idf * %[4]s * probe_stat.qf)
                             from %[3]s probe_stat
                            cross join lateral (select stored_terms.counts[array_position(stored_terms.lexemes, probe_stat.lexeme)] as n) stored_count
                            where stored_count.n is not null), 0)
   from search_items_bm25_terms stored_terms
  where stored_terms.kind = %[1]s and stored_terms.id = %[2]s
    and stored_terms.stamp = (select probe_stamp.stamp from %[3]s probe_stamp limit 1)
    and (select bool_and(probe_solved_all.idf is not null and (probe_solved_all.idf = 0 or probe_solved_all.avgdl is not null)) from %[3]s probe_solved_all))`,
		kind, id, searchBM25ProbeName, searchBM25TermWeight("stored_count.n", "stored_terms.length", "probe_stat.avgdl"))
}

func searchBM25TermWeight(tf, dl, avgdl string) string {
	return `(` + tf + ` * 2.2 / (` + tf + ` + 1.2 * (0.25 + 0.75 * (` + dl + `) / ` + avgdl + `)))`
}

func searchBM25TitleNameOfRow(p searchBM25Params) string {
	return "(case when c.kind = 'document' then " + searchBM25DocumentNameQuery(p) + " else " + searchBM25NameQuery(p) + " end)"
}

func searchBM25TitleScans(kind, label string, p searchBM25Params, rankedFilters, fewFilters func(vector string) string) []string {
	name := searchBM25TitleName(p, kind)
	few, ranked := searchBM25TitleTests(name)
	if kind == "document" {
		vector := searchBM25DocumentVector()
		return []string{
			searchBM25ConditionAfter(searchBM25RankedTitleScan(kind, label, rankedFilters(""), name, ranked), searchBM25Condition(p, vector)),
			searchBM25FewTitlesScan(kind, label, fewFilters(vector), name, few),
		}
	}
	return []string{
		searchBM25RankedTitleScan(kind, label, rankedFilters("s.search"), name, ranked),
		searchBM25FewTitlesScan(kind, label, fewFilters("s.search"), name, few),
	}
}

func searchBM25RankedTitleScan(kind, label, filters, nameQuery, ranked string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.kind = %[1]s and %[2]s and s.name <> ''
    and %[3]s
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[4]s
  order by s.name <@> to_bm25query(%[5]s, %[6]s)
  limit %[7]d)`, store.QuoteLiteral(kind), label, ranked, filters, nameQuery,
		store.QuoteLiteral(searchBM25KindNameIndex(kind)), contracts.SearchKindDepth)
}

func searchBM25FewTitlesScan(kind, label, filters, nameQuery, few string) string {
	return fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.ctid = any(array(%[1]s))
    and %[2]s
    and (s.kind = %[3]s) is true and %[4]s and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[5]s)%[6]s)`,
		searchBM25EveryWordNames(nameQuery, "n.ctid"), few, store.QuoteLiteral(kind), label, nameQuery, filters)
}

func searchBM25TitleTests(nameQuery string) (few, ranked string) {
	everyWord := `numnode(plainto_tsquery('english', ` + nameQuery + `))`
	limit := strconv.Itoa(2*searchBM25BooleanOperands - 1)
	count := `(select count(*) from (` + searchBM25EveryWordNames(nameQuery, "") + `) named)`
	few = `case when ` + everyWord + ` between 1 and ` + limit + `
         then ` + count + ` <= ` + strconv.Itoa(contracts.SearchKindDepth) + `
         else false end`
	ranked = `case when ` + everyWord + ` = 0 then false
         when ` + everyWord + ` > ` + limit + ` then true
         else ` + count + ` > ` + strconv.Itoa(contracts.SearchKindDepth) + ` end`
	return few, ranked
}

const searchBM25BooleanOperands = 64

func searchBM25EveryWordNames(nameQuery, column string) string {
	return fmt.Sprintf(`select %[1]s from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', %[2]s)
                limit %[3]d`, column, nameQuery, contracts.SearchKindDepth+1)
}

func searchBM25NewestSQL(kinds SearchKinds, label, filters, commentFilters string) string {
	var reads []string
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		kindFilters := filters
		if kind == "comment" {
			kindFilters = commentFilters
		}
		reads = append(reads, fmt.Sprintf(`(select %[1]s as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = %[2]s and %[5]s and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[3]s
  order by s.written_at desc, s.id
  limit %[4]d)`, store.QuoteLiteral(searchListKeyword), store.QuoteLiteral(kind), kindFilters, contracts.SearchKindDepth, label))
	}
	return strings.Join(reads, "\nunion all\n")
}

func searchBM25Top(p searchBM25Params) string {
	return fmt.Sprintf(`keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($%[1]d::text[], $%[2]d::text[], $%[3]d::text[], $%[4]d::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
placement as (
  select $%[5]d::boolean as add_issue
),
`, p.top, p.top+1, p.top+2, p.top+3, p.addIssue)
}

func searchBM25Legs(projects searchProjectScope, window searchWindow, kinds SearchKinds) string {
	issue := `
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r, i.created_by as issue_author
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys))
  union all
  select 'issue', ` + store.QuoteLiteral(searchListKeyword) + `, i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = ` + store.QuoteLiteral(searchListKeyword) + ` and b.kind = 'issue' and b.id = i.key), 0), i.created_by
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + projects.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", window) + `
     and ` + searchNamedKeyMeets(`exists (select from search_items s where s.kind = 'issue' and s.id = i.key and s.search @@ q.tsq)`)
	document := `
  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r, i.created_by
    from keyword_top b
    join artifacts a on a.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where b.kind = 'document' and (a.kind = 'doc' or a.kind = 'file')`
	comment := `
  select 'comment' as kind, b.list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, b.r, i.created_by
    from keyword_top b
    join comments c on c.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where b.kind = 'comment'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the comment row this arm joined.
     and c.deleted_at is null`
	ask := `
  select 'ask' as kind, b.list, k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, b.r, i.created_by
    from keyword_top b
    join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor, askrows.CreatedAt) + ` k on k.id = ` + store.CastableUUID("b.id") + `
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where b.kind = 'ask'`
	message := `
  select 'message' as kind, b.list, m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, b.r, i.created_by
    from keyword_top b
    join messages m on m.id = ` + store.CastableUUID("b.id") + `
    join issues i on i.key = m.issue_key
   where b.kind = 'message'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the message row this arm joined.
     and m.deleted_at is null`
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + document, comment, ask, message}, "issue_author")
}

func searchNamedKeyMeets(matches string) string {
	return `(not (position('"' in $1) > 0 or position('!' in q.tsq::text) > 0 or position(' | ' in q.tsq::text) > 0)
          or ` + matches + `)`
}

func searchBM25Fused(addIssues bool, window searchWindow) string {
	return searchBM25FusedAs(addIssues, window, "fused")
}

func searchBM25FusedAs(addIssues bool, window searchWindow, fused string) string {
	added := ""
	if addIssues {
		added = fmt.Sprintf(`
  union all
  select 'issue', b.issue_key, false, b.score + %g, b.document_id, b.score
    from documents_best b, q
   where not exists (select 1 from fused_lists f where f.kind = 'issue' and f.id = b.issue_key)`,
			searchIssueAboveItsDocument) + searchIssueAddedFilters(window)
	}
	return fmt.Sprintf(`fused_lists as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own)
              then %[1]s
              else sum(1.0 / ($8 + place)) end as score
    from (select kind, id, list, own,
                 row_number() over (partition by list order by r desc, updated_at desc, kind, id) as place
            from (select kind, id, list, bool_or(own) as own, max(r) as r, max(updated_at) as updated_at
                    from legs group by kind, id, list) per_list) placed
   group by kind, id
),
documents_best as (
  select distinct on (l.issue_key) l.issue_key, d.id as document_id, d.score,
         l.issue_title, l.issue_status, l.issue_author, l.updated_at
    from fused_lists d
    join (select distinct on (id) id, issue_key, issue_title, issue_status, issue_author, updated_at
            from legs where kind = 'document' order by id) l on l.id = d.id
   where d.kind = 'document' and l.issue_key is not null
   order by l.issue_key, d.score desc, l.id
),
%[4]s as (
  select f.kind, f.id, f.own_lead,
         case when f.kind = 'issue'
              then greatest(f.score, coalesce(b.score + %[2]g, 0))
              else f.score end as score,
         case when f.kind = 'issue' then b.document_id end as passage_id,
         case when f.kind = 'issue' and b.score + %[2]g >= f.score then b.score end as passage_score
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id%[3]s
),
`, searchOwnKeyScoreSQL, searchIssueAboveItsDocument, added, fused)
}

func searchIssueAddedFilters(window searchWindow) string {
	return "\n     and (select add_issue from placement)" +
		searchRowFilters("b.issue_status", "b.issue_author", "b.updated_at", window)
}

const searchIssueAboveItsDocument = 1e-9

func searchBM25Totals(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	fusedWithItem := func(condition string) string {
		return `exists (select from search_items s where s.kind = f.kind and s.id = f.id and (` + condition + ` or ` + searchBM25StatusItem(p) + `) offset 0)`
	}
	count := searchParam(p.count) + `::bigint`
	if missing.Has(searchBM25CountIndex) {
		count = `(select count(*) from fused_lists f
    where ` + fusedWithItem(searchBM25Counted(searchBM25Label(projects), projects, kinds, p)) + `)`
	}
	must := searchParam(p.must)
	meets := searchBM25Matches(p) + ` and (` + must + ` = '' or s.search @@ ` + must + `::tsquery)`
	if p.vectors != 0 {
		meets = searchBM25Counted(searchBM25Label(projects), projects, kinds, p)
	}
	unmatched := `(select count(*) from fused_lists f
    where not ` + fusedWithItem(meets) + `)`
	return `counted as (select ` + count + ` as matched),
totals as (
  select least((select matched from counted), ` + strconv.Itoa(searchTotalCap) + `) + ` + unmatched + ` as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > ` + strconv.Itoa(searchTotalCap) + ` as capped
),
`
}

func searchBM25Matches(p searchBM25Params) string {
	return searchBM25MatchesOn(p, "s.search")
}

func searchBM25MatchesOn(p searchBM25Params, vector string) string {
	words, must := searchParam(p.words), searchParam(p.must)
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + vector + ` @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '' and ` + vector + ` @@ ` + must + `::tsquery)`
}

func searchBM25Counted(label string, projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	return label + ` and ` + searchBM25Matches(p) + searchBM25Filters(projects, kinds, p)
}

func searchBM25CountLabel(projects searchProjectScope, lists searchKeywordLists) string {
	if lists == searchOneKeywordList {
		return "(" + projects.of("s.project_key") + ")"
	}
	return searchBM25Label(projects)
}

func searchBM25CountSQL(projects searchProjectScope, kinds SearchKinds, p searchBM25Params) string {
	matches := `select 1 from search_items s where ` + searchBM25Counted(searchBM25CountLabel(projects, p.lists), projects, kinds, p)
	if kinds&(1<<searchCommentKind) == 0 {
		matches += ` and not ` + searchBM25StatusItem(p) + `
  union all
  select 1 ` + searchBM25ProjectedComments(projects, p, "true", searchBM25FiltersOn(projects, 0, p, "")) + `
   where ` + searchBM25MatchesOn(p, "projected.search") + searchBM25ProjectedCondition(p)
	}
	return `select count(*) from (` + matches + `
   limit ` + strconv.Itoa(searchTotalCap+1) + `) matched`
}

func countBM25(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read) (searchBM25Read, error) {
	if !parameters.countsAfter(read) {
		return read, nil
	}
	matched, err := countMatched(ctx, tx, parameters, read.engine, read.deadline)
	if err != nil {
		return searchBM25Read{}, err
	}
	read.matched = matched
	return read, nil
}

func (p SearchParameters) countsAfter(read searchBM25Read) bool {
	return read.matched == nil && p.bm25Count() != ""
}

func countBM25Recorded(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, outcome func(error) string) (searchBM25Read, error) {
	if !parameters.countsAfter(read) {
		return read, nil
	}
	clock := parameters.boundClock()
	started := clock.Now()
	read, err := countBM25(ctx, tx, parameters, read)
	SearchTraceOf(ctx).recordPart(searchStepCount, clock.Now().Sub(started), outcome(err))
	return read, err
}

func countMatched(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, deadline time.Time) (*int64, error) {
	scan, reset := parameters.countScan()
	batch := &pgx.Batch{}
	for _, setting := range scan {
		store.QueueExec(batch, "set the capped count's settings", setting)
	}
	var matched int64
	batch.Queue(parameters.bm25Count(), searchBM25CountArguments(parameters, engine)...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&matched)
	})
	if reset != "" {
		store.QueueExec(batch, "set the capped count's settings back", reset)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(parameters.boundClock().Now()))); err != nil {
		return nil, err
	}
	return &matched, nil
}

func searchBM25QueryBody(projects searchProjectScope, window searchWindow, kinds SearchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25KeywordCandidates(projects, window, kinds, exclude, p) + searchBM25FusedPage(projects, window, kinds, p, missing)
}

func searchBM25KeywordCandidates(projects searchProjectScope, window searchWindow, kinds SearchKinds, exclude string, p searchBM25Params) string {
	return searchBM25Top(p) + searchKindsCTE(searchBM25Legs(projects, window, kinds), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where ` + searchPageCut(p.lists) + `
),
`
}

func searchBM25FusedPage(projects searchProjectScope, window searchWindow, kinds SearchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	addIssues := kinds&(1<<searchIssueKind) == 0
	return searchBM25Fused(addIssues, window) + searchBM25LegsUnique + searchBM25Totals(projects, kinds, p, missing) + searchPresentPageAndTail(p.seen, p.rerank)
}

const searchBM25LegsUnique = `legs_unique as (
  (select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
          issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
     from legs
    order by kind, id, (window_id is null), r desc)
  union all
  select 'issue' as kind, b.issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id,
         b.issue_key as id, null::text as block_id, null::text[] as covers,
         b.issue_title, b.issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, b.updated_at
    from documents_best b
    join fused f on f.kind = 'issue' and f.id = b.issue_key
   where not exists (select 1 from fused_lists l where l.kind = 'issue' and l.id = b.issue_key)
),
`

func searchBM25MeaningPage(projects searchProjectScope, window searchWindow, kinds, meaningKinds SearchKinds, exclude string, p searchBM25Params, missing store.SearchIndexSet) string {
	return searchBM25MeaningCandidates(projects, window, kinds, meaningKinds, exclude, p) + searchBM25FusedPage(projects, window, kinds, p, missing)
}

func searchBM25MeaningCandidates(projects searchProjectScope, window searchWindow, kinds, meaningKinds SearchKinds, exclude string, p searchBM25Params) string {
	var arms strings.Builder
	arms.WriteString(searchBM25Legs(projects, window, kinds))
	for index, kind := range SearchIndexedKinds {
		if meaningKinds&(1<<index) == 0 {
			author := "null::jsonb"
			if index == searchDocumentKind {
				author = "(select i.created_by from issues i where i.key = meaning_document.issue_key)"
			}
			arms.WriteString("\n  union all select *, " + author + " as issue_author from meaning_")
			arms.WriteString(kind)
		}
	}
	must := searchParam(p.must)
	return searchBM25Top(p) + searchKindsCTE(arms.String(), exclude, p.seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds k
   where k.list <> 'meaning' or ` + must + ` = ''
      or exists (select from search_items s
                  where s.kind = k.kind and s.id = k.id
                    and s.search @@ ` + must + `::tsquery)
),
` + searchOwnWindowLegs(kinds, p.seen, p.vectors, p.lists, "issue_author")
}

const searchFlagWordsText = `regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g')`

const searchColonWordsText = `regexp_replace(` + searchFlagWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g')`

const searchWebsearchText = `regexp_replace(` + searchColonWordsText + `, '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')`

const searchEngineReadingSQL = `select case when not q.operators then regexp_replace(` + searchColonWordsText + `, '(?<=^[^"]*(?:"[^"]*"[^"]*)*):', ' ', 'g')
            when querytree(q.full)::text = 'T' then ''
            else coalesce((select string_agg(w.token, ' ' order by w.at)
                             from (select distinct on (lower(d.token)) d.token, d.at
                                     from ts_debug('english', $1) with ordinality
                                          as d(alias, description, token, dictionaries, dictionary, lexemes, at)
                                    where cardinality(d.lexemes) > 0
                                      and querytree(q.full)::tsquery @> plainto_tsquery('english', d.token)
                                    order by lower(d.token), d.at) w), '') end,
       case when q.operators then q.full::text else '' end,
       q.operators and q.full::text ~ '<(-|[0-9]+)>',
       q.operators and position(' | ' in q.full::text) > 0,
       q.operators and position('!' in regexp_replace(q.full::text, '''(?:[^'']|'''')*''', '', 'g')) > 0,
       numnode(q.full)
  from (select w.full, w.full <> coalesce(
                 (select string_agg('(' || p.alone::text || ')', ' & ' order by t.at)
                    from regexp_matches(w.text, '"[^"]*"|[^ \t\n\r\f\v()!&|<":]+', 'g') with ordinality as t(word, at)
                    cross join lateral (select phraseto_tsquery('english', t.word[1]) as alone) p
                   where numnode(p.alone) > 0)::tsquery, ''::tsquery)
                 or position('"' in $1) > 0 as operators
          from (select websearch_to_tsquery('english', r.text) as full, r.text
                  from (select ` + searchWebsearchText + ` as text) r) w) q`

type searchEngine struct {
	ranked, conditions  string
	phrase, or, exclude bool
	nodes               int
	keysAlone           bool
}

type searchQueryParts struct{ words, conditions bool }

var searchWordsAlone = searchQueryParts{words: true}

func (e searchEngine) parts() searchQueryParts {
	return searchQueryParts{words: e.conditions == "" || e.ranked != "", conditions: e.conditions != ""}
}

func (e searchEngine) broadened() (broadened searchEngine, ok bool) {
	if e.conditions == "" || e.ranked == "" {
		return e, false
	}
	e.conditions = ""
	return e, true
}

type searchQuerier interface {
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func ReadSearchEngine(ctx context.Context, querier searchQuerier, q string) (searchEngine, error) {
	var engine searchEngine
	if err := querier.QueryRow(ctx, searchEngineReadingSQL, q).Scan(&engine.ranked, &engine.conditions, &engine.phrase, &engine.or, &engine.exclude, &engine.nodes); err != nil {
		return searchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine, nil
}

var searchEngineAndKeysReadingSQL = `with key_viewer as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
select e.*, not exists (select from unnest($2::text[]) k
                         where not exists (select from projects p cross join key_viewer v
                                            where p.key = k and ` + access.ProjectClause("p.key", "v.arg") + `))
  from (` + searchEngineReadingSQL + `) e`

func (s *Server) ReadSearchEngineOf(ctx context.Context, querier searchQuerier, parameters SearchParameters) (searchEngine, error) {
	if !s.searchMayRerank(parameters) {
		return ReadSearchEngine(ctx, querier, parameters.Text)
	}
	projects, credential := searchKeyProjectsAlone(parameters.Text), searchKeyCredential(ctx)
	if len(projects) == 0 || credential == nil {
		return ReadSearchEngine(ctx, querier, parameters.Text)
	}
	var engine searchEngine
	if err := querier.QueryRow(ctx, searchEngineAndKeysReadingSQL, parameters.Text, projects, credential).
		Scan(&engine.ranked, &engine.conditions, &engine.phrase, &engine.or, &engine.exclude, &engine.nodes, &engine.keysAlone); err != nil {
		return searchEngine{}, fmt.Errorf("read the search's query: %w", err)
	}
	return engine, nil
}

func (e searchEngine) Operators() []string {
	operators := []string{}
	if e.phrase {
		operators = append(operators, contracts.SearchOperatorPhrase)
	}
	if e.or {
		operators = append(operators, contracts.SearchOperatorOr)
	}
	if e.exclude {
		operators = append(operators, contracts.SearchOperatorExclude)
	}
	return operators
}

func searchBM25AnyWord(text string) string {
	return `replace(plainto_tsquery('english', ` + text + `)::text, ' & ', ' | ')::tsquery`
}

type searchBM25Read struct {
	lists, kinds, ids []string
	written           []time.Time
	engine            searchEngine
	deadline          time.Time
	matched           *int64
	broadened         bool
	path              string
}

func searchBM25CountArguments(parameters SearchParameters, engine searchEngine) []any {
	return append(searchBM25FilterArguments(parameters, engine), refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
}

func searchBM25FilterArguments(parameters SearchParameters, engine searchEngine) []any {
	arguments := []any{engine.ranked, parameters.projectArgument(), engine.conditions, parameters.Status, parameters.Author, parameters.Since}
	if parameters.Until != nil {
		arguments = append(arguments, parameters.Until)
	}
	return arguments
}

func searchBM25ReadArguments(parameters SearchParameters, engine searchEngine, names bool) []any {
	credential := refs.VisibilityArg(parameters.Who)
	if encoded, ok := credential.(json.RawMessage); ok {
		credential = string(encoded)
	}
	arguments := append(append([]any{pgx.QueryExecModeExec}, searchBM25FilterArguments(parameters, engine)...),
		credential, string(access.VisibilityArgument(parameters.Viewer)))
	if names {
		arguments = append(arguments, store.SearchNameWords(engine.ranked))
		if !parameters.builtin {
			arguments = append(arguments, store.SearchDocumentNameWords(searchDocumentNameText(parameters, engine)))
		}
	}
	return arguments
}

func searchDocumentNameText(parameters SearchParameters, engine searchEngine) string {
	if strings.Contains(parameters.Text, `"`) && !engine.or && !engine.exclude {
		return parameters.Text
	}
	return engine.ranked
}

func readBM25(ctx context.Context, tx pgx.Tx, parameters SearchParameters, bound time.Duration) (searchBM25Read, error) {
	return readBM25By(ctx, tx, parameters, parameters.boundClock().Now().Add(bound), searchBM25ReadPlanReset)
}

func readBM25By(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, reset string) (searchBM25Read, error) {
	boundClock := parameters.boundClock()
	var engine searchEngine
	if parameters.Engine != nil {
		engine = *parameters.Engine
	} else {
		read, err := ReadSearchEngine(ctx, tx, parameters.Text)
		if err != nil {
			return searchBM25Read{}, err
		}
		engine = read
	}
	matched, err := countAuthorFirst(ctx, tx, parameters, engine, deadline)
	if err != nil {
		return searchBM25Read{}, err
	}
	read, ran, err := readBM25As(ctx, tx, parameters, engine, matched, deadline)
	if err != nil {
		return read, err
	}
	if broadened, ok := engine.broadened(); ok && ran && len(read.ids) == 0 {
		if read, err = readBM25Broadened(ctx, tx, parameters, broadened, read, deadline); err != nil {
			return read, err
		}
	}
	if _, err := tx.Exec(ctx, reset+"; "+store.StatementTimeoutSetting(deadline.Sub(boundClock.Now()))); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	read.deadline = deadline
	return read, nil
}

const searchBM25BroadenedSavepoint = "search_broadened_read"

const searchBroadenedReadEndedLine = "dispatch search: broadened read ended at its bound"

func readBM25Broadened(ctx context.Context, tx pgx.Tx, parameters SearchParameters, broadened searchEngine, first searchBM25Read, deadline time.Time) (searchBM25Read, error) {
	boundClock := parameters.boundClock()
	left := deadline.Sub(boundClock.Now())
	half := left / 2
	bound := half
	var matched *int64
	if parameters.countsAuthorFirst() {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(left)); err != nil {
			return searchBM25Read{path: first.path}, err
		}
		counted, err := countAuthorFirst(ctx, tx, parameters, broadened, deadline)
		if err != nil {
			return searchBM25Read{path: first.path}, err
		}
		matched, bound = counted, min(half, deadline.Sub(boundClock.Now()))
	}
	if _, err := tx.Exec(ctx, "savepoint "+searchBM25BroadenedSavepoint+"; "+store.StatementTimeoutSetting(bound)); err != nil {
		return searchBM25Read{path: first.path}, err
	}
	read, _, err := readBM25As(ctx, tx, parameters, broadened, matched, boundClock.Now().Add(bound))
	if err != nil {
		if !SearchStatementEnded(err) || ctx.Err() != nil || bound < half {
			return read, err
		}
		if _, err := tx.Exec(ctx, "rollback to savepoint "+searchBM25BroadenedSavepoint+"; release savepoint "+searchBM25BroadenedSavepoint); err != nil {
			return searchBM25Read{path: first.path}, err
		}
		slog.WarnContext(ctx, searchBroadenedReadEndedLine, "search_id", SearchTraceOf(ctx).RecordID(),
			"timeout_ms", store.StatementTimeout(bound).Milliseconds(), "search_key", parameters.LogKey)
		return first, nil
	}
	if _, err := tx.Exec(ctx, "release savepoint "+searchBM25BroadenedSavepoint); err != nil {
		return searchBM25Read{path: read.path}, err
	}
	if len(read.ids) == 0 {
		return first, nil
	}
	read.broadened = true
	return read, nil
}

func readBM25As(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, matched *int64, until time.Time) (read searchBM25Read, ran bool, err error) {
	ranked, statement, names, err := parameters.candidateRead(ctx, tx, engine, matched)
	if err != nil {
		return searchBM25Read{}, false, err
	}
	read = searchBM25Read{engine: engine, path: parameters.readPathName(ranked), matched: matched}
	if statement == "" {
		return read, false, nil
	}
	if parameters.lists == searchOneKeywordList {
		read, err = readKeywordList(ctx, tx, parameters, read, ranked, statement, names, until)
		return read, true, err
	}
	rows, err := tx.Query(ctx, statement, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered, err := scanBM25Read(rows, engine)
	if err != nil {
		return searchBM25Read{path: read.path}, true, err
	}
	answered.path, answered.matched = read.path, matched
	return answered, true, nil
}

func (p SearchParameters) candidateRead(ctx context.Context, tx pgx.Tx, engine searchEngine, matched *int64) (path searchBM25Path, read string, names bool, err error) {
	if p.builtin {
		read, names = p.builtinRead()
		return 0, read, names, nil
	}
	path, err = searchBM25PathFor(ctx, tx, p, engine, matched)
	if err != nil {
		return 0, "", false, err
	}
	read, names = p.bm25Read(path, engine.parts())
	return path, read, names, nil
}

func (p SearchParameters) bm25Read(path searchBM25Path, parts searchQueryParts) (read string, names bool) {
	if p.lists == searchOneKeywordList && parts != searchWordsAlone {
		return p.keywordListRead(path, searchKeywordListProductionDepths, parts)
	}
	statements := p.statements()
	read = statements.bm25Read[path]
	switch several, until := p.projectScope() == searchSeveralProjects, p.Until != nil; {
	case several && until:
		read = statements.bm25ReadSeveralUntil[path]
	case several:
		read = statements.bm25ReadSeveral[path]
	case until:
		read = statements.bm25ReadUntil[path]
	}
	return read, statements.bm25ReadNames[path]
}

func (p SearchParameters) bm25Count() string {
	statements := p.statements()
	count, window := statements.bm25Count, searchSince
	switch several, until := p.projectScope() == searchSeveralProjects, p.Until != nil; {
	case several && until:
		count, window = statements.bm25CountSeveralUntil, searchUntil
	case several:
		count = statements.bm25CountSeveral
	case until:
		count, window = statements.bm25CountUntil, searchUntil
	}
	if p.countsAuthorFirst() {
		return searchBM25AuthorCount(count, searchBM25ReadParams(window))
	}
	return count
}

func searchBM25PathFor(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, matched *int64) (searchBM25Path, error) {
	switch {
	case parameters.readsAuthorItems(matched):
		return searchBM25Author, nil
	case parameters.missingIndexes.Has(searchBM25Index) || parameters.filtered() || engine.conditions != "":
		return searchBM25Narrow, nil
	case parameters.everyProjectOfARestrictedMember():
		return searchBM25Narrow, nil
	case !parameters.namesProjects():
		return searchBM25Wide, nil
	}
	projects := parameters.readableProjects()
	if len(projects) == 0 {
		return searchBM25Narrow, nil
	}
	if parameters.lists != searchKindLists {
		return parameters.keywordListPath(ctx, tx, projects)
	}
	var share float64
	if err := tx.QueryRow(ctx, searchBM25ProjectShares, projects).Scan(&share); err != nil {
		return 0, fmt.Errorf("read the share of search_items the search's projects hold: %w", err)
	}
	if share >= searchBM25WideShare {
		return searchBM25Wide, nil
	}
	return searchBM25Narrow, nil
}

func scanBM25Read(rows pgx.Rows, engine searchEngine) (searchBM25Read, error) {
	defer rows.Close()
	read := searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		if err := rows.Scan(&list, &kind, &id, &written); err != nil {
			return searchBM25Read{}, err
		}
		read.lists, read.kinds, read.ids = append(read.lists, list), append(read.kinds, kind), append(read.ids, id)
		read.written = append(read.written, written)
	}
	if err := rows.Err(); err != nil {
		return searchBM25Read{}, err
	}
	return read, nil
}

var searchBM25PlanSettings = []struct{ name, value string }{
	{"enable_seqscan", "off"},
	{"enable_bitmapscan", "off"},
	{"enable_sort", "off"},
	{"default_text_search_config", "'pg_catalog.english'"},
	{"plan_cache_mode", "force_custom_plan"},
}

var searchBM25ReadPlanSettings, searchBM25ReadPlanReset = func() (string, string) {
	set, reset := make([]string, 0, len(searchBM25PlanSettings)), make([]string, 0, len(searchBM25PlanSettings))
	for _, setting := range searchBM25PlanSettings {
		set = append(set, "set local "+setting.name+" = "+setting.value)
		reset = append(reset, "set local "+setting.name+" to default")
	}
	return strings.Join(set, "; "), strings.Join(reset, "; ")
}()

func searchBM25StatementArguments(arguments []any, read searchBM25Read, addedIssues bool) []any {
	lists, kinds, ids, written := read.lists, read.kinds, read.ids, read.written
	if lists == nil {
		lists, kinds, ids, written = []string{}, []string{}, []string{}, []time.Time{}
	}
	if read.broadened {
		arguments[0] = searchBroadenedSnippetQuery(read.engine.ranked)
	}
	addIssue := addedIssues && !read.broadened && read.engine.conditions == ""
	arguments = append(arguments, read.engine.ranked, read.engine.conditions, lists, kinds, ids, written, addIssue)
	if read.matched != nil {
		arguments = append(arguments, *read.matched)
	}
	return arguments
}

func searchBroadenedSnippetQuery(ranked string) string {
	words := strings.Fields(ranked)
	for index, word := range words {
		words[index] = `"` + word + `"`
	}
	return strings.Join(words, " OR ")
}

func (s *Server) searchRead(ctx context.Context, reads store.Queryer) (store.SearchRead, error) {
	if settled := s.SearchReadSettled.Load(); settled != nil {
		return *settled, nil
	}
	read, err := s.Deps.Store.SearchRead(ctx, reads)
	if err != nil {
		return store.SearchRead{}, err
	}
	if read.Missing == 0 {
		s.SearchReadSettled.Store(&read)
	}
	return read, nil
}

func (s *Server) DrainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.Deps.SearchItemsWorkerRuns {
		return nil
	}
	worker, stop := searchItemsWorkerContext(ctx)
	defer stop()
	_, err := s.Deps.Store.DrainSearchItemsQueue(worker, versions.HeadForm)
	if ended := ctx.Err(); err != nil && ended != nil {
		return fmt.Errorf("%w: %v", ended, err)
	}
	return err
}

func searchItemsWorkerContext(ctx context.Context) (worker context.Context, stop context.CancelFunc) {
	worker, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	unlink := context.AfterFunc(ctx, cancel)
	return worker, func() {
		unlink()
		cancel()
	}
}
