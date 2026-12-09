package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedRun is one run: the database it writes, the plan it writes, and the text source it draws
// from. The text source is separate from the plan's, so a change to how the rows are laid out
// does not move every word of every document.
type seedRun struct {
	database *store.Store
	sizes    sizes
	out      io.Writer
	started  time.Time

	plan   *seedPlan
	random *rand.Rand
	// The expert-press profile plans deliveries before asks: their actual count decides how
	// many filler events precede the ask openings. The legacy profile plans at write time.
	expertPressDeliveries []delivery

	// progressAt is when the last progress line was written, so a phase reports often enough to
	// be watched and seldom enough to be read.
	progressAt time.Time

	// bands counts the versions written in each markdown size band, for the report.
	bands map[string]int

	// tableRow is the block id of the first table's first body row, which every latest version
	// shares and which a table-row anchor names (renderVersion).
	tableRow string

	// searchItems, excerptFreshness and excerptOwed are whether the schema carries
	// search_items_queue (20261201082432), reference_excerpt_freshness (20261204150510) and
	// reference_excerpt_owed (20261205112557), read once from the catalogue before the run writes
	// anything (schemaCarriesTable): the measurement protocol seeds with --no-migrate a database
	// another commit migrated, which can predate any of them. A schema with no search_items_queue
	// has neither the queue nor the search table it feeds, so nothing is owed there
	// (settleOwedWork, checkNoOwedWork). One with no reference_excerpt_freshness records each
	// document's excerpts with that release's statement (writeDocument,
	// recordExcerptsBeforeFreshness), whatever else it carries, since both later statements name
	// that table, and counts its stale mentions by that release's rule (checkNoOwedWork,
	// staleExcerptCountsBeforeFreshness). One with reference_excerpt_freshness and no
	// reference_excerpt_owed records them with the statement of the releases between the two
	// migrations (writeDocument, recordExcerptsBeforeOwed), which writes the freshness and deletes
	// no owed row, and counts its stale mentions by the rule of a schema with the freshness table
	// (checkNoOwedWork, staleExcerptCounts), which reads no owed row.
	//
	// objectNodesOwed and documentNodesOwed are whether the schema carries object_nodes_owed
	// (20261208100000), the queue of the issues and documents the block-index tick's object pass
	// owes a node, and document_nodes_owed (20261207024210), the queue of the document addresses
	// its orphan sweep owes a read, read the same way: checkNoOwedWork holds each queue the schema
	// carries to no row, since a server's first object pass reads every row of both, and
	// checkNoAsksOwed asks AsksOwed, whose object reads read object_nodes_owed, only where the
	// schema carries it.
	searchItems, excerptFreshness, excerptOwed, objectNodesOwed, documentNodesOwed bool

	// subjects are the named rows the measurements take: filled as the run writes them.
	subject subjects

	// documents is the document service a --counts shape writes its subject spec through
	// (writeLiveSpec), settles it with and drains its block index with; nil for the default data
	// set, whose documents go in as rows.
	documents *docs.Service

	// broker is the event broker the document service appends through (docs.Deps.Events), which
	// a live subject issue's create appends its issue.created through and the shared upload
	// writer appends a removable document's artifact.created through; nil for the default data set.
	broker *events.Broker

	// liveCreated is the issue.created payload of each live subject issue, by its key, which the
	// issue events step builds beside every other issue's (writeShapeIssueEvents) and keeps for the
	// create of the issue's spec, which appends it and takes it out (createLiveDocument): the five
	// payloads those creates need, not one of every issue.
	liveCreated map[string]model.IssueEventPayload

	// editingRoom is the store a --counts shape's document grows through past the new-document
	// limit (growLiveDocument), as a browser's edits reach it from an editing room: a store of its
	// own on the run's database, as another process's room holds one. nil for the default data set.
	editingRoom *docs.PgVersioned

	// shape is the name of the shape the run seeds, which its template step was handed (--shape),
	// for the shape-seed-document line of each document it grows; "" where it was handed a counts
	// file alone.
	shape string

	// writers is how many connections the steps whose rows are drawn before they are written
	// (inPreparedBatches) commit their batches over at once: shapeBatchWriters for a --counts shape
	// (seedCounts), and 0, one batch after the other in plan order, for the default data set.
	writers int

	// settleRefsOwed is whether each comment and each message the run writes settles, in its own
	// batch's transaction, the rows its insert owes the two re-index queues, as the server's write
	// of either settles them in its own (api's planItemWrite, refs.Replacement.Queue): its row of
	// refs_forms_owed (20261117025901, 20261117025903) in the last statement of its last index
	// (refs.ItemIndexing.SettlingForms), and its row of refs_grammar_owed (20261103205038,
	// 20261103205040) once the batch has written its mentions (settleGrammarOwed). It is true where
	// a --counts shape writes them (seedCounts), named or not, since its start would otherwise index
	// every comment and message again: the reference forms drain for the one queue, and the block
	// index tick's text arm for the other (initialFills). It is false for the default data set,
	// which leaves those rows owed (testdata/seed-shapes-*.txt counts them).
	settleRefsOwed bool

	// checkpointRefused is whether the server refused the run's CHECKPOINT (checkpoint), which
	// it then runs no more.
	checkpointRefused bool

	// actorJSONs is each actor the run has encoded, as the model encodes it, by its kind and id
	// (actorJSON).
	actorJSONs map[[2]string]string
}

