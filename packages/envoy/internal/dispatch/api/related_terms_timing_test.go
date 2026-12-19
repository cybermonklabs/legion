package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	// relatedPickTimingTexts is how many issues of the largest project lend their title and spec
	// as the text of one create each, and relatedPickTimingRounds how many warm rounds read each
	// of them: each step then has 400 warm readings, so its p99 is the fifth slowest rather than
	// the second.
	relatedPickTimingTexts  = 200
	relatedPickTimingRounds = 2

	// relatedCreateBudgetP95 and relatedCreateBudgetP99 bound a create's near-copy gate and
	// related-item check together, summed for each create before the percentiles: half of the
	// write family's 500 ms at p95 and 2 s at p99.
	relatedCreateBudgetP95 = 250 * time.Millisecond
	relatedCreateBudgetP99 = time.Second
)

// relatedPickTimingCreatesSQL reads the texts the measurement creates with: issues of the project
// at $1 in an order that spreads them over the whole project and is the same on every run, each
// with its title, its primary document's latest markdown, the actor that created it and its parent
// (empty for none), under which the create reads its ancestors.
const relatedPickTimingCreatesSQL = `
select i.key, i.title, coalesce(v.markdown, ''), i.created_by::text, coalesce(i.parent_key, '')
  from issues i
  left join artifacts a on a.issue_key = i.key and a.is_primary and a.kind = 'doc'
  left join lateral (
    select v.markdown from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
  ) v on true
 where i.project_key = $1
 order by md5(i.key), i.key
 limit $2`

// TestRelatedTermsPickTimingOnTheSeededDatabase times, on the seeded measurement database
// (benchtime), what a create waits on for its two keyword steps, whose term picker reads the word
// counts the database keeps (pickRelatedTerms, readRelatedTermCounts). Each of
// relatedPickTimingTexts issues of the largest project lends its title, its spec and its parent to
// one create, read as the create reads it: the near-copy gate as the issue's creator under the
// creator's projects, with nothing left out, and the related-item check as a reader who proves no
// author under the same projects, with the issue and what it owns left out, as a check leaves out
// the issue its create made.
//
// For each create it times, in the order the create runs them: the read of its parent's ancestors
// (refs.IssueAncestors), where it has a parent; the gate's whole read (readDuplicateCandidates),
// and within it the gate's key-word read and its scoring statement, timed by the statements the
// measurement pool runs (relatedStatementClock); the check's pick, its keyword legs over that pick
// (relatedKeywordSearch) and its work after its choice (fillRelatedItems); and, apart, the gate's
// pick alone. It prints p50, p95, p99 and the slowest of each, of the two picks of a create, of the
// check as a create waits on it (its pick, its legs and its work after its choice) and of each
// create's gate and check together, which it holds to relatedCreateBudgetP95 and
// relatedCreateBudgetP99. The ancestor read comes before the gate and is no part of the gate's time
// that a create's access-log line reports, so it is printed apart and summed into nothing.
//
// It prints them first for a pass that reads each text once with nothing warmed, then for
// relatedPickTimingRounds rounds after it, and the budget is held on those warm rounds: a server
// that takes creates all day holds search_items and its owners' tables in its cache, where the
// first pass reads pages wherever the seed and the drain left them. That pass is not a cold
// reading either: neither the server's cache nor the machine's can be emptied from here. The
// check's meaning stage, which runs beside its keyword stage, is not measured: the measurement
// database has no embedder. A gate read that the measurement's bound (nearCopyGateBound) ends is
// counted and timed at that bound, and the run goes on, so one slow read does not end a run of
// hours; each table says how many there were.
//
// Last it prints EXPLAIN (ANALYZE, BUFFERS) of the pick's count read (relatedCountReadStatements)
// for the slowest warm pick, and for that pick's most common word alone.
//
// The server reads as production's does, where the search items worker runs: no read drains
// search_items_queue first, so the test drains it once before it measures. It fails where the
// search items fill is not done, and where the measured project is still on the word counts'
// not-filled list, whose picks count search_items live. Its verdict is wall time, so it runs only
// where DISPATCH_BENCH_TIMING is set as well as DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestRelatedTermsPickTimingOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it holds each create's wall time to 250 ms at p95 and 1 s at p99, which a reading taken beside another test's work would miss.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	project := runner.Subjects().Project
	clock := newRelatedStatementClock()
	database := relatedPickTimingStore(t, os.Getenv(benchtime.DatabaseURLEnv), clock)
	ctx := context.Background()
	drainForRelatedPickTiming(t, ctx, database)
	requireRelatedPickProjectFilled(t, ctx, database, project)
	creates := relatedPickTimingCreates(t, ctx, runner.Conn(), database.Pool, project)
	srv := directServer(Deps{Store: database, SearchItemsWorkerRuns: true})

	first := make([]relatedPickReading, 0, len(creates))
	for index, create := range creates {
		first = append(first, create.read(t, ctx, srv, clock, project, index))
	}
	logRelatedPickCensus(t, ctx, runner.Conn(), project, creates, first)
	logRelatedPickTimings(t, "the first pass, each text once with nothing warmed", first)

	warm := make([]relatedPickReading, 0, len(creates)*relatedPickTimingRounds)
	for range relatedPickTimingRounds {
		for index, create := range creates {
			warm = append(warm, create.read(t, ctx, srv, clock, project, index))
		}
	}
	together := logRelatedPickTimings(t, fmt.Sprintf("%d warm rounds after the first pass", relatedPickTimingRounds), warm)

	explainSlowestRelatedPick(t, ctx, runner, srv, project, creates, warm)

	t.Logf("a create's gate and check together, warm: p95 %v against %v, p99 %v against %v",
		relatedTimingRound(together.p95), relatedCreateBudgetP95, relatedTimingRound(together.p99), relatedCreateBudgetP99)
	if together.p95 > relatedCreateBudgetP95 || together.p99 > relatedCreateBudgetP99 {
		t.Errorf("a create's gate and check together took p95 %v and p99 %v warm, over the budget of %v and %v: the table above names each step's share",
			relatedTimingRound(together.p95), relatedTimingRound(together.p99), relatedCreateBudgetP95, relatedCreateBudgetP99)
	}
}

