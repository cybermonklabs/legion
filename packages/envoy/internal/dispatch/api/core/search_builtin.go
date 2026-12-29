package core

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchBuiltinPath = "builtin"

const searchVectorByteLimit = 1 << 20

const searchBuiltinWords = `builtin_words as materialized (
  select array_agg(('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery) as each
    from unnest(tsvector_to_array(to_tsvector('english', $1))) word)`

const searchBuiltinNameFits = `pg_column_size(w.search) + pg_column_size(w.name) - 3 * (length(w.search) + length(w.name)) < %d`

func searchBuiltinScore(vector string) string {
	return `-(select count(*) from unnest((select each from builtin_words)) word where ` + vector + ` @@ word)::float8 as first,
            -ts_rank(` + vector + `, ` + searchBM25AnyWord("$1") + `)::float8 as second`
}

const (
	searchBuiltinOrder     = "order by first, second, written_at desc, id"
	searchBuiltinReadOrder = "order by list, first, second, written_at desc, id, kind"
)

func searchBuiltinMatched(projects searchProjectScope, kinds SearchKinds, p searchBM25Params, titled string) string {
	return fmt.Sprintf(`matched as materialized (
  select s.kind, s.id, s.written_at, scored.first, scored.second, scored.titled
    from search_items s
   cross join lateral (
     select %[1]s,
            %[2]s as titled
       from (select w.name, case when s.kind = 'document' and %[3]s
                                 then setweight(w.name, 'A') || w.search else w.search end as search
               from (select setweight(s.search, 'D', '{}'::text[]) as search, to_tsvector('english', s.name) as name offset 0) w
             offset 0) v
     offset 0) scored
   where %[4]s and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ %[5]s%[6]s
     and not (s.kind = 'comment' and %[7]s))`,
		searchBuiltinScore("v.search"), titled, fmt.Sprintf(searchBuiltinNameFits, searchVectorByteLimit), searchBM25Label(projects), searchBM25AnyWord("$1"),
		searchBM25Filters(projects, kinds, p), searchBM25StatusComment(searchParam(p.viewer)))
}

func searchBuiltinProjectedComments(projects searchProjectScope, p searchBM25Params) string {
	return fmt.Sprintf(`(select %[1]s as list, 'comment' as kind, candidate.id, candidate.written_at,
          %[2]s
   %[3]s
  where projected.search @@ %[4]s%[5]s
  %[6]s
  limit %[7]d)`, store.QuoteLiteral(searchListKeyword), searchBuiltinScore("projected.search"),
		searchBM25ProjectedComments(projects, p, `numnode(plainto_tsquery('english', $1)) > 0`),
		searchBM25AnyWord("$1"), searchBM25ProjectedCondition(p), searchBuiltinOrder, contracts.SearchKindDepth)
}

func searchBuiltinReadSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, missing store.SearchIndexSet) (read string, names bool) {
	p := searchBM25ReadParams(window)
	var lists []string
	listed := func(list, kind, titled string) {
		lists = append(lists, fmt.Sprintf(`(select %[1]s as list, kind, id, written_at, first, second
   from matched where kind = %[2]s%[3]s
  %[4]s limit %[5]d)`, store.QuoteLiteral(list), store.QuoteLiteral(kind), titled, searchBuiltinOrder, contracts.SearchKindDepth))
	}
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		listed(searchListKeyword, kind, "")
		if searchBM25Named(kind) {
			names = true
			listed(searchListTitle, kind, " and titled")
		}
	}
	if len(lists) == 0 {
		return "", false
	}
	if kinds&(1<<searchCommentKind) == 0 {
		lists = append(lists, searchBuiltinProjectedComments(projects, p))
	}
	if !missing.Has(searchBM25NewestIndex) {
		lists = append(lists, searchBM25NewestSQL(kinds, searchBM25Label(projects), searchBM25Filters(projects, kinds, p),
			searchBM25FiltersOn(projects, kinds, p, searchBM25NewestCommentVector(searchParam(p.viewer)))))
	}
	titled := "false"
	if names {
		everyWord := `plainto_tsquery('english', ` + searchBM25NameQuery(p) + `)`
		titled = `numnode(` + everyWord + `) > 0 and v.name @@ ` + everyWord
	}
	return `with ` + searchBuiltinWords + `,
     ` + searchBuiltinMatched(projects, kinds, p, titled) + `
select list, kind, id, written_at
  from (` + strings.Join(lists, "\n        union all\n        ") + `) lists
 ` + searchBuiltinReadOrder, names
}

func (p SearchParameters) builtinRead() (read string, names bool) {
	statements, window := p.statements(), searchSince
	if p.Until != nil {
		window = searchUntil
	}
	return statements.builtinRead[p.projectScope()][window], statements.builtinReadNames
}
