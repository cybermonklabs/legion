package main

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// settleOwedWork leaves the database in the state a settled system is in: nothing a Dispatch
// server starts up and drains. The writers the seed calls settle most of it as they run -
// refs.PlanBlocks's plan records the document's blocks at its latest version once the seed runs
// it, refs.IndexItem clears each item's owed_at and stores its body_sha256, and
// refs.WriteDocumentWindows and refs.WriteItemWindows write the windows those blocks stand in,
// which no write of this build writes for itself any more (INFRA-988) - and this settles what
// is left, then proves the invariant rather than trusting it.
//
// A server that drained owed work would rewrite the seeded rows: its boot's document_search fill
// (store.FillDocumentSearch) would rewrite every document's document_search row and so queue
// every document for the search table again, RunBlockIndexReconciliation would reindex every
// document, RunTaskProgressReconciliation would count every issue again,
// RunReferenceExcerptReconciliation would rewrite every mention's excerpt and
// RunSearchItemsIndex would build the search table's term statistics and take every seeded
// event again. A before-and-after measurement taken across that churn would be two readings of
// two data sets.
func (r *seedRun) settleOwedWork(ctx context.Context) error {
	// The block-grammar queue holds one row for every body the seed wrote that names a block
	// (`#b-`), which the seed has already indexed: the grammar sweep would find nothing to
	// change in them.
	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
	// The related-terms refresh queue (20261101182508, filled by 20261101182522's triggers on
	// the seed's own inserts and on settleDocumentSearchFill's rewrites) needs no truncation
	// here: buildTermStatistics empties it. Every project starts with no search_term_totals row,
	// so each takes a full build, whose `drained` CTE deletes the queue rows its snapshot saw. A
	// truncate added here would only duplicate that drain.
	//
	// The document_search fill runs before the search table's drain: each row it rewrites queues
	// its document in search_items_queue, which the drain empties.
	if err := r.settleDocumentSearchFill(ctx); err != nil {
		return err
	}
	if r.searchItems {
		if err := r.settleSearchItems(ctx); err != nil {
			return err
		}
		if err := r.settleSearchItemsStatistics(ctx); err != nil {
			return err
		}
	}
	if err := r.checkNoOwedWork(ctx); err != nil {
		return err
	}
	return r.checkNoOwedWindows(ctx)
}

// settleDocumentSearchFill runs the boot's own document_search fill (store.FillDocumentSearch),
// which 20261101182501's record, document_search_backfill, owes on a database the migrations
// made, and so leaves that record as a deployment's boot leaves it once the fill has run: its
// cursor on the last document with markdown, and done. 20261101182454's trigger wrote each
// seeded document's row as the seed wrote its versions, so the fill writes every row again with
// the values it holds, since its guard (`where excluded.number >= document_search.number`) takes
// an equal number. Each of those writes fires 20261201082432's trigger, which queues the document
// for the search table (settleSearchItems drains it), and 20261101182522's, which queues its
// terms for the related-terms refresh (buildTermStatistics empties it). A server whose boot found
// the record not done would make those writes, and fill those queues, itself.
func (r *seedRun) settleDocumentSearchFill(ctx context.Context) error {
	started := time.Now()
	written, err := r.database.FillDocumentSearch(ctx)
	if err != nil {
		return fmt.Errorf("run the document_search fill: %w", err)
	}
	fmt.Fprintf(r.out, "  document_search fill rows %d in %s\n", written, time.Since(started).Round(time.Millisecond))
	return nil
}

// settleSearchItems drains search_items_queue, which 20261201082432's triggers filled with a row
// for each item the seed wrote and each write to one, into search_items, with the batch of the
// release before's worker (store.DrainSearchItemsQueue), which reads and writes each item's row
// from the live tables as this build's worker does: until a batch takes fewer rows than a full
// one (store.SearchItemsQueueBatch). So the search table holds the row of every searchable item,
// and a server started on the seeded database finds the queue empty. That batch moves no term
// statistics, which settleSearchItemsStatistics then builds. The fill finds nothing either: the
// migration that made the fill's record ran on the empty database, which holds no searchable
// item, and recorded the fill done (20261201082431).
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

