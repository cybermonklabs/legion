package main

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// seedRun is one run: the database it writes, the plan it writes, and the text source it draws
// from. The text source is separate from the plan's, so a change to how the rows are laid out
// does not move every word of every document.
type seedRun struct {
	database *store.Store
	sizes    sizes
	// embedded is which rows get a vector: the seed's own rule, or a share --embedded-fraction
	// named (embeddingShare).
	embedded embeddingShare
	// model is the `model` every vector the run writes carries: defaultEmbeddingModel, or the
	// identity --embedding-model named (writeEmbeddings).
	model   string
	out     io.Writer
	started time.Time

	// form is the form the database stores a document version in, read once from its catalogue
	// before the first write (versions.ReadForm): a database seeded with --no-migrate holds the
	// previous release's schema, which has neither the version form's table nor its functions.
	// Every read and write of a version's text, here and in the store passes the seed
	// runs, is written for it.
	form versions.Form

	plan   *seedPlan
	random *rand.Rand
	// The expert-press profile plans deliveries before asks: their actual count decides how
	// many filler events precede the ask openings. The legacy profile plans at write time.
	expertPressDeliveries []delivery

	// legion is the Legion history of the big project, laid out from the sizes alone
	// (newLegionPlan); the plan's worked issues take the statuses their stored rows say.
	legion *legionPlan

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
	// (checkNoOwedWork, staleExcerptCounts), which reads no owed row. taskProgressRules is whether
	// it carries issue_task_progress_rules (20261209152803), read the same way: one with the table
	// records each primary document's count with the server's own writer, which stamps it with the
	// version it read and this build's rule (docs.TaskProgressRule), so the server's reconciliation
	// counts no seeded issue again (docs.RecordTaskProgress), and one without it with the
	// statement of the releases before it, which writes the three count columns alone, at the
	// document's latest version (writeDocument, recordTaskProgressBeforeRules). taskProgressOwed is
	// whether it carries task_progress_owed (20261222175304), read the same way: the issue inserts'
	// trigger owes each issue the seed writes before its spec, so the settle step deletes each
	// owed row whose issue's count is current, and refuses a data set that leaves one owed
	// (settleOwedWork, checkNoOwedWork).
	searchItems, excerptFreshness, excerptOwed, taskProgressRules, taskProgressOwed bool

	// issueOwed is whether the schema carries embeddings_issue_owed (20261209213003), read with the
	// three above: on such a schema a version of an issue's spec can owe the issue its embedding
	// text rather than write it to the issue's embeddings row - every version before
	// 20261211140312, and from it a version whose row is missing, held by another session or holds
	// a vector - and the settle step writes it there (settleOwedIssueTexts). On a schema without it
	// the version's trigger wrote the text itself.
	issueOwed bool
	// issueSearchOwed is whether the schema carries issue_search_owed (20261221032447): on such a
	// schema a version of an issue's spec writes no issues row and owes the issue its keyword
	// vector, which the settle step writes (settleOwedIssueSearch).
	issueSearchOwed bool
	// documentSearchOwed is whether the schema carries document_search_owed (20261221070000): on
	// such a schema every version owes its document its search chunks, which the settle step builds
	// (settleOwedDocumentSearch).
	documentSearchOwed bool

	// subjects are the named rows the measurements take: filled as the run writes them.
	subject subjects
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

// startDraw lays out the rows and starts the text stream, the same for a write (do) and a search
// plan (planSearch): the run's random source, the Legion history, the plan, and for the
// expert-press profile its deliveries and the events they leave room for.
func (r *seedRun) startDraw() error {
	r.bands = map[string]int{}
	r.random = rand.New(rand.NewPCG(randomSeed+1, randomSeed^0x5851f42d4c957f2d))
	r.legion = newLegionPlan(r.sizes)
	r.plan = newPlan(r.sizes, r.legion)
	if r.sizes.inboxReader != "" {
		if err := r.plan.planInboxReader(r.sizes.inboxReader); err != nil {
			return err
		}
	}
	if r.sizes.expertPress {
		r.expertPressDeliveries = r.planDeliveries()
		required := len(r.plan.asks) + len(r.expertPressDeliveries)
		r.sizes.TotalEvents = max(r.sizes.TotalEvents, required)
		r.sizes.Events = r.sizes.TotalEvents - required
	}
	return nil
}

// do writes the whole data set and reports it. It creates projects and their meaning-vector
// partitions first, before the rows they own and their embeddings. It then writes architecture
// and issues, then the priorities the issues of every project advance, then the documents they
// own, then asks, comments and messages over both, the events and deliveries to agent sessions,
// whose ids follow every event's and whose seqs follow their owners', then the Legion
// history of the big project, and last the state a server would otherwise have to settle for
// itself. The priorities answer to no foreign key — a priority belongs to no project — and are
// written after the issues because the relations they take are stated on issue keys. The Legion
// history's sessions write their events in the filler log (writeEvents), and its own tables follow
// the log, whose filing events its stored filings record.
func (r *seedRun) do(ctx context.Context) error {
	form, err := versions.ReadForm(ctx, r.database.Pool)
	if err != nil {
		return err
	}
	r.form = form
	if r.searchItems, err = schemaCarriesTable(ctx, r.database, "search_items_queue"); err != nil {
		return err
	}
	if r.excerptFreshness, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_freshness"); err != nil {
		return err
	}
	if r.excerptOwed, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_owed"); err != nil {
		return err
	}
	if r.issueOwed, err = schemaCarriesTable(ctx, r.database, "embeddings_issue_owed"); err != nil {
		return err
	}
	if r.issueSearchOwed, err = schemaCarriesTable(ctx, r.database, "issue_search_owed"); err != nil {
		return err
	}
	if r.documentSearchOwed, err = schemaCarriesTable(ctx, r.database, "document_search_owed"); err != nil {
		return err
	}
	if r.taskProgressRules, err = schemaCarriesTable(ctx, r.database, "issue_task_progress_rules"); err != nil {
		return err
	}
	if r.taskProgressOwed, err = schemaCarriesTable(ctx, r.database, "task_progress_owed"); err != nil {
		return err
	}

	planned := time.Now()
	if err := r.startDraw(); err != nil {
		return err
	}
	fmt.Fprintf(r.out, "planned %d issues, %d documents, %d asks, %d comments and %d messages in %s\n",
		len(r.plan.issues), len(r.plan.documents), len(r.plan.asks), len(r.plan.comments),
		len(r.plan.messages), time.Since(planned).Round(time.Millisecond))
	if big := r.plan.projects[legionProject]; big.FirstIssue != 0 || big.Issues != r.sizes.BigProjectIssues {
		return fmt.Errorf("the big project holds issues %d to %d of the plan, not the first %d the Legion history works the tail of",
			big.FirstIssue, big.FirstIssue+big.Issues, r.sizes.BigProjectIssues)
	}

	steps := []struct {
		name string
		run  func(context.Context) error
	}{
		{"projects", r.writeProjects},
		{"meaning vector partitions", r.ensureMeaningVectorPartitions},
		{"architecture", r.writeArchitecture},
		{"issues", r.writeIssues},
		{"issue links", r.writeIssueLinks},
		{"issue components", r.writeIssueComponents},
		{"priorities", r.writePriorities},
		{"documents", r.writeDocuments},
		{"asks", r.writeAsks},
		{"comments", r.writeComments},
		{"messages", r.writeMessages},
		{"events", r.writeEvents},
		{"deliveries", r.writeDeliveries},
		{"legion", r.writeLegion},
		{"event counters", r.settleEventCounters},
		{"keyword fill", r.settleKeywordFill},
		{"owed work", r.settleOwedWork},
		{"inbox reader", r.writeInboxReader},
		{"embeddings", r.writeEmbeddings},
		{"term statistics", r.buildTermStatistics},
		{"vacuum", r.vacuum},
	}
	for _, step := range steps {
		started := time.Now()
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		fmt.Fprintf(r.out, "%s: done in %s\n", step.name, time.Since(started).Round(time.Millisecond))
	}
	return r.report(ctx)
}

// ensureMeaningVectorPartitions creates each seeded project's partition before vectors are
// written, so the first server pass has no seeded default rows to move or owners to repair.
// An older schema seeded with --no-migrate may not have the table.
func (r *seedRun) ensureMeaningVectorPartitions(ctx context.Context) error {
	present, err := schemaCarriesTable(ctx, r.database, "meaning_vectors")
	if err != nil || !present {
		return err
	}
	return r.database.EnsureMeaningVectorPartitions(ctx)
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
