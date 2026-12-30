package core

import (
	"context"
	"fmt"
	"math/bits"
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

func (p SearchParameters) readsAuthorItems() bool {
	if p.matched == nil {
		return false
	}
	if len(SearchIndexedKinds)-bits.OnesCount8(uint8(p.Kinds.candidateKinds())) == 1 {
		return *p.matched <= searchBM25ConditionCutoff
	}
	return *p.matched <= searchTotalCap
}

func countAuthorFirst(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, deadline time.Time) (*int64, error) {
	if !parameters.countsAuthorFirst() {
		return nil, nil
	}
	return countMatched(ctx, tx, parameters, engine, deadline)
}

func searchBM25AuthorFirst(kind, anyWord, filters, author, must, ordered string, cutoff int) (cte, scan string) {
	words := fmt.Sprintf(`case when %[1]s = '' then %[2]s else %[2]s && %[1]s::tsquery end`, must, searchBM25AnyWord("$1"))
	authored := fmt.Sprintf(`s.ctid = any(array(select w.item from public.%[1]s(%[2]s, %[3]s, %[4]s) w
                             where %[2]s <> '' and numnode(plainto_tsquery('english', $1)) > 0))`,
		searchAuthorWordsFunction, author, store.QuoteLiteral(kind), words)
	return searchBM25MatchesFirst("author_"+kind, author+" <> ''", authored, kind, anyWord, filters, "("+ordered+")", cutoff)
}