// The steps of the gate's read that relatedStatementClock times by the text of their statements.
const (
	relatedStepGateKeys  = "the gate's key-word read"
	relatedStepGateScore = "the gate's scoring statement"
)

// relatedStatementClock is the measurement pool's tracer. It times each statement of a step it
// names by the statement's text (steps), summed by step since the last take, and hands every
// statement and every release on to the tracer the store's own pool runs, so the pool reads and
// releases as production's does.
type relatedStatementClock struct {
	pgx.QueryTracer
	steps map[string]string
	mu    sync.Mutex
	took  map[string]time.Duration
}

// newRelatedStatementClock is a clock of the gate's key-word read (duplicateKeyLexemesQuery) and
// its scoring statement, the one of duplicateScoreQuery and duplicateEqualLexemesQuery it sends.
func newRelatedStatementClock() *relatedStatementClock {
	return &relatedStatementClock{
		steps: map[string]string{
			duplicateKeyLexemesQuery:   relatedStepGateKeys,
			duplicateScoreQuery:        relatedStepGateScore,
			duplicateEqualLexemesQuery: relatedStepGateScore,
		},
		took: map[string]time.Duration{},
	}
}

// relatedStatementStarted carries a timed statement's step and start from TraceQueryStart to its
// TraceQueryEnd, which pgx calls with the context TraceQueryStart answered.
type relatedStatementStarted struct {
	step string
	at   time.Time
}

type relatedStatementStartedKey struct{}

func (c *relatedStatementClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	if step, timed := c.steps[data.SQL]; timed {
		ctx = context.WithValue(ctx, relatedStatementStartedKey{}, relatedStatementStarted{step: step, at: time.Now()})
	}
	return ctx
}

func (c *relatedStatementClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if started, timed := ctx.Value(relatedStatementStartedKey{}).(relatedStatementStarted); timed {
		c.mu.Lock()
		c.took[started.step] += time.Since(started.at)
		c.mu.Unlock()
	}
	c.QueryTracer.TraceQueryEnd(ctx, conn, data)
}

