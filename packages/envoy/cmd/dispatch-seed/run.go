package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type seedRun struct {
	database *store.Store
	sizes    sizes
	out      io.Writer
	started  time.Time

	form versions.Form

	plan                  *seedPlan
	random                *rand.Rand
	expertPressDeliveries []delivery

	legion *legionPlan

	progressAt time.Time

	bands map[string]int

	tableRow string

	searchItems, excerptFreshness, excerptOwed, taskProgressRules, taskProgressOwed bool

	subject subjects

	step        string
	stepStarted time.Time
}

type subjects struct {
	Model          string
	QueryVectorRow string
	RareWord       string
	RareHits       int
}

const (
	batchRows      = 2_000
	batchDocuments = 50
	batchItems     = 250
)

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

	steps := []seedStep{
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
		{"search table", r.settleSearchTable},
		{"inbox reader", r.writeInboxReader},
		{"embeddings", r.writeEmbeddings},
		{"term statistics", r.buildTermStatistics},
		{"vacuum", r.vacuum},
	}
	for _, name := range r.sizes.leftOut {
		if !slices.ContainsFunc(steps, func(step seedStep) bool { return step.name == name }) {
			return fmt.Errorf("the seed has no step %q to leave out", name)
		}
	}
	for _, step := range steps {
		if slices.Contains(r.sizes.leftOut, step.name) {
			fmt.Fprintf(r.out, "%s: left out\n", step.name)
			continue
		}
		started := time.Now()
		r.step, r.stepStarted = step.name, started
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		fmt.Fprintf(r.out, "%s: done in %s\n", step.name, time.Since(started).Round(time.Millisecond))
	}
	reported := time.Now()
	if err := r.report(ctx); err != nil {
		return err
	}
	fmt.Fprintf(r.out, "report: done in %s\n", time.Since(reported).Round(time.Millisecond))
	return nil
}

type seedStep struct {
	name string
	run  func(context.Context) error
}

func (r *seedRun) ensureMeaningVectorPartitions(ctx context.Context) error {
	present, err := schemaCarriesTable(ctx, r.database, "meaning_vectors")
	if err != nil || !present {
		return err
	}
	return r.database.EnsureMeaningVectorPartitions(ctx)
}

func (r *seedRun) inBatches(ctx context.Context, label string, total, size int, write func(context.Context, pgx.Tx, int, int) error) error {
	if total == 0 {
		return nil
	}
	started := time.Now()
	for from := 0; from < total; from += size {
		to := min(from+size, total)
		batch := r.startBatch(label, from, to, total, size)
		if err := r.inTransaction(context.WithValue(ctx, batchTraceKey{}, batch), func(ctx context.Context, tx pgx.Tx) error {
			batch.begin()
			err := write(ctx, tx, from, to)
			batch.wrote()
			return err
		}); err != nil {
			return fmt.Errorf("rows %d to %d: %w", from, to, err)
		}
		batch.committed()
		r.progress(label, to, total, started)
	}
	fmt.Fprintf(r.out, "  %s %d in %s\n", label, total, time.Since(started).Round(time.Millisecond))
	return nil
}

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

// A batch of inBatches prints, once it commits, a line for each statement of the step's inventory
// that its write ran, a line for each statement those sent in a pipeline, and a line for the batch,
// each starting "seed-trace ". A statement a batch runs once for each of its rows, such as each
// document's or each ask's, gets one line totalled over those rows, so the lines stay a few per
// batch at any scale.
type batchTraceKey struct{}

type batchTrace struct {
	out                     io.Writer
	prefix                  string
	stepStarted             time.Time
	started, begun, written time.Time
	last, firstSent         time.Time
	spans                   []*spanTotal
}

type spanTotal struct {
	id, class    string
	sends        bool
	count, trips int
	first, last  time.Time
	took, gap    time.Duration
	inside       time.Duration
	pipelined    []*pipelinedTotal
}

type pipelinedTotal struct {
	sql                  string
	position             int
	shortest, longest    int
	count                int
	firstSent, lastRead  time.Time
	sinceSent, own, read time.Duration
}

func (r *seedRun) startBatch(label string, from, to, total, size int) *batchTrace {
	now := time.Now()
	stepStarted := r.stepStarted
	if stepStarted.IsZero() {
		stepStarted = now
	}
	return &batchTrace{
		out: r.out,
		prefix: fmt.Sprintf("step=%q part=%q batch=%d/%d rows=%d-%d",
			r.step, label, from/size+1, (total+size-1)/size, from, to),
		stepStarted: stepStarted, started: now, last: now,
	}
}

func (b *batchTrace) begin() {
	b.begun = time.Now()
	b.last = b.begun
}

func (b *batchTrace) wrote() { b.written = time.Now() }

func (b *batchTrace) span(id, class string, sends bool) *spanTotal {
	for _, span := range b.spans {
		if span.id == id {
			return span
		}
	}
	span := &spanTotal{id: id, class: class, sends: sends}
	b.spans = append(b.spans, span)
	return span
}

func (b *batchTrace) ended(span *spanTotal, started, ended time.Time) {
	if span.count == 0 {
		span.first = started
	}
	span.count++
	span.last = ended
	span.took += ended.Sub(started)
	span.gap += started.Sub(b.last)
	b.last = ended
	if span.sends && b.firstSent.IsZero() {
		b.firstSent = started
	}
}

func (b *batchTrace) at(t time.Time) string {
	return "+" + milliseconds(t.Sub(b.stepStarted))
}

func milliseconds(d time.Duration) string {
	return fmt.Sprintf("%.3fms", float64(d)/float64(time.Millisecond))
}

