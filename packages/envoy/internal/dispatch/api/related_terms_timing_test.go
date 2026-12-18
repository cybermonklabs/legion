package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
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
// with its title, its primary document's latest markdown and the actor that created it.
const relatedPickTimingCreatesSQL = `
select i.key, i.title, coalesce(v.markdown, ''), i.created_by::text
  from issues i
  left join artifacts a on a.issue_key = i.key and a.is_primary and a.kind = 'doc'
  left join lateral (
    select v.markdown from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
  ) v on true
 where i.project_key = $1
 order by md5(i.key), i.key
 limit $2`

// TestRelatedTermsPickTimingOnTheSeededDatabase times, on the seeded measurement database
// (benchtime), what a create waits on for its two keyword steps, whose term picker counts each
// frequency live over search_items (pickRelatedTerms). Each of relatedPickTimingTexts issues
// of the largest project lends its title and spec to one create, read as the create reads it: the
// near-copy gate as the issue's creator under the creator's projects, with nothing left out, and
// the related-item check as a reader who proves no author under the same projects, with the
// issue and what it owns left out, as a check leaves out the issue its create made.
//
// For each create it times the gate's whole read (readDuplicateCandidates), the check's pick, the
// check's keyword statement over that pick (relatedKeywordSearch) and, apart, the gate's pick
// alone. It prints p50, p95, p99 and the slowest of each, of the two picks of a create, of the
// check's keyword stage (its pick and its statement) and of each create's gate and keyword stage
// together, which it holds to relatedCreateBudgetP95 and relatedCreateBudgetP99. It prints them
// first for a pass that reads each text once with nothing warmed, then for
// relatedPickTimingRounds rounds after it, and the budget is held on those warm rounds: a server
// that takes creates all day holds search_items and its owners' tables in its cache, where the
// first pass reads pages wherever the seed and the drain left them. That pass is not a cold
// reading either: neither the server's cache nor the machine's can be emptied from here. The
// check's meaning stage, which runs beside its keyword stage, is not measured: the measurement
// database has no embedder. Last it prints EXPLAIN (ANALYZE, BUFFERS) of the count statement of
// the slowest warm pick (relatedTermCountsSQL).
//
// The server reads as production's does, where the search items worker runs: no read drains
// search_items_queue first, so the test drains it once before it measures, and it fails where the
// search items fill is not done. Its verdict is wall time, so it runs only where
// DISPATCH_BENCH_TIMING is set as well as DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestRelatedTermsPickTimingOnTheSeededDatabase(t *testing.T) {
	// Not parallel: it holds each create's wall time to 250 ms at p95 and 1 s at p99, which a reading taken beside another test's work would miss.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	project := runner.Subjects().Project
	database := relatedPickTimingStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	ctx := context.Background()
	drainForRelatedPickTiming(t, ctx, database)
	creates := relatedPickTimingCreates(t, ctx, runner.Conn(), database.Pool, project)
	srv := directServer(Deps{Store: database, SearchItemsWorkerRuns: true})

	first := make([]relatedPickReading, 0, len(creates))
	for index, create := range creates {
		first = append(first, create.read(t, ctx, srv, project, index))
	}
	logRelatedPickCensus(t, ctx, runner.Conn(), project, creates, first)
	logRelatedPickTimings(t, "the first pass, each text once with nothing warmed", first)

	warm := make([]relatedPickReading, 0, len(creates)*relatedPickTimingRounds)
	for range relatedPickTimingRounds {
		for index, create := range creates {
			warm = append(warm, create.read(t, ctx, srv, project, index))
		}
	}
	together := logRelatedPickTimings(t, fmt.Sprintf("%d warm rounds after the first pass", relatedPickTimingRounds), warm)

	explainSlowestRelatedPick(t, ctx, runner, database.Pool, project, creates, warm)

	t.Logf("a create's gate and check together, warm: p95 %v against %v, p99 %v against %v",
		relatedTimingRound(together.p95), relatedCreateBudgetP95, relatedTimingRound(together.p99), relatedCreateBudgetP99)
	if together.p95 > relatedCreateBudgetP95 || together.p99 > relatedCreateBudgetP99 {
		t.Errorf("a create's gate and check together took p95 %v and p99 %v warm, over the budget of %v and %v: the table above names each step's share",
			relatedTimingRound(together.p95), relatedTimingRound(together.p99), relatedCreateBudgetP95, relatedCreateBudgetP99)
	}
}

