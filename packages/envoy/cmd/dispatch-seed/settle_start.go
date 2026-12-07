package main

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	dispatchdelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// A server that starts on a shape's template (dispatch://INFRA-7740/spec R3) first runs, on the
// stored data, every blocking pass cmd/dispatch/main.go runs before it listens (net.Listen), then
// starts every finite fill of stored data among its background work, and an hour's compaction
// sweep from a tick at its start. A server of the production-10x shape held its listen past the
// browser harness's start wait in one of those passes, the decisions step's backfill, and every
// fill left owed runs against each fresh clone a measure starts. So a --counts seed runs each of
// them itself, through the server's own API and in main.go's order (startSteps), and compacts every
// document the sweep would fold: a server started on its database finds none of that work owed.

// shapeTextTreeCursor is the cursor the seed opens its display tree fill at
// (texttreefill.FillThrough): past both the seed's span (baseTime, seedSpan), whose rows it dates
// by its own clock, and the database's now(), at which the document service dates its own, so
// every stored text the seed writes is before it, and two seeds of one counts file write one
// text_tree_rebuild row.
var shapeTextTreeCursor = time.Date(2099, time.January, 1, 0, 0, 0, 0, time.UTC)

// seedSigningKey is the key the people store's refresh-token seal is derived from
// (store.NewPgPeopleStore requires one). The seed seals no token: it builds the store only for its
// retirement of the tokens stored in plain text (RetirePlainRefreshTokens), which reads them as
// they are stored.
const seedSigningKey = "dispatch-seed"

// startPass is one pass of a server's start that the seed runs: its name, the server's own call
// it is, and what it does, answering the rows it moved, filled, restored, rewrote or changed.
type startPass struct {
	name string
	run  func(context.Context) (int64, error)
}

// startSteps are the steps that leave the seeded database as a server's start leaves it, after
// every row of the shape is written: the blocking passes before the listen (serverStartPasses),
// the finite fills (initialFills), the owed work the default data set settles too
// (settleShapeOwedWork), whose drains take what the passes and the fills queued, and the
// compaction of every document doc_compaction_owed names (compactOwedDocuments). The term
// statistics and the vacuum come after them, so a write of theirs is built and analyzed.
func (r *seedRun) startSteps() []runStep {
	return []runStep{
		{name: "server start passes", counted: func(ctx context.Context) (int64, error) {
			return r.withStartService(ctx, r.serverStartPasses)
		}},
		{name: "initial fills", counted: func(ctx context.Context) (int64, error) {
			return r.withStartService(ctx, r.initialFills)
		}},
		{name: "owed work", counted: r.settleShapeOwedWork},
		{name: "document compaction", counted: r.compactOwedDocuments},
	}
}

// emptyCloneStep is the step seedCounts runs before its first write: the fills a server started
// on the migrated template runs at its first boot whose records a shape's writes never owe
// (emptyCloneFills), run on the empty clone.
func (r *seedRun) emptyCloneStep() runStep {
	return runStep{name: "empty clone fills", counted: r.emptyCloneFills}
}

// emptyCloneFills runs, on the empty clone, the three fills whose records are owed only for the
// rows stored before a trigger kept their table: Store.FillDocumentSearch (document_search, which
// 20261101182454's trigger writes as a version is written), Store.FillSessionTitles
// (session_titles, which 20261117100015's trigger writes as an event is written) and
// Store.FillEmbeddingProjectKeys (embeddings.project_key, which 20261109120000's enqueue functions
// set as a row is written). A shape stores no row before its first write, so each fill finds no
// row, records itself done, and the triggers keep its table from then on. So the order is right:
// the start's passes (serverStartPasses), its fills (initialFills) and settleOwedWork's
// document_search fill each find the record done and report 0 rows. Run after the writes instead,
// the document_search fill would write every document's row again with the values it holds, queue
// each document for the search table again and leave a dead row for each, and the other two would
// read whole tables to write nothing.
func (r *seedRun) emptyCloneFills(ctx context.Context) (int64, error) {
	return r.runPasses(ctx, "empty clone", []startPass{
		{"Store.FillDocumentSearch", r.database.FillDocumentSearch},
		{"Store.FillSessionTitles", r.database.FillSessionTitles},
		{"Store.FillEmbeddingProjectKeys", r.database.FillEmbeddingProjectKeys},
	})
}

