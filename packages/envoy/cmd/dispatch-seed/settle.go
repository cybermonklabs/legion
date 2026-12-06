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
	if err := r.database.SettleSeedDocumentSearchFill(ctx); err != nil {
		return err
	}
	// The version trigger writes document_search, and the seed marks its fill done without
	// rewriting those rows. buildTermStatistics drains the related-terms refresh queue after
	// this step; drain the separate search items queue here.
	if r.searchItems {
		if err := r.settleSearchItems(ctx); err != nil {
			return err
		}
	}
	if err := r.checkNoOwedWork(ctx); err != nil {
		return err
	}
	return r.checkNoOwedWindows(ctx)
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

// owedWorkCounts is four of the counts that must all be zero for the data set to be settled: the
// documents owed a block index, the bodies owed a grammar pass, the items owed a block index and
// the mentions owed an excerpt. The third reads the three state tables the block index
// reconciliation reads (docs/block_index.go), an ask's parts among them, since every ask is
// written owed its parts and the seed's own index of them is what clears the mark. The excerpts a
// server would owe again are counted beside these, by the rule of the schema the database carries
// (staleExcerptCounts, staleExcerptCountsBeforeFreshness), the items owed a search table row on a
// schema that carries the search table's queue (searchItemsOwed), and what the block index's
// window arm is owed with that arm's own reads (checkNoOwedWindows).
const owedWorkCounts = `
	select (select count(*) from document_block_versions where version is null),
	       (select count(*) from block_grammar_owed),
	       (select count(*) from comment_block_state where owed_at is not null)
	         + (select count(*) from message_block_state where owed_at is not null)
	         + (select count(*) from ask_block_state where owed_at is not null),
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null)`

// staleExcerptCounts is the excerpt work refs.MarkStaleExcerpts would do on a schema that carries
// reference_excerpt_freshness (20261204150510), the two counts a seed has to be told about: the
// mentions stamped below their document's latest version whose document's freshness is missing or
// below that version too, which it would owe again, and the documents holding a mention whose
// freshness is missing or below their latest version, whose freshness row it would write. The
// documents with 28 versions make the first the common case for a seed that stamped its excerpts
// at version 1, and the second is the one a seed that stamped them at the latest version but
// recorded no freshness fails on: such a seed owes no mention, and a server's first pass would
// still write the freshness row of every document holding one. Each document's latest version and
// freshness are read through their keys, as MarkStaleExcerpts reads them.
//
// Both counts copy MarkStaleExcerpts' rule (staleExcerptDocumentsQuery, markStaleDocumentStatement)
// as it stood before reference_excerpt_owed (20261205112557), with no read of an owed row. The
// rule now also leaves out a document whose owed row holds its latest version, but the seed writes
// no owed row: it records every document's excerpts at its latest version
// (refs.QueueRecordExcerpts, or recordExcerptsBeforeOwed on a schema with no
// reference_excerpt_owed, which writes the freshness as that does). So this copy still counts
// every mention and document the rule would, and it also runs on a schema that carries
// reference_excerpt_freshness and not reference_excerpt_owed, where a statement naming that table
// would fail whole.
const staleExcerptCounts = `
	select (select count(*) from refs r
	         cross join lateral (select coalesce(max(v.number), 0) as number from artifact_versions v
	                              where v.artifact_id = r.from_id::uuid) latest
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < latest.number
	           and coalesce((select f.version from reference_excerpt_freshness f
	                          where f.artifact_id = r.from_id::uuid), 0) < latest.number),
	       (select count(*) from artifacts a
	         where exists (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text)
	           and coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = a.id), 0)
	               < (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = a.id))`

// staleExcerptCountsBeforeFreshness is staleExcerptCounts on a schema before 20261204150510, which
// has no reference_excerpt_freshness and so names none (a statement that names a table that is not
// there fails whole): by the rule of that release's refs.MarkStaleExcerpts, every mention stamped
// below its document's latest version is owed again, and no document is owed a freshness row,
// since that release keeps none.
const staleExcerptCountsBeforeFreshness = `
	select (select count(*) from refs r
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < (select coalesce(max(v.number), 0) from artifact_versions v
	                                     where v.artifact_id = r.from_id::uuid)),
	       0`

// searchItemsOwed is the items owed a search table row: the rows of search_items_queue, each of
// which a server's worker would read its item for and write (api.RunSearchItemsWorker). It is a
// statement of its own rather than a count of owedWorkCounts because a schema migrated from the
// release before has no such table (seedRun.searchItems), and a statement that names a table that
// is not there fails whole.
const searchItemsOwed = `select count(*) from search_items_queue`

// checkNoOwedWork holds the database to the counts of owedWorkCounts, to staleExcerptCounts or,
// where the run found no reference_excerpt_freshness (seedRun.excerptFreshness),
// staleExcerptCountsBeforeFreshness, and to searchItemsOwed where the run found the search table's
// queue (seedRun.searchItems).
func (r *seedRun) checkNoOwedWork(ctx context.Context) error {
	var blocks, grammar, items, excerpts, stale, staleDocuments, search int
	if err := r.database.Pool.QueryRow(ctx, owedWorkCounts).Scan(&blocks, &grammar, &items, &excerpts); err != nil {
		return fmt.Errorf("count the owed work: %w", err)
	}
	staleCounts := staleExcerptCountsBeforeFreshness
	if r.excerptFreshness {
		staleCounts = staleExcerptCounts
	}
	if err := r.database.Pool.QueryRow(ctx, staleCounts).Scan(&stale, &staleDocuments); err != nil {
		return fmt.Errorf("count the stale excerpts: %w", err)
	}
	if r.searchItems {
		if err := r.database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&search); err != nil {
			return fmt.Errorf("count the items owed a search table row: %w", err)
		}
	}
	if blocks|grammar|items|excerpts|stale|staleDocuments|search != 0 {
		return fmt.Errorf("the seed left owed work: %d documents owed a block index, %d bodies owed a grammar pass, %d items owed a block index, %d mentions owed an excerpt, %d mentions holding an excerpt older than their document's latest version that would be owed again, %d documents holding a mention whose excerpt freshness is behind their latest version and %d items owed a search table row",
			blocks, grammar, items, excerpts, stale, staleDocuments, search)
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