// TraceRelease hands a release on to the store's own tracer, which overwrites a released
// connection's large arguments on the caller's time, as it does in production (store's
// argumentReleaser), so a pick of a long spec pays here what it pays there.
func (c *relatedStatementClock) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if releases, ok := c.QueryTracer.(pgxpool.ReleaseTracer); ok {
		releases.TraceRelease(pool, data)
	}
}

// take answers the time each step's statements took since the last take, a step none of whose
// statements ran left out, and starts the next span.
func (c *relatedStatementClock) take() map[string]time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	took := c.took
	c.took = map[string]time.Duration{}
	return took
}

// relatedPickTimingStore is a store on the measurement database whose every connection runs with
// JIT off, as production's Cloud SQL runs and as benchtime.Open's connection does: under the
// default jit = on a reading times compilation production never pays. Its tracer is clock, around
// the tracer the store's own pool runs.
func relatedPickTimingStore(t *testing.T, databaseURL string, clock *relatedStatementClock) *store.Store {
	t.Helper()
	return storetest.Reopened(t, benchtime.OpenStore(t, databaseURL), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
		clock.QueryTracer = config.ConnConfig.Tracer
		config.ConnConfig.Tracer = clock
	})
}

// drainForRelatedPickTiming leaves search_items holding every committed write, as the worker
// keeps it within about a second, and analyzes it where the drain wrote to it. A fill that is not
// done fails the test: the gate then reads each issue's text from the issue's own rows, which is
// not the read a server whose fill is done makes.
func drainForRelatedPickTiming(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(ctx, `select done from search_items_fill`).Scan(&done); err != nil {
		t.Fatalf("read whether the search items fill is done: %v", err)
	}
	if !done {
		t.Fatal("the search items fill is not done, so the gate would read each issue's text from its own row: let a server's boot run the fill to its end, then measure")
	}
	drained := 0
	for {
		taken, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			t.Fatalf("drain search_items_queue: %v", err)
		}
		drained += taken
		if taken < store.SearchItemsQueueBatch {
			break
		}
	}
	if drained > 0 {
		if _, err := database.Pool.Exec(ctx, `analyze search_items`); err != nil {
			t.Fatalf("analyze search_items after the drain: %v", err)
		}
	}
	t.Logf("drained %d rows of search_items_queue before measuring", drained)
}

// requireRelatedPickProjectFilled fails the test where project is still on the word counts'
// not-filled list: its picks then count search_items live (relatedTermCountsSQL), which is not the
// read a create in a filled project makes.
func requireRelatedPickProjectFilled(t *testing.T, ctx context.Context, database *store.Store, project string) {
	t.Helper()
	var listed bool
	if err := database.Pool.QueryRow(ctx, `select `+store.SearchWordCountsListedSQL, project).Scan(&listed); err != nil {
		t.Fatalf("read whether %s is on the word counts' not-filled list: %v", project, err)
	}
	if listed {
		t.Fatalf("%s is still on the word counts' not-filled list, so its picks would count search_items live: let a server run the walk (store.FillSearchWordCounts) to its end, then measure", project)
	}
}

// relatedPickCreate is one create the measurement reads: an issue's key, title and spec, its
// parent (empty for none), the actor that created it, and that actor's projects as a write's
// caller reads them.
type relatedPickCreate struct {
	key, title, spec, parent string
	who                      model.Actor
	viewer                   model.Viewer
}