func (b *batchTrace) committed() {
	committed := time.Now()
	var sent, drawn time.Duration
	for _, span := range b.spans {
		if !span.sends {
			drawn += span.took
			fmt.Fprintf(b.out, "seed-trace go %s id=%s class=%s n=%d start=%s end=%s dur=%s gap=%s\n",
				b.prefix, span.id, span.class, span.count, b.at(span.first), b.at(span.last),
				milliseconds(span.took), milliseconds(span.gap))
			continue
		}
		sent += span.took
		fmt.Fprintf(b.out, "seed-trace stmt %s id=%s class=%s n=%d start=%s end=%s dur=%s gap=%s trips=%d db=%s\n",
			b.prefix, span.id, span.class, span.count, b.at(span.first), b.at(span.last),
			milliseconds(span.took), milliseconds(span.gap), span.trips, milliseconds(span.inside))
		for _, statement := range span.pipelined {
			length := fmt.Sprint(statement.shortest)
			if statement.longest != statement.shortest {
				length += fmt.Sprintf("-%d", statement.longest)
			}
			sql := strings.Join(strings.Fields(statement.sql), " ")
			if len(sql) > 72 {
				sql = sql[:72]
			}
			fmt.Fprintf(b.out, "seed-trace pipe %s id=%s class=%s pipelined=%d/%s n=%d sent=%s end=%s wait=%s own=%s read=%s sql=%q\n",
				b.prefix, span.id, span.class, statement.position, length, statement.count,
				b.at(statement.firstSent), b.at(statement.lastRead), milliseconds(statement.sinceSent),
				milliseconds(statement.own), milliseconds(statement.read), sql)
		}
	}
	write := b.written.Sub(b.begun)
	lead := write
	if !b.firstSent.IsZero() {
		lead = b.firstSent.Sub(b.begun)
	}
	fmt.Fprintf(b.out, "seed-trace batch %s start=%s begin=%s lead=%s sql=%s go=%s other=%s commit=%s total=%s\n",
		b.prefix, b.at(b.started), milliseconds(b.begun.Sub(b.started)), milliseconds(lead), milliseconds(sent),
		milliseconds(drawn), milliseconds(write-sent-drawn), milliseconds(committed.Sub(b.written)),
		milliseconds(committed.Sub(b.started)))
}

// traceStatement starts statement id of the step's inventory, whose strictest class is class, in
// the batch ctx carries, and answers the context to run it with and the call that ends it. Outside
// a batch it traces nothing.
func traceStatement(ctx context.Context, id, class string) (context.Context, func()) {
	batch, _ := ctx.Value(batchTraceKey{}).(*batchTrace)
	if batch == nil {
		return ctx, func() {}
	}
	s := &statementTrace{span: batch.span(id, class, true), started: time.Now()}
	return store.WithTracer(ctx, s), func() { batch.ended(s.span, s.started, time.Now()) }
}

// traceGo starts id, the Go work of the step's inventory that sends no statement, such as a draw,
// in the batch ctx carries, and answers the call that ends it.
func traceGo(ctx context.Context, id string) func() {
	batch, _ := ctx.Value(batchTraceKey{}).(*batchTrace)
	if batch == nil {
		return func() {}
	}
	span, started := batch.span(id, "-", false), time.Now()
	return func() { batch.ended(span, started, time.Now()) }
}

type statementTrace struct {
	span                     *spanTotal
	started, sent, previous  time.Time
	position, pipelineLength int
}

func (s *statementTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.sent = time.Now()
	return ctx
}

func (s *statementTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	s.roundTrip()
}

func (s *statementTrace) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	s.sent = time.Now()
	return ctx
}

func (s *statementTrace) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {
	s.roundTrip()
}

func (s *statementTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.sent, s.position, s.pipelineLength = time.Now(), 0, 0
	s.previous = s.sent
	if data.Batch != nil {
		s.pipelineLength = data.Batch.Len()
	}
	return ctx
}

// TraceBatchQuery runs as pgx reads each pipelined statement's result, so each gets its own end.
func (s *statementTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	read := time.Now()
	s.position++
	var total *pipelinedTotal
	for _, held := range s.span.pipelined {
		if held.sql == data.SQL {
			total = held
			break
		}
	}
	if total == nil {
		total = &pipelinedTotal{sql: data.SQL, position: s.position, shortest: s.pipelineLength,
			longest: s.pipelineLength, firstSent: s.sent}
		s.span.pipelined = append(s.span.pipelined, total)
	}
	total.count++
	total.shortest, total.longest = min(total.shortest, s.pipelineLength), max(total.longest, s.pipelineLength)
	total.lastRead = read
	total.sinceSent += read.Sub(s.sent)
	total.own += read.Sub(s.previous)
	if !data.ReadStartTime.IsZero() {
		total.read += read.Sub(data.ReadStartTime)
	}
	s.previous = read
}

func (s *statementTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {
	s.roundTrip()
}

func (s *statementTrace) roundTrip() {
	s.span.trips++
	s.span.inside += time.Since(s.sent)
}

// stepLog hands a test's log, after prefix, each step line and each statement trace line of what
// the seed prints, and drops the rest.
type stepLog struct {
	log     func(args ...any)
	prefix  string
	partial []byte
}

func (s *stepLog) Write(p []byte) (int, error) {
	s.partial = append(s.partial, p...)
	for {
		line, rest, found := bytes.Cut(s.partial, []byte("\n"))
		if !found {
			break
		}
		if bytes.HasPrefix(line, []byte("seed-trace ")) || bytes.Contains(line, []byte(": done in ")) {
			s.log(s.prefix + string(line))
		}
		s.partial = append(s.partial[:0], rest...)
	}
	return len(p), nil
}
