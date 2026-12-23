package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func (r *seedRun) settleOwedWork(ctx context.Context) error {
	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
	if err := r.settleOwedIssueTexts(ctx); err != nil {
		return err
	}
	if r.issueSearchOwed {
		if err := r.settleOwedIssueSearch(ctx); err != nil {
			return err
		}
	}
	if err := r.settleDocumentSearchFill(ctx); err != nil {
		return err
	}
	// The builds the seed's versions owe their documents' search chunks run after that fill: each
	// swaps a state at its document_search row's version, which queues nothing.
	if r.documentSearchOwed {
		if err := r.settleOwedDocumentSearch(ctx); err != nil {
			return err
		}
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
	if err := r.checkNoOwedIssueTexts(ctx); err != nil {
		return err
	}
	if err := r.checkNoOwedWindows(ctx); err != nil {
		return err
	}
	if err := checkSeededHistories(ctx, r.database, r.plan.documentIDs()); err != nil {
		return err
	}
	// kept for one release: decisions-step
	if err := r.checkNoAsksOwed(ctx); err != nil {
		return err
	}
	if err := r.checkNoIssueAsksOwed(ctx); err != nil {
		return err
	}
	return r.checkKeywordFillCaughtUp(ctx)
}

func (r *seedRun) settleKeywordFill(ctx context.Context) error {
	started := time.Now()
	if err := textversions.FillToHorizonUnpaced(ctx, r.database, events.NewHorizon(r.database.Pool), r.form); err != nil {
		return fmt.Errorf("run the keyword fill: %w", err)
	}
	cursor, newest, err := r.keywordFillStanding(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "  keyword fill cursor at event %d of %d in %s\n", cursor, newest, time.Since(started).Round(time.Millisecond))
	return nil
}

func (r *seedRun) seededIssueKeys() []string {
	keys := make([]string, len(r.plan.issues))
	for index, issue := range r.plan.issues {
		keys[index] = issue.Key
	}
	return keys
}

func (p *seedPlan) documentIDs() []string {
	ids := make([]string, len(p.documents))
	for index, document := range p.documents {
		ids[index] = document.ID
	}
	return ids
}

const documentHistoryDrift = `
	with documents as (select unnest($1::uuid[]) as id)
	select
	  (select count(*) from documents d
	    where (select count(*) from doc_updates u where u.artifact_id = d.id) <> 1
	       or not exists (select 1 from doc_updates u
	                       where u.artifact_id = d.id and u.version = $2::bigint and u.content_changed)),
	  (select count(*) from documents d
	    where not exists (select 1 from artifact_versions v where v.artifact_id = d.id)
	       or exists (select 1 from artifact_versions v
	                   where v.artifact_id = d.id
	                     and v.doc_update_version <> case
	                           when v.number = (select max(m.number) from artifact_versions m where m.artifact_id = d.id)
	                           then $2::bigint else 0 end)),
	  (select count(*) from documents d
	    where exists (select 1 from doc_settlements_pending p where p.artifact_id = d.id)
	       or exists (select 1 from doc_compaction_owed o where o.artifact_id = d.id)
	       or exists (select 1 from doc_checkpoints c where c.artifact_id = d.id)
	       or exists (select 1 from doc_snapshots s where s.artifact_id = d.id))`

func checkSeededHistories(ctx context.Context, database *store.Store, ids []string) error {
	var updates, cursors, owed int
	if err := database.Pool.QueryRow(ctx, documentHistoryDrift, ids, documentHistoryVersion).Scan(&updates, &cursors, &owed); err != nil {
		return fmt.Errorf("count the documents whose history is not the seed's: %w", err)
	}
	if updates|cursors|owed != 0 {
		return fmt.Errorf("of %d documents, %d hold other doc_updates rows than the one update the seed writes, %d record another doc_update_version than that update's on their latest version or one on an older version, and %d hold a pending settlement, a compaction, a checkpoint or a snapshot",
			len(ids), updates, cursors, owed)
	}
	return nil
}

func (r *seedRun) settleOwedIssueTexts(ctx context.Context) error {
	if !r.issueOwed {
		return nil
	}
	keys := r.seededIssueKeys()
	return r.inBatches(ctx, "owed issue texts", len(keys), batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		rows, err := tx.Query(ctx, `
			select issue_key from embeddings_issue_owed where issue_key = any($1::text[]) order by issue_key for update`, keys[from:to])
		if err != nil {
			return fmt.Errorf("lock the seeded issues' owed rows: %w", err)
		}
		owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("lock the seeded issues' owed rows: %w", err)
		}
		if len(owed) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			select embeddings_enqueue('issue', i.key, issue_embedding_text(i.title, issue_embedding_spec(i.key)))
			from issues i where i.key = any($1::text[]) order by i.key`, owed); err != nil {
			return fmt.Errorf("write the seeded issues' owed texts: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from embeddings_issue_owed where issue_key = any($1::text[])`, owed); err != nil {
			return fmt.Errorf("clear the seeded issues' owed rows: %w", err)
		}
		return nil
	})
}

