package main

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	// (checkNoOwedWork, staleExcerptCounts), which reads no owed row.
	searchItems, excerptFreshness, excerptOwed bool

	// subjects are the named rows the measurements take: filled as the run writes them.
	subject subjects

	// documents is the document service a --counts shape writes its subject spec through
	// (writeLiveSpec), settles it with and drains its block index with; nil for the default data
	// set, whose documents go in as rows.
	documents *docs.Service

	// actorJSONs is each actor the run has encoded, as the model encodes it, by its kind and id
	// (actorJSON).
	actorJSONs map[[2]string]string
}

// newRunRandom is the text source of a run (seedRun.random), seeded apart from the plan's
// (newRandom).
func newRunRandom() *rand.Rand {
	return rand.New(rand.NewPCG(randomSeed+1, randomSeed^0x5851f42d4c957f2d))
}

// runStep is one step of a run: its name, which its report line and its failure carry, and what
// it writes.
type runStep struct {
	name string
	run  func(context.Context) error
}

// runSteps runs steps in order, reporting how long each took, and stops at the first that fails,
// naming it.
func (r *seedRun) runSteps(ctx context.Context, steps []runStep) error {
	for _, step := range steps {
		started := time.Now()
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		fmt.Fprintf(r.out, "%s: done in %s\n", step.name, time.Since(started).Round(time.Millisecond))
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
// every event's and whose seqs follow their owners', then the Legion history of the big project,
// and last the state a server would otherwise have to settle for itself. The priorities answer
// to no foreign key — a priority belongs to no project — and are written after the issues
// because the relations they take are stated on issue keys. The Legion history's sessions write
// their events in the filler log (writeEvents), and its own tables follow the log, whose filing
// events its stored filings record.
func (r *seedRun) do(ctx context.Context) error {
	r.bands = map[string]int{}
	r.random = newRunRandom()

	if err := r.readSchemaTables(ctx); err != nil {
		return err
	}

	planned := time.Now()
	r.legion = newLegionPlan(r.sizes)
	r.plan = newPlan(r.sizes, r.legion)
	if r.sizes.expertPress {
		r.expertPressDeliveries = r.planDeliveries()
		required := len(r.plan.asks) + len(r.expertPressDeliveries)
		r.sizes.TotalEvents = max(r.sizes.TotalEvents, required)
		r.sizes.Events = r.sizes.TotalEvents - required
	}
	fmt.Fprintf(r.out, "planned %d issues, %d documents, %d asks, %d comments and %d messages in %s\n",
		len(r.plan.issues), len(r.plan.documents), len(r.plan.asks), len(r.plan.comments),
		len(r.plan.messages), time.Since(planned).Round(time.Millisecond))
	if big := r.plan.projects[legionProject]; big.FirstIssue != 0 || big.Issues != r.sizes.BigProjectIssues {
		return fmt.Errorf("the big project holds issues %d to %d of the plan, not the first %d the Legion history works the tail of",
			big.FirstIssue, big.FirstIssue+big.Issues, r.sizes.BigProjectIssues)
	}

	if err := r.runSteps(ctx, []runStep{
		{"projects", r.writeProjects},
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
		{"embeddings", r.writeEmbeddings},
		{"term statistics", r.buildTermStatistics},
		{"vacuum", r.vacuum},
	}); err != nil {
		return err
	}
	return r.report(ctx)
}

// readSchemaTables sets searchItems, excerptFreshness and excerptOwed from the catalogue, before
// the run writes anything: both the default data set (do) and a --counts shape (seedCounts)
// settle their owed work and record excerpts by the schema the database carries (settleOwedWork,
// writeDocument).
func (r *seedRun) readSchemaTables(ctx context.Context) error {
	var err error
	if r.searchItems, err = schemaCarriesTable(ctx, r.database, "search_items_queue"); err != nil {
		return err
	}
	if r.excerptFreshness, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_freshness"); err != nil {
		return err
	}
	r.excerptOwed, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_owed")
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
