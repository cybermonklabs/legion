package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/filltest"
)

func (r *seedRun) settleOwedWork(ctx context.Context) error {
	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
	if r.searchItems {
		if err := r.settleSearchItems(ctx); err != nil {
			return err
		}
	}
	if r.taskProgressOwed {
		if err := r.settleTaskProgressOwed(ctx); err != nil {
			return err
		}
	}
	if err := r.checkNoOwedWork(ctx); err != nil {
		return err
	}
	if err := r.checkNoOwedWindows(ctx); err != nil {
		return err
	}
	// kept for one release: decisions-step
	if err := r.checkNoObjectsOwed(ctx); err != nil {
		return err
	}
	if err := r.checkNoIssueAsksOwed(ctx); err != nil {
		return err
	}
	return r.checkKeywordFillCaughtUp(ctx)
}

func (r *seedRun) settleKeywordFill(ctx context.Context) error {
	started := time.Now()
	if err := filltest.ToHorizonUnpaced(ctx, r.database, events.NewHorizon(r.database.Pool), r.form); err != nil {
		return fmt.Errorf("run the keyword fill: %w", err)
	}
	cursor, newest, err := r.keywordFillStanding(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "  keyword fill cursor at event %d of %d in %s\n", cursor, newest, time.Since(started).Round(time.Millisecond))
	return nil
}

const keywordFillCursorAndNewest = `
	select coalesce((select event_id from search_text_versions_fill where id = 1), 0),
	       coalesce((select max(id) from events), 0)`

func (r *seedRun) keywordFillStanding(ctx context.Context) (cursor, newest int64, err error) {
	if err := r.database.Pool.QueryRow(ctx, keywordFillCursorAndNewest).Scan(&cursor, &newest); err != nil {
		return 0, 0, fmt.Errorf("read the keyword fill's cursor and the newest event: %w", err)
	}
	return cursor, newest, nil
}

func (r *seedRun) checkKeywordFillCaughtUp(ctx context.Context) error {
	cursor, newest, err := r.keywordFillStanding(ctx)
	if err != nil {
		return err
	}
	if cursor < newest {
		return fmt.Errorf("the keyword fill is behind: search_text_versions_fill's cursor stands at event %d and the newest event is %d, so a server would fill the keyword table over the seeded log after its boot (checkKeywordFillCaughtUp)",
			cursor, newest)
	}
	return nil
}

// kept for one release: decisions-step
func (r *seedRun) checkNoObjectsOwed(ctx context.Context) error {
	owed, err := graphcensus.ObjectsOwed(ctx, r.database)
	if err != nil {
		return fmt.Errorf("ask graphcensus.ObjectsOwed whether the seed left a row with no node: %w", err)
	}
	if owed {
		return errors.New("the seed left the object backfill owed: graphcensus.ObjectsOwed answers true, so an issue, a document, an ask or a message has no node, and a server's boot would run graphcensus.BackfillObjects over the seeded rows before it served")
	}
	return nil
}

// issueAsksOwed counts the issues whose asks a server's ask repair (usecases.RunIssueAskRepair) would
// act on.
func issueAsksOwed(ctx context.Context, database *store.Store) (closedWithOpen, openWithWithdrawn int, err error) {
	if err = database.Pool.QueryRow(ctx, `
	select (select count(*) from issues i where `+usecases.ClosedIssueHoldingOpenAsk+`),
	       (select count(*) from issues i where `+usecases.OpenIssueHoldingWithdrawnAsk+`)
`).Scan(&closedWithOpen, &openWithWithdrawn); err != nil {
		return 0, 0, fmt.Errorf("count the issues whose asks a repair would withdraw or restore: %w", err)
	}
	return closedWithOpen, openWithWithdrawn, nil
}

