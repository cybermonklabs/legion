package searchkit

import (
	"context"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

const searchAuthorWordsFunction = "search_author_words"

var searchAuthorCountScan, searchAuthorCountReset = func() (set, reset []string) {
	reset = []string{searchCountWorkMemReset}
	for _, setting := range searchBM25PlanSettings {
		set = append(set, "set local "+setting.name+" to default")
		reset = append(reset, "set local "+setting.name+" = "+setting.value)
	}
	return append(set, searchCountWorkMem, core.SearchCustomPlans), reset
}()

func (p SearchParameters) countsAuthorFirst() bool {
	return p.Author != "" && !p.missingIndexes.Has(store.SearchAuthorIndex) && !p.missingIndexes.Has(searchBM25CountIndex)
}

func (p SearchParameters) readsAuthorItems(matched *int64) bool {
	if matched == nil {
		return false
	}
	if len(SearchIndexedKinds)-bits.OnesCount8(uint8(p.Kinds.candidateKinds())) == 1 {
		return *matched <= searchBM25ConditionCutoff
	}
	return *matched <= searchTotalCap
}

func searchBM25AuthorFilter(p searchBM25Params) string {
	return `(` + searchParam(p.author) + ` = '' or ` + searchBM25IsAuthors(p) + `)`
}

func searchBM25IsAuthors(p searchBM25Params) string {
	return `s.author->>'id' = ` + searchParam(p.author)
}

const searchNobodysItem = ` or s.author->>'id' is null and s.author->>'id' = ''`

func searchBM25AuthorCount(count string, p searchBM25Params) string {
	dated := searchBM25WrittenIn(p, searchBM25Dated)
	return strings.NewReplacer(searchBM25AuthorFilter(p), `(`+searchBM25IsAuthors(p)+searchNobodysItem+`)`,
		dated, dated+searchBM25WrittenIn(p, "s.kind = 'issue' or s.written_at")).Replace(count)
}

func countAuthorFirst(ctx context.Context, tx pgx.Tx, parameters SearchParameters, engine searchEngine, deadline time.Time) (*int64, error) {
	if !parameters.countsAuthorFirst() {
		return nil, nil
	}
	matched, err := countMatched(ctx, tx, parameters, engine)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(parameters.boundClock().Now()))); err != nil {
		return nil, err
	}
	return matched, nil
}

func searchBM25AuthorFirst(kind, anyWord, filters, author, must, ordered string, cutoff int) (cte, scan string) {
	return searchBM25AuthorMatches(kind, anyWord, filters, author, must, cutoff+1), SearchBM25MatchesOrScan("author_"+kind, author+" <> ''", "("+ordered+")", cutoff)
}

func searchBM25AuthorMatches(kind, anyWord, filters, author, must string, limit int) string {
	words := fmt.Sprintf(`case when %[1]s = '' then %[2]s else %[2]s && %[1]s::tsquery end`, must, searchBM25AnyWord("$1"))
	authored := fmt.Sprintf(`s.ctid = any(array(select w.item from public.%[1]s(%[2]s, %[3]s, %[4]s) w
                             where %[2]s <> '' and numnode(plainto_tsquery('english', $1)) > 0))`,
		searchAuthorWordsFunction, author, store.QuoteLiteral(kind), words)
	return SearchBM25Matching("author_"+kind, authored, kind, anyWord, filters, strconv.Itoa(limit))
}