// relatedPickTimingCreates reads relatedPickTimingTexts creates of project (relatedPickTimingCreatesSQL)
// on conn, and resolves each creator's projects on pool as a stored author's are resolved
// (access.RecordedViewer). A creator who cannot read project fails the test: every count would
// then be of nothing.
func relatedPickTimingCreates(t *testing.T, ctx context.Context, conn *pgx.Conn, pool *store.Pool, project string) []relatedPickCreate {
	t.Helper()
	rows, err := conn.Query(ctx, relatedPickTimingCreatesSQL, project, relatedPickTimingTexts)
	if err != nil {
		t.Fatalf("read the texts of %s's issues: %v", project, err)
	}
	type stored struct{ key, title, spec, createdBy, parent string }
	texts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var text stored
		err := row.Scan(&text.key, &text.title, &text.spec, &text.createdBy, &text.parent)
		return text, err
	})
	if err != nil {
		t.Fatalf("read the texts of %s's issues: %v", project, err)
	}
	if len(texts) < relatedPickTimingTexts {
		t.Fatalf("%s holds %d issues, and the measurement reads %d creates", project, len(texts), relatedPickTimingTexts)
	}
	viewers := map[string]model.Viewer{}
	creates := make([]relatedPickCreate, 0, len(texts))
	for _, text := range texts {
		create := relatedPickCreate{key: text.key, title: text.title, spec: text.spec, parent: text.parent}
		if err := json.Unmarshal([]byte(text.createdBy), &create.who); err != nil {
			t.Fatalf("read the creator of %s: %v", text.key, err)
		}
		viewer, resolved := viewers[text.createdBy]
		if !resolved {
			viewer, err = access.RecordedViewer(ctx, pool, create.who)
			if err != nil {
				t.Fatalf("resolve the projects of %s's creator: %v", text.key, err)
			}
			if !slices.Contains(viewer.Sees, project) {
				t.Fatalf("%s's creator %s does not read %s, so no pick would count anything", text.key, create.who.ID, project)
			}
			viewers[text.createdBy] = viewer
			t.Logf("creator %s %s: reads %d projects, restricted %t", create.who.Kind, create.who.ID, len(viewer.Sees), viewer.Restricted)
		}
		create.viewer = viewer
		creates = append(creates, create)
	}
	return creates
}

// relatedPickReading is one create's times, with what the check's pick read: N, the text's
// lexemes and the terms it chose. Each flag says a step ran: parented the ancestor read, for a
// create with a parent; gateKeyed and gateScored the gate's key-word read and scoring statement,
// which a read its bound ended may not have reached; keywordRan the check's keyword legs, which a
// pick that chose no term sends none of. gateCut is a gate read the measurement's bound ended.
type relatedPickReading struct {
	create                                      int
	ancestors, gateRead, gateKeys, gateScore    time.Duration
	checkPick, keyword, fill, gatePick          time.Duration
	parented, gateKeyed, gateScored, keywordRan bool
	gateCut                                     bool
	items, lexemes, terms                       int
}

// check is what the create waits on for its related-item check's keyword half: the check's pick,
// its keyword legs and its work after its choice.
func (r relatedPickReading) check() time.Duration { return r.checkPick + r.keyword + r.fill }

// together is what the create waits on for both steps: the gate's whole read and the check.
func (r relatedPickReading) together() time.Duration { return r.gateRead + r.check() }