func (r *seedRun) checkNoIssueAsksOwed(ctx context.Context) error {
	closedWithOpen, openWithWithdrawn, err := issueAsksOwed(ctx, r.database)
	if err != nil {
		return fmt.Errorf("ask issueAsksOwed whether the seed left an issue whose asks a repair would withdraw or restore: %w", err)
	}
	if closedWithOpen > 0 || openWithWithdrawn > 0 {
		return fmt.Errorf("the seed left asks a server's repair would act on: issueAsksOwed counts %d closed issues holding an open ask and %d open issues holding a withdrawn ask, so a server's ask repair (usecases.RunIssueAskRepair) would act on them while it served",
			closedWithOpen, openWithWithdrawn)
	}
	return nil
}

func (r *seedRun) settleSearchItems(ctx context.Context) error {
	var total int
	if err := r.database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&total); err != nil {
		return fmt.Errorf("count the items owed a search table row: %w", err)
	}
	started := time.Now()
	for done := 0; ; {
		var batch store.SearchItemsBatch
		if err := r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			batch, err = store.DrainSearchItemsQueueIn(ctx, tx, r.form, r.fileText, store.SearchItemsAsk{Rows: store.SearchItemsQueueBatch, Files: store.SearchItemsQueueBatch})
			return err
		}); err != nil {
			return fmt.Errorf("drain the search items queue after %d of its %d rows: %w", done, total, err)
		}
		done += batch.Taken
		r.progress("search items queue rows", done, total, started)
		if !batch.More {
			fmt.Fprintf(r.out, "  search items queue rows %d in %s\n", done, time.Since(started).Round(time.Millisecond))
			return nil
		}
	}
}

const taskProgressOwedSettled = `
	delete from task_progress_owed o
	where not exists (select 1 from issues i where i.key = o.issue_key and ` + docs.TaskProgressDrift + `)`

func (r *seedRun) settleTaskProgressOwed(ctx context.Context) error {
	started := time.Now()
	tag, err := r.database.Pool.Exec(ctx, taskProgressOwedSettled)
	if err != nil {
		return fmt.Errorf("settle the issues owed their task count: %w", err)
	}
	fmt.Fprintf(r.out, "  task progress owed rows settled %d in %s\n", tag.RowsAffected(), time.Since(started).Round(time.Millisecond))
	return nil
}

const owedWorkCounts = `
	select (select count(*) from document_block_versions where version is null),
	       (select count(*) from block_grammar_owed),
	       (select count(*) from comment_block_state where owed_at is not null)
	         + (select count(*) from message_block_state where owed_at is not null)
	         + (select count(*) from ask_block_state where owed_at is not null),
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null)`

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

const staleExcerptCountsBeforeFreshness = `
	select (select count(*) from refs r
	         where r.from_kind = 'artifact'
	           and r.excerpt_version < (select coalesce(max(v.number), 0) from artifact_versions v
	                                     where v.artifact_id = r.from_id::uuid)),
	       0`

const searchItemsOwed = `select count(*) from search_items_queue`

const taskProgressOwedIssues = `select count(distinct issue_key) from task_progress_owed`

func (r *seedRun) checkNoOwedWork(ctx context.Context) error {
	var blocks, grammar, items, excerpts, stale, staleDocuments, search, tasks int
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
	if r.taskProgressOwed {
		if err := r.database.Pool.QueryRow(ctx, taskProgressOwedIssues).Scan(&tasks); err != nil {
			return fmt.Errorf("count the issues owed their task count: %w", err)
		}
	}
	if blocks|grammar|items|excerpts|stale|staleDocuments|search|tasks != 0 {
		return fmt.Errorf("the seed left owed work: %d documents owed a block index, %d bodies owed a grammar pass, %d items owed a block index, %d mentions owed an excerpt, %d mentions holding an excerpt older than their document's latest version that would be owed again, %d documents holding a mention whose excerpt freshness is behind their latest version, %d items owed a search table row and %d issues owed their task count",
			blocks, grammar, items, excerpts, stale, staleDocuments, search, tasks)
	}
	return nil
}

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

func (r *seedRun) vacuum(ctx context.Context) error {
	connection, err := r.database.Pool.Dedicated(ctx, "dispatch-seed-vacuum")
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = connection.Close(closeCtx)
	}()
	_, err = connection.Exec(ctx, `vacuum (analyze)`)
	return err
}