// settleSearchItemsStatistics leaves the search table's term statistics and its worker's cursor
// as a server's worker leaves them once caught up, after the queue's drain (settleSearchItems),
// whose batch, the release before's, moves no statistics: it runs the fill to its end
// (store.FillSearchItems, done already on a database whose migration found no item, so a read of
// its record), builds every project's statistics from the table (store.RebuildSearchItemsTerms,
// each project in the order searchTermStatsProjects reads them), and moves the worker's cursor to
// the event log's safe horizon (store.MoveSearchItemsCursorToHorizon): nothing writes while the
// seed settles, so every seeded event's write is in the table, and a server started on the
// seeded database takes none of them again and builds no project's statistics. A schema without
// the cursor (store.SearchItemsCursorPresent, 20261202123349), one migrated from a release before
// that migration, has no statistics to settle.
func (r *seedRun) settleSearchItemsStatistics(ctx context.Context) error {
	present, err := r.database.SearchItemsCursorPresent(ctx)
	if err != nil {
		return err
	}
	if !present {
		return nil
	}
	started := time.Now()
	if _, err := r.database.FillSearchItems(ctx); err != nil {
		return fmt.Errorf("run the search items fill: %w", err)
	}
	projects, err := searchTermStatsProjects(ctx, r.database.Pool)
	if err != nil {
		return fmt.Errorf("list the projects whose search table statistics to build: %w", err)
	}
	for _, project := range projects {
		if err := r.database.RebuildSearchItemsTerms(ctx, project); err != nil {
			return err
		}
	}
	if err := r.database.MoveSearchItemsCursorToHorizon(ctx, events.NewHorizon(r.database.Pool)); err != nil {
		return err
	}
	fmt.Fprintf(r.out, "  search table statistics of %d projects in %s\n", len(projects), time.Since(started).Round(time.Millisecond))
	return nil
}

// owedWorkCounts is five of the counts that must all be zero for the data set to be settled: the
// documents owed a block index, the bodies owed a grammar pass, the items owed a block index,
// the mentions owed an excerpt, and the document_search fill records not done. The third reads
// the three state tables the block index reconciliation reads (docs/block_index.go), an ask's
// parts among them, since every ask is written owed its parts and the seed's own index of them
// is what clears the mark. The fifth is 20261101182501's progress row: a server whose boot reads
// that record not done rewrites every document's document_search row, which queues each document
// for the search table again. The excerpts a server would owe again are counted beside these, by
// the rule of the schema the database carries (staleExcerptCounts,
// staleExcerptCountsBeforeFreshness), the items owed a search table row on a schema that carries
// the search table's queue (searchItemsOwed), and what the block index's window arm is owed with
// that arm's own reads (checkNoOwedWindows).
const owedWorkCounts = `
	select (select count(*) from document_block_versions where version is null),
	       (select count(*) from block_grammar_owed),
	       (select count(*) from comment_block_state where owed_at is not null)
	         + (select count(*) from message_block_state where owed_at is not null)
	         + (select count(*) from ask_block_state where owed_at is not null),
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null),
	       (select count(*) from document_search_backfill where not done)`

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
// which a server's worker would read its item for and write (api.RunSearchItemsIndex). It is a
// statement of its own rather than a count of owedWorkCounts because a schema migrated from the
// release before has no such table (seedRun.searchItems), and a statement that names a table that
// is not there fails whole.
const searchItemsOwed = `select count(*) from search_items_queue`

// checkNoOwedWork holds the database to the counts of owedWorkCounts, to staleExcerptCounts or,
// where the run found no reference_excerpt_freshness (seedRun.excerptFreshness),
// staleExcerptCountsBeforeFreshness, and to searchItemsOwed where the run found the search table's
// queue (seedRun.searchItems).
func (r *seedRun) checkNoOwedWork(ctx context.Context) error {
	var blocks, grammar, items, excerpts, docSearchFill, stale, staleDocuments, search int
	if err := r.database.Pool.QueryRow(ctx, owedWorkCounts).Scan(&blocks, &grammar, &items, &excerpts, &docSearchFill); err != nil {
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
	if blocks|grammar|items|excerpts|docSearchFill|stale|staleDocuments|search != 0 {
		return fmt.Errorf("the seed left owed work: %d documents owed a block index, %d bodies owed a grammar pass, %d items owed a block index, %d mentions owed an excerpt, %d document_search fills not finished, %d mentions holding an excerpt older than their document's latest version that would be owed again, %d documents holding a mention whose excerpt freshness is behind their latest version and %d items owed a search table row",
			blocks, grammar, items, excerpts, docSearchFill, stale, staleDocuments, search)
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