// withStartService runs passes on a document service of their own, as cmd/dispatch builds one at
// its start (newDocumentService): over the seed's origins, appending through the run's broker,
// shut down when passes return. The service the shape's documents were written through is shut
// down already (seedCounts).
func (r *seedRun) withStartService(ctx context.Context, passes func(context.Context, *docs.Service) (int64, error)) (rows int64, err error) {
	documents := docs.New(docs.Deps{Store: r.database, Events: r.broker, Origins: seedOrigins})
	defer func() {
		if shutdown := documents.Shutdown(context.WithoutCancel(ctx)); err == nil && shutdown != nil {
			err = fmt.Errorf("shut down the document service of the start: %w", shutdown)
		}
	}()
	return passes(ctx, documents)
}

// runPasses runs passes in order, each line under group stating the pass's figures
// (stepFigures), stops at the first that fails, naming it, and answers the rows of them all.
func (r *seedRun) runPasses(ctx context.Context, group string, passes []startPass) (int64, error) {
	var total int64
	for _, pass := range passes {
		started := time.Now()
		rows, err := pass.run(ctx)
		if err != nil {
			return total, fmt.Errorf("%s: %w", pass.name, err)
		}
		total += rows
		fmt.Fprintf(r.out, "  %s: %s: %s\n", group, pass.name, stepFigures(time.Since(started), rows))
	}
	return total, nil
}