// newRunRandom is the text source of a run (seedRun.random), seeded apart from the plan's
// (newRandom).
func newRunRandom() *rand.Rand {
	return rand.New(rand.NewPCG(randomSeed+1, randomSeed^0x5851f42d4c957f2d))
}

// runStep is one step of a run: its name, which its report line and its failure carry, and its
// work, which returns the rows it wrote or settled, or 0 where it counts none.
type runStep struct {
	name string
	run  func(context.Context) (int64, error)
}

// rowsOf is a counted step that writes rows rows, which the plan sets before the step runs.
func rowsOf(rows int, write func(context.Context) error) func(context.Context) (int64, error) {
	return func(ctx context.Context) (int64, error) { return int64(rows), write(ctx) }
}

// stepFigures is what a shape step's line states of it, each as `name=value`
// so a log is read by its fields: the seconds it took, the rows it wrote or settled, and the
// milliseconds each row took, `-` for a step of no row.
func stepFigures(took time.Duration, rows int64) string {
	perRow := "-"
	if rows > 0 {
		perRow = fmt.Sprintf("%.3f", float64(took.Microseconds())/1000/float64(rows))
	}
	return fmt.Sprintf("seconds=%.3f rows=%d ms_per_row=%s", took.Seconds(), rows, perRow)
}