// relatedPickTimingStore is a store on the measurement database whose every connection runs with
// JIT off, as production's Cloud SQL runs and as benchtime.Open's connection does: under the
// default jit = on a reading times compilation production never pays.
func relatedPickTimingStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	return storetest.Reopened(t, benchtime.OpenStore(t, databaseURL), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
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

// relatedPickCreate is one create the measurement reads: an issue's key, title and spec, the
// actor that created it, and that actor's projects as a write's caller reads them.
type relatedPickCreate struct {
	key, title, spec string
	who              model.Actor
	viewer           model.Viewer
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
	type stored struct{ key, title, spec, createdBy string }
	texts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var text stored
		err := row.Scan(&text.key, &text.title, &text.spec, &text.createdBy)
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
		create := relatedPickCreate{key: text.key, title: text.title, spec: text.spec}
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
// lexemes and the terms it chose. keywordRan is false where the pick chose no term, so the check
// sent no keyword statement.
type relatedPickReading struct {
	create                                 int
	gateRead, checkPick, keyword, gatePick time.Duration
	keywordRan                             bool
	items, lexemes, terms                  int
}

// together is what the create waits on for both steps: the gate's whole read and the check's
// keyword stage, its pick and its statement.
func (r relatedPickReading) together() time.Duration { return r.gateRead + r.checkPick + r.keyword }

// read times one create's steps in the order the create runs them, the gate's pick alone last.
// The gate's read takes nearCopyGateBound rather than production's duplicateGateTimeout, so a read
// past production's bound is timed whole rather than cut; each table counts those reads.
func (create relatedPickCreate) read(t *testing.T, ctx context.Context, srv *server, project string, index int) relatedPickReading {
	t.Helper()
	reading := relatedPickReading{create: index}
	started := time.Now()
	if _, err := srv.readDuplicateCandidates(ctx, create.who, create.viewer, project, create.title, create.spec, nil,
		nearCopyGateBound, duplicateNudgeScore); err != nil {
		t.Fatalf("the gate's read for %s: %v", create.key, err)
	}
	reading.gateRead = time.Since(started)

	started = time.Now()
	picked, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, create.title+"\n"+create.spec, create.title,
		relatedExclusion{issueKey: create.key}, model.Actor{}, create.viewer, dropUnheldTerms)
	reading.checkPick = time.Since(started)
	if err != nil {
		t.Fatalf("the check's pick for %s: %v", create.key, err)
	}
	reading.items, reading.lexemes, reading.terms = picked.Items, picked.TextLexemes, len(picked.Terms)
	if !picked.NoLexemes && len(picked.Terms) > 0 {
		started = time.Now()
		if _, err := srv.relatedKeywordSearch(ctx, project, create.viewer, picked, []string{"issue:" + create.key}); err != nil {
			t.Fatalf("the check's keyword statement for %s: %v", create.key, err)
		}
		reading.keyword, reading.keywordRan = time.Since(started), true
	}

	started = time.Now()
	if _, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, duplicateGateText(create.title, create.spec), create.title,
		relatedExclusion{}, create.who, create.viewer, priceUnheldTerms); err != nil {
		t.Fatalf("the gate's pick for %s: %v", create.key, err)
	}
	reading.gatePick = time.Since(started)
	return reading
}