// read times one create's steps in the order the create runs them, the gate's pick alone last.
// The gate's read takes nearCopyGateBound rather than production's duplicateGateTimeout, so a read
// past production's bound is timed whole rather than cut; a read past nearCopyGateBound is ended
// there and counted (gateCut), and every other failure of a step fails the test.
func (create relatedPickCreate) read(
	t *testing.T, ctx context.Context, srv *server, clock *relatedStatementClock, project string, index int,
) relatedPickReading {
	t.Helper()
	reading := relatedPickReading{create: index}
	var ancestors []string
	if create.parent != "" {
		started := time.Now()
		chain, err := refs.IssueAncestors(ctx, srv.deps.Store.Pool, create.parent)
		reading.ancestors, reading.parented = time.Since(started), true
		if err != nil {
			t.Fatalf("the ancestor read for %s under %s: %v", create.key, create.parent, err)
		}
		ancestors = append([]string{create.parent}, chain...)
	}

	clock.take()
	started := time.Now()
	_, err := srv.readDuplicateCandidates(ctx, create.who, create.viewer, project, create.title, create.spec, ancestors,
		nearCopyGateBound, duplicateNudgeScore)
	reading.gateRead = time.Since(started)
	switch {
	case err == nil:
	case nearCopyBoundHit(err):
		reading.gateCut = true
	default:
		t.Fatalf("the gate's read for %s: %v", create.key, err)
	}
	statements := clock.take()
	reading.gateKeys, reading.gateKeyed = statements[relatedStepGateKeys]
	reading.gateScore, reading.gateScored = statements[relatedStepGateScore]

	input := relatedInput{project: project, text: create.title + "\n" + create.spec, title: create.title,
		source: suggestionSource{kind: "issue", issueKey: create.key}}
	started = time.Now()
	picked, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, input.text, input.title,
		relatedExclusion{issueKey: create.key}, model.Actor{}, create.viewer, dropUnheldTerms)
	reading.checkPick = time.Since(started)
	if err != nil {
		t.Fatalf("the check's pick for %s: %v", create.key, err)
	}
	reading.items, reading.lexemes, reading.terms = picked.Items, picked.TextLexemes, len(picked.Terms)
	var results []displaymodel.SearchResult
	if !picked.NoLexemes && len(picked.Terms) > 0 {
		started = time.Now()
		response, err := srv.relatedKeywordSearch(ctx, project, create.viewer, picked, input.excluded())
		reading.keyword, reading.keywordRan = time.Since(started), true
		if err != nil {
			t.Fatalf("the check's keyword legs for %s: %v", create.key, err)
		}
		results = response.Results
	}
	started = time.Now()
	srv.fillRelatedItems(ctx, input, results, &model.Suggestions{})
	reading.fill = time.Since(started)

	started = time.Now()
	if _, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, duplicateGateText(create.title, create.spec), create.title,
		relatedExclusion{}, create.who, create.viewer, priceUnheldTerms); err != nil {
		t.Fatalf("the gate's pick for %s: %v", create.key, err)
	}
	reading.gatePick = time.Since(started)
	return reading
}

// logRelatedPickCensus prints what the measurement read: the project's rows of search_items, the N
// the check's picks counted, the sizes of the texts and of their lexemes, the terms each check
// chose, and how many creates read a parent's ancestors.
func logRelatedPickCensus(t *testing.T, ctx context.Context, conn *pgx.Conn, project string, creates []relatedPickCreate, readings []relatedPickReading) {
	t.Helper()
	var projectRows, allRows int
	if err := conn.QueryRow(ctx, `select count(*) filter (where project_key = $1), count(*) from search_items`, project).
		Scan(&projectRows, &allRows); err != nil {
		t.Fatalf("count the rows of search_items: %v", err)
	}
	items, lexemes, terms, bytes := []int{}, []int{}, []int{}, []int{}
	parented := 0
	for _, reading := range readings {
		create := creates[reading.create]
		items, lexemes, terms = append(items, reading.items), append(lexemes, reading.lexemes), append(terms, reading.terms)
		bytes = append(bytes, len(create.title)+1+len(create.spec))
		if reading.parented {
			parented++
		}
	}
	t.Logf("census: search_items holds %d rows, %d of them %s's; the check's picks counted N p50 %d, max %d; "+
		"the texts hold p50 %d and at most %d bytes, and p50 %d and at most %d lexemes; the check chose p50 %d and at most %d terms; "+
		"%d of %d creates read their parent's ancestors",
		allRows, projectRows, project, relatedMedianOf(items), slices.Max(items),
		relatedMedianOf(bytes), slices.Max(bytes), relatedMedianOf(lexemes), slices.Max(lexemes),
		relatedMedianOf(terms), slices.Max(terms), parented, len(readings))
}

// relatedMedianOf is the middle of values, the lower one of an even count.
func relatedMedianOf(values []int) int {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)-1)/2]
}

// relatedSpread is p50, p95, p99 and the slowest of a step's readings, each the reading at its
// nearest rank.
type relatedSpread struct {
	p50, p95, p99, slowest time.Duration
}

func relatedSpreadOf(times []time.Duration) relatedSpread {
	sorted := slices.Sorted(slices.Values(times))
	at := func(percent int) time.Duration { return sorted[(len(sorted)*percent+99)/100-1] }
	return relatedSpread{p50: at(50), p95: at(95), p99: at(99), slowest: sorted[len(sorted)-1]}
}

// relatedTimingRound is a reading as the table prints it, to a tenth of a millisecond.
func relatedTimingRound(d time.Duration) time.Duration { return d.Round(100 * time.Microsecond) }