// runSteps runs steps in order, reporting how long each took, and stops at the first that fails,
// naming it. After each step it checkpoints the server (checkpoint), and the step's line says how
// much of its time that checkpoint took, so a slow step's log tells its own statements from the
// write-ahead log they left. With reportRows its line then states its figures (stepFigures), which
// leave the checkpoint out.
func (r *seedRun) runSteps(ctx context.Context, reportRows bool, steps []runStep) error {
	for _, step := range steps {
		started := time.Now()
		rows, err := step.run(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		checkpointed := time.Now()
		if err := r.checkpoint(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		done := time.Now()
		checkpoint := ""
		if !r.checkpointRefused {
			checkpoint = fmt.Sprintf(" (its checkpoint %s)", done.Sub(checkpointed).Round(time.Millisecond))
		}
		figures := ""
		if reportRows {
			figures = ": " + stepFigures(checkpointed.Sub(started), rows)
		}
		fmt.Fprintf(r.out, "%s: done in %s%s%s\n", step.name, done.Sub(started).Round(time.Millisecond), checkpoint, figures)
	}
	return nil
}

// checkpoint runs CHECKPOINT, so the server may recycle the write-ahead log the step wrote rather
// than keep it to its next checkpoint of its own: a seed writes about twice its template's bytes
// of log, and on a server whose checkpoints are an hour or gigabytes apart, as the harness's
// template cluster is (packages/dispatch/e2e/harness-postgres.ts), that log was most of the data
// directory at the seed's peak (cmd/dispatch/README.md, "A large test database"). A login that may
// not checkpoint (neither a superuser nor a member of pg_checkpoint) is refused, SQLSTATE 42501:
// the run says so once and checkpoints no more, and its steps go on.
func (r *seedRun) checkpoint(ctx context.Context) error {
	if r.checkpointRefused {
		return nil
	}
	_, err := r.database.Pool.Exec(ctx, "checkpoint")
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) && pgError.Code == "42501" {
		r.checkpointRefused = true
		fmt.Fprintf(r.out, "dispatch-seed: the server refused CHECKPOINT (%s), so the steps leave their write-ahead log to the server's own checkpoints\n", pgError.Message)
		return nil
	}
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	return nil
}

// subjects are the named rows a measurement binds that the run alone knows, which the command
// prints: they come out of this run's own draw, so no measurement elsewhere can name them by
// reading the code. Every other subject reportSubjects prints it reads from the plan or from
// the database as it prints it, so it is not held here.
type subjects struct {
	Model          string
	QueryVectorRow string
	RareWord       string
	RareHits       int
}

// batchRows is how many rows of a plain table one transaction writes, and batchDocuments how many
// documents, whose versions carry the markdown. A failure rolls back one batch, not the whole
// run, and a run can be watched as its batches land.
const (
	batchRows      = 2_000
	batchDocuments = 50
	batchItems     = 250
)

// do writes the whole data set and reports it. The order is the order the foreign keys demand:
// projects, then their architecture and issues, then the priorities the issues of every project
// advance, then the documents the issues own, then the asks, comments and messages over both,
// then the events, then the deliveries of a person's words to agent sessions, whose ids follow
// every event's and whose seqs follow their owners', and last the state a server would otherwise
// have to settle for itself. The priorities answer to no foreign key — a priority belongs to no
// project — and are written after the issues because the relations they take are stated on
// issue keys.
func (r *seedRun) do(ctx context.Context) error {
	r.bands = map[string]int{}
	r.random = newRunRandom()

	if err := r.readSchemaTables(ctx); err != nil {
		return err
	}

	planned := time.Now()
	r.plan = newPlan(r.sizes)
	if r.sizes.expertPress {
		r.expertPressDeliveries = r.planDeliveries()
		required := len(r.plan.asks) + len(r.expertPressDeliveries)
		r.sizes.TotalEvents = max(r.sizes.TotalEvents, required)
		r.sizes.Events = r.sizes.TotalEvents - required
	}
	fmt.Fprintf(r.out, "planned %d issues, %d documents, %d asks, %d comments and %d messages in %s\n",
		len(r.plan.issues), len(r.plan.documents), len(r.plan.asks), len(r.plan.comments),
		len(r.plan.messages), time.Since(planned).Round(time.Millisecond))

	if err := r.runSteps(ctx, false, []runStep{
		{name: "projects", run: rowsOf(0, r.writeProjects)},
		{name: "architecture", run: rowsOf(0, r.writeArchitecture)},
		{name: "issues", run: rowsOf(0, r.writeIssues)},
		{name: "issue links", run: rowsOf(0, r.writeIssueLinks)},
		{name: "issue components", run: rowsOf(0, r.writeIssueComponents)},
		{name: "priorities", run: rowsOf(0, r.writePriorities)},
		{name: "documents", run: rowsOf(0, r.writeDocuments)},
		{name: "asks", run: rowsOf(0, r.writeAsks)},
		{name: "comments", run: rowsOf(0, r.writeComments)},
		{name: "messages", run: rowsOf(0, r.writeMessages)},
		{name: "events", run: rowsOf(0, r.writeEvents)},
		{name: "deliveries", run: rowsOf(0, r.writeDeliveries)},
		{name: "event counters", run: rowsOf(0, r.settleEventCounters)},
		{name: "keyword fill", run: rowsOf(0, r.settleKeywordFill)},
		{name: "owed work", run: rowsOf(0, r.settleOwedWork)},
		{name: "embeddings", run: rowsOf(0, r.writeEmbeddings)},
		{name: "term statistics", run: rowsOf(0, r.buildTermStatistics)},
		{name: "vacuum", run: rowsOf(0, r.vacuum)},
	}); err != nil {
		return err
	}
	return r.report(ctx)
}

// readSchemaTables sets searchItems, excerptFreshness, excerptOwed, objectNodesOwed and
// documentNodesOwed from the catalogue, before the run writes anything: both the default data set
// (do) and a --counts shape (seedCounts) settle their owed work and record excerpts by the schema
// the database carries (settleOwedWork, writeDocument).
func (r *seedRun) readSchemaTables(ctx context.Context) error {
	var err error
	if r.searchItems, err = schemaCarriesTable(ctx, r.database, "search_items_queue"); err != nil {
		return err
	}
	if r.excerptFreshness, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_freshness"); err != nil {
		return err
	}
	if r.excerptOwed, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_owed"); err != nil {
		return err
	}
	if r.objectNodesOwed, err = schemaCarriesTable(ctx, r.database, "object_nodes_owed"); err != nil {
		return err
	}
	r.documentNodesOwed, err = schemaCarriesTable(ctx, r.database, "document_nodes_owed")
	return err
}

// inBatches runs write over [0, total) in transactions of at most size rows, reporting progress
// while it goes. A batch commits on its own, so a failure costs one batch and a long run can be
// watched.
func (r *seedRun) inBatches(ctx context.Context, label string, total, size int, write func(context.Context, pgx.Tx, int, int) error) error {
	if total == 0 {
		return nil
	}
	started := time.Now()
	for from := 0; from < total; from += size {
		to := min(from+size, total)
		if err := r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return write(ctx, tx, from, to)
		}); err != nil {
			return fmt.Errorf("rows %d to %d: %w", from, to, err)
		}
		r.progress(label, to, total, started)
	}
	fmt.Fprintf(r.out, "  %s %d in %s\n", label, total, time.Since(started).Round(time.Millisecond))
	return nil
}

