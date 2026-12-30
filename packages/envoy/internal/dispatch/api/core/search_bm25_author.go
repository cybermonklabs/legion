package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchAuthorWordsFunction = "search_author_words"

const searchAuthorCountSavepoint = "search_author_count"

var searchAuthorCountScan = func() []string {
	scan := []string{"savepoint " + searchAuthorCountSavepoint}
	for _, setting := range searchBM25PlanSettings {
		scan = append(scan, "set local "+setting.name+" to default")
	}
	return append(scan, searchCountWorkMem, "set local plan_cache_mode = force_custom_plan")
}()

const searchAuthorCountReset = "rollback to savepoint " + searchAuthorCountSavepoint

func (p SearchParameters) countsAuthorFirst() bool {
	return p.Author != "" && !p.missingIndexes.Has(store.SearchAuthorIndex) && !p.missingIndexes.Has(searchBM25CountIndex)
}

func (p SearchParameters) readsAuthorItems(matched *int64) bool {
	return matched != nil && *matched <= searchTotalCap
}

func searchBM25AuthorFilter(p searchBM25Params) string {
	return `(` + searchParam(p.author) + ` = '' or ` + searchBM25IsAuthors(p) + `)`
}

func searchBM25IsAuthors(p searchBM25Params) string {
	return `s.author->>'id' = ` + searchParam(p.author)
}

const searchNobodysItem = ` or s.author->>'id' is null and s.author->>'id' = ''`

func searchBM25AuthorCount(count string, p searchBM25Params) string {
	return strings.ReplaceAll(count, searchBM25AuthorFilter(p), `(`+searchBM25IsAuthors(p)+searchNobodysItem+`)`)
}

func countAuthorFirst(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, deadline time.Time) (*int64, error) {
	if !parameters.countsAuthorFirst() {
		return nil, nil
	}
	return countMatched(ctx, tx, parameters, engine, deadline)
}

func searchBM25AuthorFirst(kind, anyWord, filters, author, must string, cutoff int) (cte, scan string) {
	name := "author_" + kind
	words := fmt.Sprintf(`case when %[1]s = '' then %[2]s else %[2]s && %[1]s::tsquery end`, must, searchBM25AnyWord("$1"))
	cte = fmt.Sprintf(`%[1]s as materialized
       (select w.item from public.%[2]s(%[3]s, %[4]s, %[5]s) w
         where %[3]s <> '' and numnode(plainto_tsquery('english', $1)) > 0)`,
		name, searchAuthorWordsFunction, author, store.QuoteLiteral(kind), words)
	scan = fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
          from search_items s
         where s.ctid = any(array(select w.item from %[1]s w)) and (s.kind = %[2]s) is true and %[3]s%[4]s
         order by case when (select count(*) from %[1]s) > %[5]d then %[6]s end, s.written_at desc, s.id
         limit %[5]d)`,
		name, store.QuoteLiteral(kind), anyWord, filters, cutoff, searchBM25TextScoreOf("s.text", searchBM25KindIndex(kind)))
	return cte, scan
}