// logRelatedPickTimings prints one table of each step's spread over readings, under pass, with how
// many checks chose no term, how many gate reads took longer than production's bound and how many
// of those the measurement's bound ended, and answers the spread of a create's gate and check
// together. A step's row reads only the creates that ran it (relatedPickReading's flags); every
// other row reads every create.
func logRelatedPickTimings(t *testing.T, pass string, readings []relatedPickReading) relatedSpread {
	t.Helper()
	steps := []struct {
		name string
		of   func(relatedPickReading) (time.Duration, bool)
	}{
		{"the ancestor read, before the gate", func(r relatedPickReading) (time.Duration, bool) { return r.ancestors, r.parented }},
		{relatedStepGateKeys, func(r relatedPickReading) (time.Duration, bool) { return r.gateKeys, r.gateKeyed }},
		{relatedStepGateScore, func(r relatedPickReading) (time.Duration, bool) { return r.gateScore, r.gateScored }},
		{"the gate's whole read", func(r relatedPickReading) (time.Duration, bool) { return r.gateRead, true }},
		{"the gate's pick, as the creator", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick, true }},
		{"the check's pick, as nobody", func(r relatedPickReading) (time.Duration, bool) { return r.checkPick, true }},
		{"a create's two picks", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick + r.checkPick, true }},
		{"the check's keyword legs", func(r relatedPickReading) (time.Duration, bool) { return r.keyword, r.keywordRan }},
		{"the check's work after its choice (fillRelatedItems)", func(r relatedPickReading) (time.Duration, bool) { return r.fill, true }},
		{"the check, as the create waits on it", func(r relatedPickReading) (time.Duration, bool) { return r.check(), true }},
		{"a create's gate and check together", func(r relatedPickReading) (time.Duration, bool) { return r.together(), true }},
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "step\treadings\tp50\tp95\tp99\tslowest")
	together := make([]time.Duration, 0, len(readings))
	for _, step := range steps {
		times := make([]time.Duration, 0, len(readings))
		for _, reading := range readings {
			if took, read := step.of(reading); read {
				times = append(times, took)
			}
		}
		if len(times) == 0 {
			_, _ = fmt.Fprintf(columns, "%s\t0\t\t\t\t\n", step.name)
			continue
		}
		spread := relatedSpreadOf(times)
		_, _ = fmt.Fprintf(columns, "%s\t%d\t%v\t%v\t%v\t%v\n", step.name, len(times), relatedTimingRound(spread.p50),
			relatedTimingRound(spread.p95), relatedTimingRound(spread.p99), relatedTimingRound(spread.slowest))
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the table of %s: %v", pass, err)
	}
	noTerm, pastBound, cut := 0, 0, 0
	for _, reading := range readings {
		together = append(together, reading.together())
		if !reading.keywordRan {
			noTerm++
		}
		if reading.gateRead > duplicateGateTimeout {
			pastBound++
		}
		if reading.gateCut {
			cut++
		}
	}
	t.Logf("%s, %d creates (%d checks chose no term; %d gate reads took longer than production's %v bound, %d of them ended at the measurement's %v):\n%s",
		pass, len(readings), noTerm, pastBound, duplicateGateTimeout, cut, nearCopyGateBound, table.String())
	return relatedSpreadOf(together)
}