// shapeBatchWriters is how many connections a --counts shape commits the batches of its issues and
// its documents over at once (seedRun.writers): the 4 CPUs of the builds Job that seeds the
// production shape. Each batch is still one transaction of its own, so a batch writes the rows it
// writes one after the other; what moves is the order in which Postgres numbers the rows of
// graph_tuples and search_coverage_deltas, which the batches append to at once.
//
// The comments stay one batch after the other: every comment batch writes its authors' nodes again
// (commentStoreWrite), whose upsert holds each author's node row to the batch's commit, and each
// batch of a shape's comments holds both alice's and bob's, so a second connection would wait out
// the first; most of them stand on one issue besides, whose owner lock each one's windows take
// (writeComments, as refs.WriteItemWindows takes it). The events stay so too: their batches are a
// few seconds of a seed, and each one's deferred trigger upserts issue_sessions rows at commit in
// the order of its events, which no lock order keeps, so two batches that shared an issue and a
// session could deadlock.
const shapeBatchWriters = 4

// preparedBatch is one batch of a step whose rows are drawn before any of them is written
// (inPreparedBatches): what it writes, in a transaction of its own, and the earlier batches whose
// commit it waits for before it starts, since it names a row of theirs or reads one they write.
type preparedBatch struct {
	after []int
	write func(context.Context, pgx.Tx) error
}

// inPreparedBatches runs over [0, total) in batches of at most size rows, as inBatches does,
// for a step that draws its rows apart from writing them: prepare makes each batch, in plan
// order and on one goroutine, so every draw of the run's text source and every write of the run's
// own state is made in the order a serial run makes it, and the rows are the same however the
// batches are then written. With one writer (seedRun.writers), each batch is written as soon as
// it is prepared, and the step is inBatches. With more, each batch commits in a transaction of its
// own on one of writers connections, once every batch it names (preparedBatch.after) has
// committed, and the first failure stops every batch not yet begun.
func (r *seedRun) inPreparedBatches(ctx context.Context, label string, total, size int, prepare func(from, to int) (preparedBatch, error)) error {
	if r.writers <= 1 {
		return r.inBatches(ctx, label, total, size, func(ctx context.Context, tx pgx.Tx, from, to int) error {
			batch, err := prepare(from, to)
			if err != nil {
				return err
			}
			return batch.write(ctx, tx)
		})
	}
	if total == 0 {
		return nil
	}
	started := time.Now()
	batches := (total + size - 1) / size
	committed := make([]chan struct{}, batches)
	for number := range committed {
		committed[number] = make(chan struct{})
	}
	type job struct {
		number, from, to int
		batch            preparedBatch
	}
	jobs := make(chan job, r.writers)
	landed := make(chan int, batches)
	writing, writingCtx := errgroup.WithContext(ctx)
	writing.Go(func() error {
		defer close(jobs)
		for number := range batches {
			from := number * size
			to := min(from+size, total)
			batch, err := prepare(from, to)
			if err != nil {
				return fmt.Errorf("rows %d to %d: %w", from, to, err)
			}
			select {
			case jobs <- job{number: number, from: from, to: to, batch: batch}:
			case <-writingCtx.Done():
				return writingCtx.Err()
			}
		}
		return nil
	})
	for range r.writers {
		writing.Go(func() error {
			for each := range jobs {
				for _, earlier := range each.batch.after {
					select {
					case <-committed[earlier]:
					case <-writingCtx.Done():
						return writingCtx.Err()
					}
				}
				if err := r.inTransaction(writingCtx, each.batch.write); err != nil {
					return fmt.Errorf("rows %d to %d: %w", each.from, each.to, err)
				}
				close(committed[each.number])
				landed <- each.to - each.from
			}
			return nil
		})
	}
	var failed error
	go func() {
		failed = writing.Wait()
		close(landed)
	}()
	done := 0
	for rows := range landed {
		done += rows
		r.progress(label, done, total, started)
	}
	if failed != nil {
		return failed
	}
	fmt.Fprintf(r.out, "  %s %d in %s, %d batches over %d connections\n", label, total,
		time.Since(started).Round(time.Millisecond), batches, r.writers)
	return nil
}

// inTransaction runs write in one transaction and commits it.
func (r *seedRun) inTransaction(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := write(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// progressInterval is how often a phase writes a progress line.
const progressInterval = 5 * time.Second

func (r *seedRun) progress(label string, done, total int, started time.Time) {
	now := time.Now()
	if now.Sub(r.progressAt) < progressInterval || done == total {
		return
	}
	r.progressAt = now
	fmt.Fprintf(r.out, "  %s %d/%d (%.0f%%) in %s\n", label, done, total,
		100*float64(done)/float64(total), now.Sub(started).Round(time.Second))
}
