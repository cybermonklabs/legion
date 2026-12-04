package main

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// settleOwedWork clears the background work that would rewrite seeded rows at boot. The seed
// uses refs.PlanBlocks and refs.IndexItem to index blocks, and refs.WriteDocumentWindows
// and refs.WriteItemWindows to write embedding windows. It drains the remaining queues and
// checks that both builds can start without reindexing the seeded data. A boot that rewrites
// those rows would make the before-and-after measurement read two different data sets.
func (r *seedRun) settleOwedWork(ctx context.Context) error {
	// The block-grammar queue holds one row for every body the seed wrote that names a block
	// (`#b-`), which the seed has already indexed: the grammar sweep would find nothing to
	// change in them.
	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
	documentSearchFill, err := r.database.SettleSeedDocumentSearchFill(ctx)
	if err != nil {
		return err
	}
	// The version trigger writes document_search, and the seed marks its fill done without
	// rewriting those rows. buildTermStatistics drains the related-terms refresh queue after
	// this step; drain the separate search items queue here.
	searchItems, err := r.schemaCarriesSearchItems(ctx)
	if err != nil {
		return err
	}
	if searchItems {
		if err := r.settleSearchItems(ctx); err != nil {
			return err
		}
	}
	if err := r.checkNoOwedWork(ctx, searchItems, documentSearchFill); err != nil {
		return err
	}
	return r.checkNoOwedWindows(ctx)
}

// searchItemsQueueTable answers whether the schema carries search_items_queue (20261201082432),
// read once from the catalogue as buildEverySearchTermStats reads its schema: the measurement
// protocol seeds with --no-migrate a database migrated from the release before, and one before
// 20261201082432 has neither the queue nor the search table it feeds, so nothing is owed there.
const searchItemsQueueTable = `select to_regclass('search_items_queue') is not null`

// schemaCarriesSearchItems answers searchItemsQueueTable.
func (r *seedRun) schemaCarriesSearchItems(ctx context.Context) (bool, error) {
	var present bool
	if err := r.database.Pool.QueryRow(ctx, searchItemsQueueTable).Scan(&present); err != nil {
		return false, fmt.Errorf("look for the search items queue: %w", err)
	}
	return present, nil
}

// settleSearchItems drains search_items_queue, which 20261201082432's triggers filled with a row
// for each item the seed wrote and each write to one, into search_items, with the server's own
// batch (store.DrainSearchItemsQueue): until a batch takes fewer rows than a full one
// (store.SearchItemsQueueBatch), as the server's worker drains it. So the search table holds the
// row of every searchable item, as the server's batch reads and writes it, and a server started
// on the seeded database finds the queue empty. Its fill finds nothing either: the migration that
// made the fill's record ran on the empty database, which holds no searchable item, and recorded
// the fill done (20261201082431).
func (r *seedRun) settleSearchItems(ctx context.Context) error {
	var total int
	if err := r.database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&total); err != nil {
		return fmt.Errorf("count the items owed a search table row: %w", err)
	}
	started := time.Now()
	for done := 0; ; {
		taken, err := r.database.DrainSearchItemsQueue(ctx)
		if err != nil {
			return fmt.Errorf("drain the search items queue after %d of its %d rows: %w", done, total, err)
		}
		done += taken
		r.progress("search items queue rows", done, total, started)
		if taken < store.SearchItemsQueueBatch {
			fmt.Fprintf(r.out, "  search items queue rows %d in %s\n", done, time.Since(started).Round(time.Millisecond))
			return nil
		}
	}
}

// owedWorkCounts counts the unsettled work in tables every seed schema has.
// The item count reads the same three state tables as block index reconciliation.
// refs.MarkStaleExcerpts queues mentions whose excerpt version is below the document's latest.
const owedWorkCounts = `
	select (select count(*) from document_block_versions where version is null),
	       (select count(*) from block_grammar_owed),
	       (select count(*) from comment_block_state where owed_at is not null)
	         + (select count(*) from message_block_state where owed_at is not null)
	         + (select count(*) from ask_block_state where owed_at is not null),
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null),
	       (select count(*) from refs r
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < (select coalesce(max(v.number), 0) from artifact_versions v
	                                     where v.artifact_id = r.from_id::uuid))`

// searchItemsOwed counts the rows a search items worker would write. It is a separate query
// because a measurement database can lack search_items_queue.
const searchItemsOwed = `select count(*) from search_items_queue`

// checkNoOwedWork checks for unfinished work that either measurement build would pick up.
func (r *seedRun) checkNoOwedWork(ctx context.Context, searchItems bool, docSearchFill int) error {
	var blocks, grammar, items, excerpts, stale, search int
	if err := r.database.Pool.QueryRow(ctx, owedWorkCounts).Scan(&blocks, &grammar, &items, &excerpts, &stale); err != nil {
		return fmt.Errorf("count the owed work: %w", err)
	}
	if searchItems {
		if err := r.database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&search); err != nil {
			return fmt.Errorf("count the items owed a search table row: %w", err)
		}
	}
	if blocks|grammar|items|excerpts|stale|docSearchFill|search != 0 {
		return fmt.Errorf("the seed left owed work: %d documents owed a block index, %d bodies owed a grammar pass, %d items owed a block index, %d mentions owed an excerpt, %d mentions holding an excerpt older than their document's latest version, %d document_search fills not finished and %d items owed a search table row",
			blocks, grammar, items, excerpts, stale, docSearchFill, search)
	}
	return nil
}

// checkNoOwedWindows proves that the block-index tick's window arm has nothing to do, asked
// with that arm's own reads rather than with a copy of their predicates
// (docs.Service.windowDrift). No write of this build writes an owner's embedding windows any
// more - a version write records a document's blocks and an item's write its own, each leaving
// the windows to that arm (INFRA-988) - so the seed writes them itself
// (refs.WriteDocumentWindows, refs.WriteItemWindows) and this is what says it wrote every one
// of them.
func (r *seedRun) checkNoOwedWindows(ctx context.Context) error {
	documents, err := refs.DocumentsOwedWindows(ctx, r.database.Pool, "", 1)
	if err != nil {
		return fmt.Errorf("list the documents owed their windows: %w", err)
	}
	if len(documents) > 0 {
		return fmt.Errorf("the seed left document %s owed its embedding windows", documents[0])
	}
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		items, err := refs.ItemsOwedWindows(ctx, r.database.Pool, kind, "", 1)
		if err != nil {
			return fmt.Errorf("list the %ss owed their windows: %w", kind, err)
		}
		if len(items) > 0 {
			return fmt.Errorf("the seed left %s %s owed its embedding windows", kind, items[0])
		}
	}
	return nil
}

// vacuum ends the run with `vacuum (analyze)`, not `analyze`. A freshly loaded table has no
// all-visible pages, so the planner avoids an index-only scan on it however good the statistics
// are, and a measurement taken there would read a plan production never chooses.
func (r *seedRun) vacuum(ctx context.Context) error {
	connection, err := r.database.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer connection.Release()
	_, err = connection.Exec(ctx, `vacuum (analyze)`)
	return err
}