// serverStartPasses runs every blocking pass cmd/dispatch/main.go runs on stored data before it
// listens, under the browser harness's default server settings, in main.go's order and through
// the calls main.go makes, on documents, the start's document service. Where main.go logs a
// pass's failure and serves, the seed fails: the pass would run again at the server's start. Each
// pass answers what it moved, filled, restored, rewrote or changed. Store.FillDocumentSearch and
// Store.FillSessionTitles find their records done, since the seed ran them on the empty clone
// (emptyCloneFills), and stay here because a server's start runs them.
func (r *seedRun) serverStartPasses(ctx context.Context, documents *docs.Service) (int64, error) {
	pool := r.database.Pool
	return r.runPasses(ctx, "server start", []startPass{
		{"delivery.DrainPending", func(ctx context.Context) (int64, error) {
			return dispatchdelivery.DrainPending(ctx, pool)
		}},
		{"Store.FillDocumentSearch", r.database.FillDocumentSearch},
		{"Store.FillSessionTitles", r.database.FillSessionTitles},
		{"Store.FillIssueSessions", r.database.FillIssueSessions},
		{"docs.DecisionStep.Boot", func(ctx context.Context) (int64, error) {
			// The rows the step's first phase marks: each asks and ask_followers row it states on
			// its ask's node (graphcensus.BackfillAsks).
			const unmarked = `select (select count(*) from asks where node_kind is null) + (select count(*) from ask_followers where node_kind is null)`
			var before, after int64
			if err := pool.QueryRow(ctx, unmarked).Scan(&before); err != nil {
				return 0, fmt.Errorf("count the asks and followers no node names: %w", err)
			}
			if err := docs.NewDecisionStep(r.database, "", nil).Boot(ctx); err != nil {
				return 0, err
			}
			if err := pool.QueryRow(ctx, unmarked).Scan(&after); err != nil {
				return 0, fmt.Errorf("count the asks and followers no node names: %w", err)
			}
			return before - after, nil
		}},
		{"dashboard.Prune", func(ctx context.Context) (int64, error) {
			live, err := api.LiveDashboardBuilds(ctx, pool)
			if err != nil {
				return 0, err
			}
			pruned, err := dashboard.Prune(ctx, pool, live)
			return pruned.Builds + pruned.Assets, err
		}},
		{"store.PgPeopleStore.RetirePlainRefreshTokens", func(ctx context.Context) (int64, error) {
			retired, failed, err := store.NewPgPeopleStore(pool, auth.SingleSigningKey(seedSigningKey), nil).RetirePlainRefreshTokens(ctx)
			if err == nil && failed > 0 {
				err = fmt.Errorf("%d refresh tokens stored in plain text, which no sign-in pool revoked, stay for the server's start", failed)
			}
			return int64(retired + failed), err
		}},
		{"docs.Service.RestoreDecidedWordings", func(ctx context.Context) (int64, error) {
			restored, copies, err := documents.RestoreDecidedWordings(ctx)
			return int64(restored + copies), err
		}},
		{"docs.FillReviewContentHashes", func(ctx context.Context) (int64, error) {
			filled, err := docs.FillReviewContentHashes(ctx, pool)
			return int64(filled.Filled + filled.Unhashable), err
		}},
		{"store.RewriteRenamedRepositories", func(ctx context.Context) (int64, error) {
			pairs, err := store.ReadRepoRenames(ctx, pool)
			if err != nil {
				return 0, err
			}
			pass := store.RewriteRenamedRepositories(ctx, pool, pairs)
			if pass.Failures > 0 {
				return pass.Rows + pass.Deleted, fmt.Errorf("%d of its lines failed", pass.Failures)
			}
			return pass.Rows + pass.Deleted, nil
		}},
		{"store.EnsureProjectOwners", func(ctx context.Context) (int64, error) {
			// No fallback, as the harness sets none (DISPATCH_PROJECT_OWNER_FALLBACK), so it gives
			// no project an owner and calls no giver: every project the shape writes takes its
			// default assignee as its owner as it is inserted (projects_owner_from_default), and
			// the pass refuses a project with none.
			return 0, store.EnsureProjectOwners(store.WithTransactionTracking(ctx), pool, "", nil)
		}},
		{"api.RepairIssueAsks", func(ctx context.Context) (int64, error) {
			markedSince := time.Now().Add(-api.IssueAskRepairInterval)
			repair, err := api.RepairIssueAsks(ctx, api.Deps{Store: r.database, Docs: documents, Events: r.broker}, &markedSince)
			return int64(repair.Withdrawn + repair.Restored + repair.Swept + repair.LeftResolved), err
		}},
	})
}

