package core

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchConditionKindsRead = [...]int{searchIssueKind, searchAskKind, searchMessageKind, searchCommentKind, searchDocumentKind}

func searchConditionOfKindSQL(projects searchProjectScope, p searchBM25Params, kind int) string {
	name, most := SearchIndexedKinds[kind], "$"+strconv.Itoa(p.viewer+1)+"::bigint"
	written := ""
	if kind != searchIssueKind {
		written = searchBM25WrittenIn(p, "s.written_at")
	}
	filters := searchBM25FiltersOf(projects, p, "", name)
	if kind == searchCommentKind {
		filters += "\n     and not " + searchBM25StatusItem(p)
	}
	return fmt.Sprintf(`select s.item
  from (select s.kind, s.id, s.project_key, s.issue_key, s.author, s.written_at, s.node_kind, s.node_id, s.ctid::text as item
          from search_items s
         where s.kind = %s
           and %s%s
           and %s
        offset 0) s
 where true%s
 limit %s`, store.QuoteLiteral(name), searchBM25AuthorFilter(p), written, searchConditionOf(projects, p), filters, most)
}

func searchBM25WrittenIn(p searchBM25Params, written string) string {
	filter := `
     and ($` + strconv.Itoa(p.since) + `::timestamptz is null or ` + written + ` >= $` + strconv.Itoa(p.since) + `)`
	if p.until != 0 {
		filter += `
     and ($` + strconv.Itoa(p.until) + `::timestamptz is null or ` + written + ` < $` + strconv.Itoa(p.until) + `)`
	}
	return filter
}

func searchConditionStatusCommentsSQL(projects searchProjectScope, p searchBM25Params) string {
	return `select count(*) from (select 1 ` + searchBM25ProjectedComments(projects, p, "true", searchBM25FiltersOn(projects, 0, p, "")) + `
   where ` + searchBM25MatchesOn(p, "projected.search") + searchBM25ProjectedCondition(p) + `
   limit $` + strconv.Itoa(p.viewer+1) + `::bigint) matched`
}

func (p SearchParameters) conditionRowsByKind(ctx context.Context, tx pgx.Tx, engine searchEngine, asked SearchKinds, deadline time.Time) (searchConditionRows, error) {
	found, counted := searchConditionRows{kinds: []string{}, items: []string{}}, int64(0)
	if err := setSearchConditionScan(ctx, tx, searchConditionScan); err != nil {
		return found, err
	}
	for _, kind := range searchConditionKindsRead {
		name, most := SearchIndexedKinds[kind], int64(searchTotalCap+1)
		if kind == searchDocumentKind {
			most -= counted
		}
		switch {
		case asked&(1<<kind) != 0:
			continue
		case most <= 0:
			found.add(name, "")
			continue
		}
		items, apart, err := p.readableRowsOfKind(ctx, tx, engine, kind, most, deadline)
		if err != nil {
			return found, fmt.Errorf("read the rows of kind %s that meet the search's condition: %w", name, err)
		}
		counted += int64(len(items)) + apart
		if int64(len(items)) == most {
			items = []string{""}
		}
		for _, item := range items {
			found.add(name, item)
		}
		if err := setSearchRemainingBound(ctx, tx, p, deadline, 0); err != nil {
			return found, err
		}
	}
	found.matched = new(min(counted, searchTotalCap+1))
	return found, setSearchConditionScan(ctx, tx, searchConditionScanReset)
}

func (p SearchParameters) readableRowsOfKind(ctx context.Context, tx pgx.Tx, engine searchEngine, kind int, most int64, deadline time.Time) (items []string, apart int64, err error) {
	params, arguments := searchBM25ReadParams(p.conditionWindow()), append(searchBM25CountArguments(p, engine), most)
	rows, err := tx.Query(ctx, searchConditionOfKindSQL(p.projectScope(), params, kind), arguments...)
	if err != nil {
		return nil, 0, err
	}
	if items, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || kind != searchCommentKind {
		return items, 0, err
	}
	if err := setSearchRemainingBound(ctx, tx, p, deadline, 0); err != nil {
		return nil, 0, err
	}
	err = tx.QueryRow(ctx, searchConditionStatusCommentsSQL(p.projectScope(), params), arguments...).Scan(&apart)
	return items, apart, err
}

func setSearchConditionScan(ctx context.Context, tx pgx.Tx, settings []string) error {
	batch := &pgx.Batch{}
	for _, setting := range settings {
		store.QueueExec(batch, "set the settings of the read of a condition", setting)
	}
	return tx.SendBatch(ctx, batch).Close()
}