func (r *seedRun) checkNoOwedIssueTexts(ctx context.Context) error {
	if !r.issueOwed {
		return nil
	}
	var owed int
	if err := r.database.Pool.QueryRow(ctx, `select count(*) from embeddings_issue_owed where issue_key = any($1::text[])`,
		r.seededIssueKeys()).Scan(&owed); err != nil {
		return fmt.Errorf("count the seeded issues owed their embedding text: %w", err)
	}
	if owed != 0 {
		return fmt.Errorf("the seed left %d issues owed their embedding text (embeddings_issue_owed)", owed)
	}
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
func (r *seedRun) checkNoAsksOwed(ctx context.Context) error {
	owed, err := graphcensus.AsksOwed(ctx, r.database)
	if err != nil {
		return fmt.Errorf("ask graphcensus.AsksOwed whether the seed left an ask or a follower naming no node: %w", err)
	}
	if owed {
		return errors.New("the seed left the asks backfill owed: graphcensus.AsksOwed answers true, so an ask, an ask follower or an object of the store names no node, and a server's boot would run graphcensus.BackfillAsks over the seeded rows before it served")
	}
	return nil
}

func (r *seedRun) checkNoIssueAsksOwed(ctx context.Context) error {
	closedWithOpen, openWithWithdrawn, err := api.IssueAsksOwed(ctx, r.database)
	if err != nil {
		return fmt.Errorf("ask api.IssueAsksOwed whether the seed left an issue whose asks a repair would withdraw or restore: %w", err)
	}
	if closedWithOpen > 0 || openWithWithdrawn > 0 {
		return fmt.Errorf("the seed left asks a server's repair would act on: api.IssueAsksOwed counts %d closed issues holding an open ask and %d open issues holding a withdrawn ask, so a server's ask repair (api.RunIssueAskRepair) would act on them while it served",
			closedWithOpen, openWithWithdrawn)
	}
	return nil
}

func (r *seedRun) settleDocumentSearchFill(ctx context.Context) error {
	started := time.Now()
	written, err := r.database.FillDocumentSearch(ctx, r.form)
	if err != nil {
		return fmt.Errorf("run the document_search fill: %w", err)
	}
	fmt.Fprintf(r.out, "  document_search fill rows %d in %s\n", written, time.Since(started).Round(time.Millisecond))
	return nil
}

func (r *seedRun) settleSearchItems(ctx context.Context) error {
	var total int
	if err := r.database.Pool.QueryRow(ctx, searchItemsOwed).Scan(&total); err != nil {
		return fmt.Errorf("count the items owed a search table row: %w", err)
	}
	started := time.Now()
	for done := 0; ; {
		taken, more, err := r.database.DrainSearchItemsQueue(ctx, r.form)
		if err != nil {
			return fmt.Errorf("drain the search items queue after %d of its %d rows: %w", done, total, err)
		}
		done += taken
		r.progress("search items queue rows", done, total, started)
		if !more {
			fmt.Fprintf(r.out, "  search items queue rows %d in %s\n", done, time.Since(started).Round(time.Millisecond))
			return nil
		}
	}
}

func (r *seedRun) settleOwedIssueSearch(ctx context.Context) error {
	started := time.Now()
	for done := 0; ; {
		written, more, err := r.database.WriteOwedIssueSearch(ctx)
		if err != nil {
			return fmt.Errorf("write the owed issue search after %d rows: %w", done, err)
		}
		done += written
		if !more && written == 0 {
			fmt.Fprintf(r.out, "  owed issue search rows %d in %s\n", done, time.Since(started).Round(time.Millisecond))
			return nil
		}
	}
}

func (r *seedRun) settleOwedDocumentSearch(ctx context.Context) error {
	started := time.Now()
	for swapped := 0; ; {
		build, err := r.database.BuildOwedDocumentSearch(ctx)
		if err != nil && !errors.Is(err, store.ErrDocumentSearchBusy) {
			return fmt.Errorf("build the owed document search after %d swaps: %w", swapped, err)
		}
		if build.Swapped {
			swapped++
		}
		if build.Claimed {
			continue
		}
		var left int
		if err := r.database.Pool.QueryRow(ctx, `select count(*) from document_search_owed`).Scan(&left); err != nil {
			return fmt.Errorf("count the owed document search builds: %w", err)
		}
		if left == 0 {
			fmt.Fprintf(r.out, "  owed document search swaps %d in %s\n", swapped, time.Since(started).Round(time.Millisecond))
			return nil
		}
		if err := clock.Real().Sleep(ctx, time.Second); err != nil {
			return err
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
	       (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null),
	       (select count(*) from document_search_backfill where not done)`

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
	var blocks, grammar, items, excerpts, docSearchFill, stale, staleDocuments, search, tasks int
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
	if r.taskProgressOwed {
		if err := r.database.Pool.QueryRow(ctx, taskProgressOwedIssues).Scan(&tasks); err != nil {
			return fmt.Errorf("count the issues owed their task count: %w", err)
		}
	}
	if blocks|grammar|items|excerpts|docSearchFill|stale|staleDocuments|search|tasks != 0 {
		return fmt.Errorf("the seed left owed work: %d documents owed a block index, %d bodies owed a grammar pass, %d items owed a block index, %d mentions owed an excerpt, %d document_search fills not finished, %d mentions holding an excerpt older than their document's latest version that would be owed again, %d documents holding a mention whose excerpt freshness is behind their latest version, %d items owed a search table row and %d issues owed their task count",
			blocks, grammar, items, excerpts, docSearchFill, stale, staleDocuments, search, tasks)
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
	connection, err := r.database.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer connection.Release()
	_, err = connection.Exec(ctx, `vacuum (analyze)`)
	return err
}