// initialFills runs every finite fill cmd/dispatch starts on stored data, each once to its end
// through the server's own call, on documents, the start's document service. Each answers the
// rows it filled; a fill that leaves its record owed fails, naming it.
//
// The reference forms drain indexes again each text it takes, and an index of a comment, an ask or
// a message leaves the text's embedding windows to the block index tick's window arm (INFRA-988),
// so the tick runs after it (drainBlockIndexOf), as it runs in the server every 30 s
// (RunBlockIndexReconciliation): the windows those texts stand in are then written, which
// settleOwedWork proves of every text (checkNoOwedWindows). A shape's comments and messages
// settle their rows of the forms queue and of the whole grammar's in their own writes
// (seedRun.settleRefsOwed), so neither the drain nor the tick finds one of them owed.
// Store.FillEmbeddingProjectKeys finds its record done, since the seed ran it on the empty clone
// (emptyCloneFills).
func (r *seedRun) initialFills(ctx context.Context, documents *docs.Service) (int64, error) {
	pool := r.database.Pool
	var reindexed int64
	formsPass := func(queue refs.OwedQueue) startPass {
		return startPass{"docs.Service.ReconcileRefsForms(" + queue.Table() + ")", func(ctx context.Context) (int64, error) {
			rows, err := drainRefsForms(ctx, queue, documents.ReconcileRefsForms)
			reindexed += rows
			return rows, err
		}}
	}
	return r.runPasses(ctx, "initial fill", []startPass{
		{"Store.FillEmbeddingProjectKeys", r.database.FillEmbeddingProjectKeys},
		{"Store.FillSearchItems", r.database.FillSearchItems},
		{"Store.FillPriorityMembers", r.database.FillPriorityMembers},
		{"Store.FillPriorityMembersFields", r.database.FillPriorityMembersFields},
		{"Store.FillIssueResolved", r.database.FillIssueResolved},
		{"texttreefill.FillThrough", func(ctx context.Context) (int64, error) {
			texts, err := texttreefill.FillThrough(ctx, pool, shapeTextTreeCursor)
			return int64(texts), err
		}},
		formsPass(refs.RefsFormsOwed),
		formsPass(refs.RefsDecisionsFormsOwed),
		formsPass(refs.RefsStoreFormsOwed),
		formsPass(refs.RefsDecisionsFormsSeedOwed),
		{"docs.Service.ReconcileBlockIndex", func(ctx context.Context) (int64, error) {
			return drainBlockIndexOf(ctx, documents, rowsBlockIndexBound(int(reindexed), 0))
		}},
		{"docs.Service.RunTaskProgressReconciliation", func(ctx context.Context) (int64, error) {
			const drifted = `select count(*) from issues i where ` + docs.TaskProgressDrift
			var before, after int64
			if err := pool.QueryRow(ctx, drifted).Scan(&before); err != nil {
				return 0, fmt.Errorf("count the issues whose task count drifted: %w", err)
			}
			documents.RunTaskProgressReconciliation(ctx)
			if err := pool.QueryRow(ctx, drifted).Scan(&after); err != nil {
				return before, fmt.Errorf("count the issues whose task count drifted: %w", err)
			}
			if after > 0 {
				return before - after, fmt.Errorf("%d of the %d issues whose task count drifted (docs.TaskProgressDrift) still do", after, before)
			}
			return before, nil
		}},
		{"textversions.FillToHorizon (unpaced)", func(ctx context.Context) (int64, error) {
			// The events the keyword fill read: its cursor before and after.
			const cursor = `select coalesce((select event_id from search_text_versions_fill where id = 1), 0)`
			var from, to int64
			if err := pool.QueryRow(ctx, cursor).Scan(&from); err != nil {
				return 0, fmt.Errorf("read the keyword fill's cursor: %w", err)
			}
			// The seed owns the database and serves no reader from it, so the fill runs with no
			// rest after a batch: the same batches and rows as FillToHorizon, whose rest after each
			// batch, as long as the batch, keeps a serving process's fill to half of one backend's
			// time.
			if err := textversions.FillToHorizonUnpaced(ctx, r.database, events.NewHorizon(pool)); err != nil {
				return 0, err
			}
			if err := pool.QueryRow(ctx, cursor).Scan(&to); err != nil {
				return 0, fmt.Errorf("read the keyword fill's cursor: %w", err)
			}
			return to - from, nil
		}},
		{"embedqueue.FillCoverage", func(ctx context.Context) (int64, error) {
			// The issues whose coverage the fill counts.
			var issues int64
			if err := pool.QueryRow(ctx, `select count(*) from issues`).Scan(&issues); err != nil {
				return 0, fmt.Errorf("count the issues: %w", err)
			}
			return issues, embedqueue.FillCoverage(ctx, r.database)
		}},
	})
}

