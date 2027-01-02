package core

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

const (
	searchKeywordListBatchMargin = 1.25
	searchKeywordListBatchMost   = 100000
)

var searchKeywordListRowsHeldSQL = `select counted.here, counted.everywhere
  from (select 1 as part, coalesce(sum(held.items) filter (where held.project_key = any($2::text[])), 0)::bigint as here, sum(held.items)::bigint as everywhere
          from search_word_counts held
         where held.word = any(tsvector_to_array(to_tsvector('english', $1))) and ` + access.ProjectClause("held.project_key", "$3") + `
         group by held.word
         union all
        select 2, coalesce(sum(kept.items) filter (where kept.project_key = any($2::text[])), 0)::bigint, coalesce(sum(kept.items), 0)::bigint
          from search_word_projects kept
         where ` + access.ProjectClause("kept.project_key", "$3") + `) counted
 order by counted.part, counted.everywhere`

type searchKeywordListRowsHeld struct{ here, everywhere int64 }

func searchKeywordListBatchOf(rows int) string {
	return "set local pg_textsearch.default_limit = " + strconv.Itoa(min(rows, searchKeywordListBatchMost))
}

func (p SearchParameters) keywordListBatchRows(path searchBM25Path, engine searchEngine, depths searchKeywordListDepths) int {
	switch {
	case !p.countedBatch:
		return 0
	case depths.batched:
		return depths.scan
	case p.lists == searchOneKeywordList && path == searchBM25Narrow && p.namesProjects() && engine.parts() == searchWordsAlone && p.keywordListFirstBatch() == "":
		return depths.kindScan
	}
	return 0
}

func (p SearchParameters) keywordListBatch(ctx context.Context, tx pgx.Tx, engine searchEngine, wanted int, until time.Time) (int, error) {
	if !p.namesProjects() {
		return searchKeywordListBatchFor(wanted, nil), nil
	}
	rows, err := tx.Query(ctx, searchKeywordListRowsHeldSQL, engine.ranked, p.readableProjects(), access.VisibilityArgument(p.Viewer))
	if err != nil {
		return 0, fmt.Errorf("read how many rows hold each word of the search: %w", err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (one searchKeywordListRowsHeld, err error) {
		err = row.Scan(&one.here, &one.everywhere)
		return one, err
	})
	if err != nil {
		return 0, fmt.Errorf("read how many rows hold each word of the search: %w", err)
	}
	return searchKeywordListBatchFor(wanted, held), setSearchRemainingBound(ctx, tx, p, until, 0)
}

// searchKeywordListBatchFor is how many of the best rows of every readable project hold about wanted
// rows of the search's projects. The rarest word weighs most in a score, so the best rows are first those that
// hold it, then those of the next word. The last of held counts all readable rows, whose share the
// best rows never need less than.
func searchKeywordListBatchFor(wanted int, held []searchKeywordListRowsHeld) int {
	rows, left := 0.0, float64(wanted)
	for _, word := range held {
		if here := float64(word.here); here >= left {
			rows, left = rows+left*float64(word.everywhere)/here, 0
			break
		}
		rows, left = rows+float64(word.everywhere), left-float64(word.here)
	}
	if len(held) == 0 {
		rows = left
	} else if all := held[len(held)-1]; all.here > 0 {
		rows = max(rows, float64(wanted)*float64(all.everywhere)/float64(all.here))
	}
	return int(math.Ceil(min(rows*searchKeywordListBatchMargin, searchKeywordListBatchMost)))
}