// explainSlowestRelatedPick prints EXPLAIN (ANALYZE, BUFFERS) of the count read of the slowest
// warm pick, the gate's or the check's, for that pick's text, reader and exclusion, and of the
// same read for the one lexeme of that text the most rows of the project hold, on the measurement
// connection (benchtime.Runner.AfterSeries, relatedCountReadStatements).
func explainSlowestRelatedPick(
	t *testing.T, ctx context.Context, runner *benchtime.Runner, srv *server, project string,
	creates []relatedPickCreate, readings []relatedPickReading,
) {
	t.Helper()
	slowest, gate, took := readings[0], true, time.Duration(-1)
	for _, reading := range readings {
		if reading.gatePick > took {
			slowest, gate, took = reading, true, reading.gatePick
		}
		if reading.checkPick > took {
			slowest, gate, took = reading, false, reading.checkPick
		}
	}
	create := creates[slowest.create]
	pick, text, exclude, who := "the check's pick", create.title+"\n"+create.spec, relatedExclusion{issueKey: create.key}, model.Actor{}
	if gate {
		pick, text, exclude, who = "the gate's pick", duplicateGateText(create.title, create.spec), relatedExclusion{}, create.who
	}
	lexemes := relatedPickLexemes(t, ctx, srv.deps.Store.Pool, text, create.title)
	runner.AfterSeries(t, fmt.Sprintf("the count read of the slowest warm pick, %s for %s, %v over %d lexemes",
		pick, create.key, relatedTimingRound(took), len(lexemes)),
		relatedCountReadStatements(t, ctx, runner, project, lexemes, exclude, who, create.viewer))

	if len(lexemes) == 0 {
		t.Logf("%s for %s counted no lexeme, so no word of it is the most common", pick, create.key)
		return
	}
	_, df, err := srv.readRelatedTermCounts(ctx, srv.deps.Store.Pool, project, lexemes, exclude, who, create.viewer)
	if err != nil {
		t.Fatalf("count the lexemes of %s for %s: %v", pick, create.key, err)
	}
	commonest := lexemes[0]
	for _, lexeme := range lexemes[1:] {
		if df[lexeme] > df[commonest] || (df[lexeme] == df[commonest] && lexeme < commonest) {
			commonest = lexeme
		}
	}
	runner.AfterSeries(t, fmt.Sprintf("the count read of the most common word of %s for %s, %q, which %d rows hold",
		pick, create.key, commonest, df[commonest]),
		relatedCountReadStatements(t, ctx, runner, project, []string{commonest}, exclude, who, create.viewer))
}

// relatedCountReadStatements is the count read of a pick of lexemes by who under viewer's
// projects, leaving exclude out, as readRelatedTermCounts sends it for a project off the not-filled
// list and bound as it binds it now: the kept counts, the queue, and the set statement over the
// queue and its live rows, read on the measurement connection. The live rows' own reads
// (store.SearchItemLiveRows) are not among them: they read the queued items alone, and nothing
// writes to the measurement database once the drain before the measurement has emptied the queue.
func relatedCountReadStatements(
	t *testing.T, ctx context.Context, runner *benchtime.Runner, project string, lexemes []string, exclude relatedExclusion,
	who model.Actor, viewer model.Viewer,
) []benchtime.Statement {
	t.Helper()
	queued, err := readRelatedTermQueue(ctx, runner.Conn())
	if err != nil {
		t.Fatalf("read search_items_queue for the count read: %v", err)
	}
	live, err := store.SearchItemLiveRows(ctx, runner.Conn(), queued)
	if err != nil {
		t.Fatalf("read the live rows of %d queued items for the count read: %v", len(queued), err)
	}
	return []benchtime.Statement{
		{SQL: relatedTermKeptSQL, Args: []any{project, lexemes}},
		{SQL: relatedTermQueueSQL},
		{SQL: relatedTermSetSQL, Args: relatedTermSetArguments(project, lexemes, exclude, who, viewer, queued, live)},
	}
}

// relatedPickLexemes is the lexemes pickRelatedTerms counts for text: relatedTermsSQL's, numbers
// and hashes left out (relatedNoise).
func relatedPickLexemes(t *testing.T, ctx context.Context, pool *store.Pool, text, title string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, relatedTermsSQL, text, title)
	if err != nil {
		t.Fatalf("read the lexemes of the slowest pick's text: %v", err)
	}
	defer rows.Close()
	lexemes := []string{}
	for rows.Next() {
		var candidate relatedCandidate
		if err := rows.Scan(&candidate.Lexeme, &candidate.tf, &candidate.quoted, &candidate.Surface); err != nil {
			t.Fatalf("read the lexemes of the slowest pick's text: %v", err)
		}
		if !relatedNoise(candidate.Lexeme) {
			lexemes = append(lexemes, candidate.Lexeme)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the lexemes of the slowest pick's text: %v", err)
	}
	return lexemes
}