// drainRefsForms runs the reference forms drain (docs.Service.ReconcileRefsForms) pass after pass,
// each from the cursor the last answered, until queue holds no row, and answers the rows it
// settled. Each pass takes a memo of its own: the zero memo the drain makes one of, whose type it
// does not export and the call infers (M). A pass that is not full and settles no row, with rows
// left, would leave them to every later pass alike, a document whose live text is ahead among them,
// so it fails, naming the queue and the rows.
func drainRefsForms[M any](ctx context.Context, queue refs.OwedQueue, reconcile func(context.Context, refs.OwedQueue, refs.Owed, M) (docs.RefsFormsTick, error)) (int64, error) {
	var memo M
	var cursor refs.Owed
	var settled int64
	for {
		tick, err := reconcile(ctx, queue, cursor, memo)
		if err != nil {
			return settled, fmt.Errorf("drain %s: %w", queue.Table(), err)
		}
		drained := int64(tick.Texts + tick.Documents + tick.Gone)
		settled += drained
		if tick.OwedTexts == 0 {
			return settled, nil
		}
		if !tick.Full && drained == 0 {
			return settled, fmt.Errorf("%s holds %d rows the drain leaves owed, %d of them documents whose live text is ahead and %d it did not index",
				queue.Table(), tick.OwedTexts, tick.LiveAhead, tick.Unindexed)
		}
		cursor = tick.Cursor
	}
}

// settleShapeOwedWork is settleOwedWork, answering the rows it settled: what the block-grammar
// queue and the search table's queue hold when it begins, which its drains take. The
// document_search fill, which it runs too, finds its record done: the seed ran it on the empty
// clone (emptyCloneFills).
func (r *seedRun) settleShapeOwedWork(ctx context.Context) (int64, error) {
	var owed int64
	query := `select count(*) from block_grammar_owed`
	if r.searchItems {
		query = `select (select count(*) from block_grammar_owed) + (` + searchItemsOwed + `)`
	}
	if err := r.database.Pool.QueryRow(ctx, query).Scan(&owed); err != nil {
		return 0, fmt.Errorf("count the owed work: %w", err)
	}
	return owed, r.settleOwedWork(ctx)
}

// compactOwedDocuments folds the stored history of every document doc_compaction_owed names into
// its newest row, as the compaction sweep's start tick would (docs.Service.RunCompactionSweep),
// through the editing room's store (docs.PgVersioned.Compact, with keep 1), in the order of their
// ids, and answers how many it compacted. A document is owed a compaction once an append gives it
// a row after its first: every document the document service wrote and settled, and each a seed
// grows past the new-document limit (growLiveDocument), whose editing-room updates fold into its
// state. It fails where the table still names a document once each was compacted, naming the
// first.
func (r *seedRun) compactOwedDocuments(ctx context.Context) (int64, error) {
	const owed = `select array(select artifact_id::text from doc_compaction_owed order by artifact_id)`
	var rooms []string
	if err := r.database.Pool.QueryRow(ctx, owed).Scan(&rooms); err != nil {
		return 0, fmt.Errorf("list the documents owed a compaction: %w", err)
	}
	started := time.Now()
	for position, room := range rooms {
		if _, err := r.editingRoom.Compact(ctx, room, 1); err != nil {
			return int64(position), fmt.Errorf("compact document %s: %w", room, err)
		}
		r.progress("documents compacted", position+1, len(rooms), started)
	}
	var left []string
	if err := r.database.Pool.QueryRow(ctx, owed).Scan(&left); err != nil {
		return int64(len(rooms)), fmt.Errorf("list the documents still owed a compaction: %w", err)
	}
	if len(left) > 0 {
		return int64(len(rooms)), fmt.Errorf("doc_compaction_owed still names %d documents once each was compacted, %s first", len(left), left[0])
	}
	return int64(len(rooms)), nil
}

// vacuumRows is vacuum, answering the rows of the tables it analyzed (pg_class.reltuples, which
// `vacuum (analyze)` sets), the rows its step states.
func (r *seedRun) vacuumRows(ctx context.Context) (int64, error) {
	if err := r.vacuum(ctx); err != nil {
		return 0, err
	}
	var rows int64
	if err := r.database.Pool.QueryRow(ctx, `
		select coalesce(sum(c.reltuples), 0)::bigint from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = current_schema() and c.relkind in ('r', 'p') and c.reltuples > 0
	`).Scan(&rows); err != nil {
		return 0, fmt.Errorf("count the rows the vacuum analyzed: %w", err)
	}
	return rows, nil
}