// logRelatedPickCensus prints what the measurement read: the project's rows of search_items, the N
// the check's picks counted, the sizes of the texts and of their lexemes, and the terms each check
// chose.
func logRelatedPickCensus(t *testing.T, ctx context.Context, conn *pgx.Conn, project string, creates []relatedPickCreate, readings []relatedPickReading) {
	t.Helper()
	var projectRows, allRows int
	if err := conn.QueryRow(ctx, `select count(*) filter (where project_key = $1), count(*) from search_items`, project).
		Scan(&projectRows, &allRows); err != nil {
		t.Fatalf("count the rows of search_items: %v", err)
	}
	items, lexemes, terms, bytes := []int{}, []int{}, []int{}, []int{}
	for _, reading := range readings {
		create := creates[reading.create]
		items, lexemes, terms = append(items, reading.items), append(lexemes, reading.lexemes), append(terms, reading.terms)
		bytes = append(bytes, len(create.title)+1+len(create.spec))
	}
	t.Logf("census: search_items holds %d rows, %d of them %s's; the check's picks counted N p50 %d, max %d; "+
		"the texts hold p50 %d and at most %d bytes, and p50 %d and at most %d lexemes; the check chose p50 %d and at most %d terms",
		allRows, projectRows, project, relatedMedianOf(items), slices.Max(items),
		relatedMedianOf(bytes), slices.Max(bytes), relatedMedianOf(lexemes), slices.Max(lexemes),
		relatedMedianOf(terms), slices.Max(terms))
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
// many checks chose no term and how many gate reads took longer than production's bound, and
// answers the spread of a create's gate and check together. The keyword statement's row reads only
// the creates whose pick chose a term; every other row reads every create.
func logRelatedPickTimings(t *testing.T, pass string, readings []relatedPickReading) relatedSpread {
	t.Helper()
	steps := []struct {
		name string
		of   func(relatedPickReading) (time.Duration, bool)
	}{
		{"the gate's pick, as the creator", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick, true }},
		{"the check's pick, as nobody", func(r relatedPickReading) (time.Duration, bool) { return r.checkPick, true }},
		{"a create's two picks", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick + r.checkPick, true }},
		{"the gate's whole read", func(r relatedPickReading) (time.Duration, bool) { return r.gateRead, true }},
		{"the check's keyword statement", func(r relatedPickReading) (time.Duration, bool) { return r.keyword, r.keywordRan }},
		{"the check's keyword stage", func(r relatedPickReading) (time.Duration, bool) { return r.checkPick + r.keyword, true }},
		{"a create's gate and check together", func(r relatedPickReading) (time.Duration, bool) { return r.together(), true }},
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(columns, "step\treadings\tp50\tp95\tp99\tslowest")
	together := make([]time.Duration, 0, len(readings))
	for _, step := range steps {
		times := make([]time.Duration, 0, len(readings))
		for _, reading := range readings {
			if took, read := step.of(reading); read {
				times = append(times, took)
			}
		}
		if len(times) == 0 {
			fmt.Fprintf(columns, "%s\t0\t\t\t\t\n", step.name)
			continue
		}
		spread := relatedSpreadOf(times)
		fmt.Fprintf(columns, "%s\t%d\t%v\t%v\t%v\t%v\n", step.name, len(times), relatedTimingRound(spread.p50),
			relatedTimingRound(spread.p95), relatedTimingRound(spread.p99), relatedTimingRound(spread.slowest))
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the table of %s: %v", pass, err)
	}
	noTerm, pastBound := 0, 0
	for _, reading := range readings {
		together = append(together, reading.together())
		if !reading.keywordRan {
			noTerm++
		}
		if reading.gateRead > duplicateGateTimeout {
			pastBound++
		}
	}
	t.Logf("%s, %d creates (%d checks chose no term; %d gate reads took longer than production's %v bound):\n%s",
		pass, len(readings), noTerm, pastBound, duplicateGateTimeout, table.String())
	return relatedSpreadOf(together)
}

// explainSlowestRelatedPick prints EXPLAIN (ANALYZE, BUFFERS) of the count statement of the slowest
// warm pick, the gate's or the check's, bound as countRelatedTerms binds it for that pick's text,
// reader and exclusion, on the measurement connection (benchtime.Runner.AfterOnce).
func explainSlowestRelatedPick(
	t *testing.T, ctx context.Context, runner *benchtime.Runner, pool *store.Pool, project string,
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
	lexemes := relatedPickLexemes(t, ctx, pool, text, create.title)
	runner.AfterOnce(t, fmt.Sprintf("the count statement of the slowest warm pick, %s for %s, %v over %d lexemes",
		pick, create.key, relatedTimingRound(took), len(lexemes)), benchtime.Statement{
		SQL: relatedTermCountsSQL,
		Args: []any{lexemes, project, exclude.issueKey, (*string)(nil),
			refs.VisibilityArg(who), access.VisibilityArgument(create.viewer)},
	})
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
