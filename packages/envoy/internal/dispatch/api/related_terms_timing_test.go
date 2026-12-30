//go:build measure

package api

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// relatedPickTimingTexts is how many issues of the largest project lend their title and spec as the
// text of one create each, and relatedPickTimingRounds how many warm rounds read each of them: each
// step then has 400 warm readings, so its p99 is the fifth slowest rather than the second. The smoke
// switch shrinks the texts (keptCountsSmoke).
var relatedPickTimingTexts = 200

const (
	relatedPickTimingRounds = 2

	// nearCopyGateBound is the bound a measured gate read takes in place of production's
	// duplicateGateTimeout: a read cut off at production's bound measures nothing past it, so a read
	// is timed whole up to this bound and counted as cut beyond it.
	nearCopyGateBound = time.Minute

	// relatedCreateBudgetP95 and relatedCreateBudgetP99 bound a create's near-copy gate and
	// related-item check together, summed for each create before the percentiles: half of the
	// write family's 500 ms at p95 and 2 s at p99.
	relatedCreateBudgetP95 = 250 * time.Millisecond
	relatedCreateBudgetP99 = time.Second

	// relatedGateControlDelay is what the control adds to each measured gate before it judges the
	// budget again, which must then fail.
	relatedGateControlDelay = 300 * time.Millisecond
)

func relatedOverBudget(together relatedSpread) bool {
	return together.p95 > relatedCreateBudgetP95 || together.p99 > relatedCreateBudgetP99
}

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
// (benchtime), what a create waits on for its near-copy gate and its related-item check, whose term
// pickers read the word counts the database keeps (pickRelatedTerms, readRelatedTermCounts). Each
// of relatedPickTimingTexts issues of the largest project lends its title, its spec and its parent
// to one create, read as the create reads it: the near-copy gate as the issue's creator under the
// creator's projects, with nothing left out, and the related-item check as a reader who proves no
// author under the same projects, with the issue and what it owns left out, as a check leaves out
// the issue its create made.
//
// The server has an embedder that answers each query call after a time drawn from production's
// query embedding times (relatedPacedEmbedder), so the check's meaning stage runs beside its
// keyword stage as production's does. For each create it times, in the order the create runs
// them: the read of its parent's ancestors (refs.IssueAncestors), where it has a parent; the gate's
// whole read (readDuplicateCandidates), and within it the gate's key-word read and its scoring
// statement, timed by the statements the measurement pool runs (relatedStatementClock); and the
// check as the create runs it (runRelatedCheck), on the embedding the create started before its
// gate (startRelatedEmbedding) and under the write's deadline on its meaning half
// (writeMeaningDeadline), with its embedding call, its keyword and meaning stages as its record
// holds them, and its keyword_matches, keyword and meaning statements. Then, apart, on pages that
// check has just read: the check's pick; its keyword stage (relatedKeywordSearch), which picks
// again in its own transaction, and that stage's two statements; its work after its choice
// (fillRelatedItems); and the gate's pick alone. It prints p50, p95, p99 and the slowest of each,
// each p95 and p99 also as a share of R5's, of the two picks of a create, of the check's keyword
// half summed from its keyword stage and its work after its choice, and of each create's gate and
// check together as the create runs them, which it holds to
// relatedCreateBudgetP95 and relatedCreateBudgetP99, with how each check answered. The ancestor
// read comes before the gate and is no part of the gate's time that a create's access-log line
// reports, so it is printed apart and summed into nothing. The measurement writes nothing: a
// create's own write and its check's records are in none of its times, and the check's deadline
// runs from the gate's end, where production's runs from the write's commit after it.
//
// It prints them first for a pass that reads each text once with nothing warmed, then for
// relatedPickTimingRounds rounds after it, and the budget is held on those warm rounds: a server
// that takes creates all day holds search_items and its owners' tables in its cache, where the
// first pass reads pages wherever the seed and the drain left them. That pass is not a cold
// reading either: neither the server's cache nor the machine's can be emptied from here. A gate
// read that the measurement's bound (nearCopyGateBound) ends is counted and timed at that bound,
// and the run goes on, so one slow read does not end a run of hours; each table says how many
// there were.
//
// Then it prints EXPLAIN (ANALYZE, BUFFERS) of the pick's count read (relatedCountReadStatements)
// for the slowest warm pick, and for that pick's most common word alone, and the delays the
// embedder drew beside production's. Last, for each statement of a create's two checks
// (keptCountsStatementList) and each check that sent it, it reads the plan Postgres makes for the
// values the median and the slowest of the warm creates that sent it bound, and the generic plan,
// and prints a verdict on the two for each (explainRelatedCreates).
//
// The server reads as production's does, where the search items worker runs: no read drains
// search_items_queue first, so the test drains it once before it measures. It fails where the
// measured project is still on the word counts'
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
	logKeptCountsPhase(t, "the drained queue and the creates' texts")
	drainForRelatedPickTiming(t, ctx, database)
	requireRelatedPickProjectFilled(t, ctx, database, project)
	embedder := newRelatedPacedEmbedder(t, ctx, runner, os.Getenv(relatedQueryDelaysEnv))
	creates := relatedPickTimingCreates(t, ctx, runner.Conn(), database.Pool, project)
	srv := relatedTimingServer(database, embedder)
	planning := keptCountsStatementsReadable(t, ctx, database.Pool)

	logKeptCountsPhase(t, "the first pass")
	var progress keptCountsProgress
	first := make([]relatedPickReading, 0, len(creates))
	for index, create := range creates {
		first = append(first, create.read(t, ctx, srv, clock, project, index))
		progress.note(t, "the first pass read %d of %d creates", index+1, len(creates))
	}
	logRelatedPickCensus(t, ctx, runner.Conn(), project, creates, first)
	logRelatedPickTimings(t, "the first pass, each text once with nothing warmed", first)

	warm := make([]relatedPickReading, 0, len(creates)*relatedPickTimingRounds)
	for round := range relatedPickTimingRounds {
		logKeptCountsPhase(t, fmt.Sprintf("warm round %d of %d", round+1, relatedPickTimingRounds))
		for index, create := range creates {
			warm = append(warm, create.read(t, ctx, srv, clock, project, index))
			progress.note(t, "warm round %d read %d of %d creates", round+1, index+1, len(creates))
		}
	}
	together := logRelatedPickTimings(t, fmt.Sprintf("%d warm rounds after the first pass", relatedPickTimingRounds), warm)
	logRelatedCreateLines(t, creates, first, warm)
	if planning {
		logRelatedPlanning(t, ctx, database.Pool)
	}

	plans := os.Getenv(relatedNoPlansEnv) == ""
	if plans {
		logKeptCountsPhase(t, "the plans of the slowest picks and of the creates")
		explainSlowestRelatedPick(t, ctx, runner, srv, project, creates, warm)
	}
	embedder.logDrawn(t)

	t.Logf("a create's gate and check together as the create runs them, warm: p95 %v against %v, p99 %v against %v",
		relatedTimingRound(together.p95), relatedCreateBudgetP95, relatedTimingRound(together.p99), relatedCreateBudgetP99)
	if relatedOverBudget(together) {
		keptCountsJudge(t)("a create's gate and check together took p95 %v and p99 %v warm, over the budget of %v and %v: the table above names each step's share",
			relatedTimingRound(together.p95), relatedTimingRound(together.p99), relatedCreateBudgetP95, relatedCreateBudgetP99)
	}
	slowed := make([]time.Duration, len(warm))
	for index, reading := range warm {
		slowed[index] = reading.together() + relatedGateControlDelay
	}
	control := relatedSpreadOf(slowed)
	t.Logf("control: with %v added to each near-copy gate, p95 %v and p99 %v against %v and %v: over the budget %t",
		relatedGateControlDelay, relatedTimingRound(control.p95), relatedTimingRound(control.p99), relatedCreateBudgetP95, relatedCreateBudgetP99, relatedOverBudget(control))
	if control.p95 <= relatedCreateBudgetP95 {
		t.Errorf("the control's p95 %v is within the budget of %v, so the judgement catches no slow gate", relatedTimingRound(control.p95), relatedCreateBudgetP95)
	}
	if plans {
		explainRelatedCreates(t, ctx, runner.Conn(), database.Pool, creates, warm)
	}
}

// relatedNoPlansEnv leaves the plans out, which take longer than the creates.
const relatedNoPlansEnv = "DISPATCH_BENCH_NO_PLANS"

// logRelatedCreateLines prints one CREATE line for each create of each pass, as tab-separated
// name=value fields in milliseconds. The gate's steps and the check's are those of the reads as the
// create ran them, each by its statement's time: the text's parse, the counts of its words, the
// gate's key words and score, the check's keyword_matches and keyword statements. gate_rest and
// stage_rest are what of the gate's read and of the check's keyword stage is in none of them: the
// connection, the transaction, the access read, the choice in Go and the asks' states. waited is
// what the check's answer came from, by the later of its keyword stage's end and the end of its wait
// for the meaning stage; after is the check's work after its choice (answerMS); and rest is the
// total less the gate, that wait and after. found and words are digests of what the gate and the
// check answered and of the words each chose.
func logRelatedCreateLines(t *testing.T, creates []relatedPickCreate, first, warm []relatedPickReading) {
	t.Helper()
	ms := func(d time.Duration) string { return strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 1, 64) }
	digest := func(texts ...string) string {
		sum := fnv.New64a()
		for _, text := range texts {
			_, _ = sum.Write([]byte(text + "\x00"))
		}
		return strconv.FormatUint(sum.Sum64(), 16)
	}
	for index, r := range slices.Concat(first, warm) {
		create, round := creates[r.create], index/len(creates)
		stage, _ := relatedStageTime(r.keywordStage)
		wait, _ := relatedStageTime(r.meaningStage)
		after, _ := relatedStageTime(r.answer)
		waited, held := "the wait for the model", wait
		if stage > wait {
			waited, held = "the keyword stage", stage
		}
		fields := []string{
			"round=" + strconv.Itoa(round), "key=" + create.key, "bytes=" + strconv.Itoa(len(create.title)+1+len(create.spec)),
			"lexemes=" + strconv.Itoa(r.lexemes), "total=" + ms(r.together()), "ancestors=" + ms(r.ancestors), "gate=" + ms(r.gateRead),
			"gate_parse=" + ms(r.gateParse), "gate_counts=" + ms(r.gateCounts), "gate_keys=" + ms(r.gateKeys), "gate_score=" + ms(r.gateScore),
			"gate_rest=" + ms(r.gateRead-r.gateParse-r.gateCounts-r.gateKeys-r.gateScore), "check=" + ms(r.checkRun), "stage=" + ms(stage),
			"parse=" + ms(r.runParse), "counts=" + ms(r.runCounts), "matches=" + ms(r.runMatches), "keyword=" + ms(r.runKeyword),
			"stage_rest=" + ms(stage-r.runParse-r.runCounts-r.runMatches-r.runKeyword), "wait_end=" + ms(wait), "waited=" + waited,
			"meaning_ran=" + strconv.FormatBool(r.runMeaningRan), "meaning=" + ms(r.runMeaning), "embed=" + ms(r.embedCall), "after=" + ms(after),
			"rest=" + ms(r.checkRun-held-after), "answer=" + r.checkAnswer, "found=" + digest(r.gateFound, r.checkFound), "words=" + digest(r.gateWords, r.checkWords),
		}
		t.Logf("CREATE\t%s", strings.Join(fields, "\t"))
	}
}

// logRelatedPlanning prints what the server counts since its statements' reset, before the first
// pass, for the 20 statements that took it the longest: calls, plans, and the whole time it spent
// planning and running them. pg_stat_statements writes a statement's constants as parameters, so a
// row is named by the statement of keptCountsStatementList whose text it shares the most of from the
// start, with how much of that text it shares, and by its own first words where it shares under 40
// characters. Every plan reads 0 on a server without pg_stat_statements.track_planning.
func logRelatedPlanning(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select btrim(s.query, e' \t\r\n'), s.calls, s.plans, s.total_plan_time, s.total_exec_time, current_setting('pg_stat_statements.track_planning')
		  from pg_stat_statements s
		  join pg_database d on d.oid = s.dbid and d.datname = current_database()
		 order by s.total_plan_time + s.total_exec_time desc
		 limit 20`)
	if err != nil {
		t.Fatalf("read the statements' planning times: %v", err)
	}
	defer rows.Close()
	var table strings.Builder
	var tracked string
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "statement\tshared text\tcalls\tplans\tplanning\trunning\tplanning a plan\trunning a call")
	for rows.Next() {
		var query string
		var calls, plans int64
		var planned, ran float64
		if err := rows.Scan(&query, &calls, &plans, &planned, &ran, &tracked); err != nil {
			t.Fatalf("read a statement's planning time: %v", err)
		}
		name, shared, whole := "", 0, 0
		for _, statement := range keptCountsStatementList {
			text := strings.TrimSpace(statement.sql)
			same := 0
			for same < min(len(text), len(query)) && text[same] == query[same] {
				same++
			}
			if same > shared {
				name, shared, whole = statement.variant, same, len(text)
			}
		}
		if shared < 40 {
			words := strings.Join(strings.Fields(query), " ")
			name = words[:min(len(words), 90)]
		}
		_, _ = fmt.Fprintf(columns, "%s\t%d of %d\t%d\t%d\t%.1f ms\t%.1f ms\t%.2f ms\t%.2f ms\n",
			name, shared, whole, calls, plans, planned, ran, planned/float64(max(plans, 1)), ran/float64(max(calls, 1)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statements' planning times: %v", err)
	}
	if err := columns.Flush(); err != nil {
		t.Fatal(err)
	}
	t.Logf("the server's own planning and running of its longest statements over every pass, track_planning %s:\n%s", tracked, table.String())
}

// The steps of a create that relatedStatementClock times by the text of their statements, each
// the sum of the statements keptCountsStatementList names it the step of.
const (
	relatedStepGateKeys  = "the gate's key-word read"
	relatedStepGateScore = "the gate's scoring statement"
	relatedStepMatches   = "the check's keyword_matches statement"
	relatedStepKeyword   = "the check's keyword statement"
	relatedStepMeaning   = "the check's meaning statement"
)

// The two checks of a create whose statements a reading keeps as they were sent (relatedSentKey).
const (
	relatedSentByGate  = "the gate"
	relatedSentByCheck = "the check"
)

// relatedStatementClock is the measurement pool's tracer. It times each statement
// keptCountsStatements names by the statement's text, summed by text since the last take, keeps
// the last statement of each text as it was sent, and hands every statement and every release on
// to the tracer the store's own pool runs, so the pool reads and releases as production's does.
type relatedStatementClock struct {
	pgx.QueryTracer
	mu   sync.Mutex
	took map[string]time.Duration
	sent map[string]relatedSentStatement
}

// relatedSentStatement is one statement as a read sent it: its text and its arguments.
type relatedSentStatement struct {
	sql  string
	args []any
}

// relatedSentKey names a statement as a create sent it: the check that sent it, relatedSentByGate
// or relatedSentByCheck, and its text.
type relatedSentKey struct{ check, sql string }

func newRelatedStatementClock() *relatedStatementClock {
	return &relatedStatementClock{took: map[string]time.Duration{}, sent: map[string]relatedSentStatement{}}
}

// relatedStatementStarted carries a timed statement's text and start from TraceQueryStart to its
// TraceQueryEnd, which pgx calls with the context TraceQueryStart answered.
type relatedStatementStarted struct {
	sql string
	at  time.Time
}

type relatedStatementStartedKey struct{}

func (c *relatedStatementClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = c.QueryTracer.TraceQueryStart(ctx, conn, data)
	if _, timed := keptCountsStatements[data.SQL]; timed {
		c.mu.Lock()
		c.sent[data.SQL] = relatedSentStatement{sql: data.SQL, args: slices.Clone(data.Args)}
		c.mu.Unlock()
		ctx = context.WithValue(ctx, relatedStatementStartedKey{}, relatedStatementStarted{sql: data.SQL, at: time.Now()})
	}
	return ctx
}

func (c *relatedStatementClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if started, timed := ctx.Value(relatedStatementStartedKey{}).(relatedStatementStarted); timed {
		c.mu.Lock()
		c.took[started.sql] += time.Since(started.at)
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

// take answers the time each text's statements took since the last take and the last statement of
// each text sent, a text none of whose statements ran left out of both, and starts the next span.
func (c *relatedStatementClock) take() (map[string]time.Duration, map[string]relatedSentStatement) {
	c.mu.Lock()
	defer c.mu.Unlock()
	took, sent := c.took, c.sent
	c.took, c.sent = map[string]time.Duration{}, map[string]relatedSentStatement{}
	return took, sent
}

// relatedStepOf is the time of step in took, a take's times by text: the sum over the statements
// keptCountsStatementList names it the step of, and whether any of them ran.
func relatedStepOf(took map[string]time.Duration, step string) (time.Duration, bool) {
	var sum time.Duration
	ran := false
	for _, statement := range keptCountsStatementList {
		if statement.step != step {
			continue
		}
		if spent, held := took[statement.sql]; held {
			sum, ran = sum+spent, true
		}
	}
	return sum, ran
}

// relatedQueryDelaysEnv names, where it is set, the file of production's query embedding times that
// relatedPacedEmbedder draws from: one time a line in whole microseconds, a blank line passed
// over, the form `loadgen stub-embed -query-delays` reads, such as the embed_us of every record of
// GET /api/v2/search-records over the 24 hours before the run that holds one. Unset, the embedder
// answers every call at once, as `loadgen stub-embed` does without -query-delays: the seed's
// measurements time the database's reads, which no embedding call is part of.
const relatedQueryDelaysEnv = "DISPATCH_BENCH_QUERY_DELAYS"

// relatedEmbedderVectors is how many of the seed's stored vectors relatedPacedEmbedder answers
// with, each text taking one of them.
const relatedEmbedderVectors = 1000

// relatedPacedEmbedder is the measurements' embedder. A query call (embed.InputQuery), the call a
// search or a related-item check waits for, is answered after a time drawn uniformly at random
// from production's query embedding times where it has them, as `loadgen stub-embed -query-delays`
// draws them, or when its caller gives up; any other call, and every call where it has no times, is
// answered at once. Each text's vector is one of the seed's own stored vectors of the measured
// project's issues, chosen by the text's hash: the seed draws its vectors around cluster centres,
// and a vector from no cluster scores below searchMeaningFloor against every row, so the meaning
// arms would find nothing where production's find rows. Its identity is the model those vectors
// carry, which the meaning statements bind: any other matches no stored vector. It keeps each delay
// it drew, for the run to print beside production's.
type relatedPacedEmbedder struct {
	identity string
	delays   []time.Duration
	vectors  [][]float32
	mu       sync.Mutex
	random   *rand.Rand
	drawn    []time.Duration
}

// newRelatedPacedEmbedder reads production's times from the file path names
// (relatedQueryDelaysEnv), none where path is empty, and relatedEmbedderVectors stored vectors of
// the measured project's issues under the model of the runner's query vector, on the runner's
// connection. A file or a project that holds none fails the test: a check whose meaning stage finds
// no vector is not the check production runs.
func newRelatedPacedEmbedder(t *testing.T, ctx context.Context, runner *benchtime.Runner, path string) *relatedPacedEmbedder {
	t.Helper()
	var delays []time.Duration
	if path != "" {
		var err error
		if delays, err = readRelatedQueryDelays(path); err != nil {
			t.Fatalf("read production's query embedding times: %v", err)
		}
	}
	subjects := runner.Subjects()
	rows, err := runner.Conn().Query(ctx, `
		select e.embedding::real[]
		  from embeddings e join issues i on i.key = e.id
		 where e.kind = 'issue' and e.model = $2 and e.embedding is not null and i.project_key = $1
		 order by e.id
		 limit $3`, subjects.Project, subjects.EmbeddingModel, relatedEmbedderVectors)
	if err != nil {
		t.Fatalf("read the stored vectors of %s's issues: %v", subjects.Project, err)
	}
	vectors, err := pgx.CollectRows(rows, pgx.RowTo[[]float32])
	if err != nil || len(vectors) == 0 {
		t.Fatalf("read the stored vectors of %s's issues under %s: %d vectors, %v", subjects.Project, subjects.EmbeddingModel, len(vectors), err)
	}
	if len(delays) == 0 {
		t.Logf("the embedder answers every call at once (%s is unset), with one of %d stored vectors of %s's issues under %s",
			relatedQueryDelaysEnv, len(vectors), subjects.Project, subjects.EmbeddingModel)
	} else {
		spread := relatedSpreadOf(delays)
		t.Logf("the embedder answers a query call after a draw of %d production query embedding times from %s (p50 %v, p95 %v, p99 %v, max %v), "+
			"with one of %d stored vectors of %s's issues under %s",
			len(delays), path, relatedTimingRound(spread.p50), relatedTimingRound(spread.p95), relatedTimingRound(spread.p99),
			relatedTimingRound(spread.slowest), len(vectors), subjects.Project, subjects.EmbeddingModel)
	}
	return &relatedPacedEmbedder{
		identity: subjects.EmbeddingModel, delays: delays, vectors: vectors, random: rand.New(rand.NewPCG(keptCountsSeed, 1)),
	}
}

// readRelatedQueryDelays reads a file of times as relatedQueryDelaysEnv describes it. A line that
// is no whole number of microseconds, 0 or more, and a file with no time, are refused naming the
// file and the line.
func readRelatedQueryDelays(path string) ([]time.Duration, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	var delays []time.Duration
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		us, err := strconv.ParseInt(line, 10, 64)
		if err != nil || us < 0 || us > int64(time.Hour/time.Microsecond) {
			return nil, fmt.Errorf("%s line %d: %q is not a whole number of microseconds from 0 to an hour", path, number, line)
		}
		delays = append(delays, time.Duration(us)*time.Microsecond)
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(delays) == 0 {
		return nil, fmt.Errorf("%s holds no time", path)
	}
	return delays, nil
}

func (e *relatedPacedEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType == embed.InputQuery && len(e.delays) > 0 {
		e.mu.Lock()
		delay := e.delays[e.random.IntN(len(e.delays))]
		e.drawn = append(e.drawn, delay)
		e.mu.Unlock()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	vectors := make([][]float32, len(texts))
	for index, text := range texts {
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(text))
		vectors[index] = e.vectors[hash.Sum64()%uint64(len(e.vectors))]
	}
	return vectors, nil
}

func (e *relatedPacedEmbedder) Identity() string { return e.identity }

func (e *relatedPacedEmbedder) Limits() embed.Limits { return embed.Limits{MaxBatchTexts: 96} }

// logDrawn prints the delays the embedder drew for its query calls beside the times it drew them
// from.
func (e *relatedPacedEmbedder) logDrawn(t *testing.T) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.delays) == 0 {
		t.Log("the embedder drew no delay: it answered every call at once")
		return
	}
	logKeptCountsSpread(t, fmt.Sprintf("the delays the embedder drew for its query calls, against production's %d times", len(e.delays)), e.drawn)
	logKeptCountsSpread(t, "production's query embedding times it drew from", e.delays)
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
// keeps it within about a second, and analyzes it where the drain wrote to it.
func drainForRelatedPickTiming(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	drained := 0
	var progress keptCountsProgress
	for {
		taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatalf("drain search_items_queue: %v", err)
		}
		drained += taken
		progress.note(t, "drained %d rows of search_items_queue", drained)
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

// relatedProjectListedSQL is whether the project $1 is on the word counts' not-filled list.
const relatedProjectListedSQL = `select exists (select from search_word_projects where project_key = $1 and listed)`

// requireRelatedPickProjectFilled fails the test where project is still on the word counts'
// not-filled list: its picks then count search_items live (relatedTermCountsSQL), which is not the
// read a create in a filled project makes.
func requireRelatedPickProjectFilled(t *testing.T, ctx context.Context, database *store.Store, project string) {
	t.Helper()
	var listed bool
	if err := database.Pool.QueryRow(ctx, relatedProjectListedSQL, project).Scan(&listed); err != nil {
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

// relatedTimingServer is the server the measurements read their creates on: the store, the
// measurements' embedder, no drain of search_items_queue before a read, since the search items
// worker is the measurement's to run or to stop, and its read workers counted, so a reading waits
// for the stages a check leaves running before it reads the statements they sent.
func relatedTimingServer(database *store.Store, embedder *relatedPacedEmbedder) *server {
	srv := directServer(Deps{Store: database, SearchItemsWorkerRuns: true, Embedder: embedder, Logger: slog.Default()})
	srv.readWorkers = &duty.Work{}
	return srv
}

// relatedPickReading is one create's times, with what the check's pick read: N, the text's
// lexemes and the terms it chose. Each flag says a step ran: parented the ancestor read, for a
// create with a parent; gateKeyed and gateScored the gate's key-word read and scoring statement,
// which a read its bound ended may not have reached; keywordRan the two statements of the check's
// keyword stage read apart (keywordMatches and keywordStatement), which a stage whose pick chose
// no term sends neither of; the stage itself (keyword) runs for every create. gateCut is a gate
// read the measurement's bound ended.
//
// checkRun is the check as the create ran it (runRelatedCheck), and checkAnswer how it answered:
// its outcome, its search and its reason. embedCall is its embedding call, from the call to its
// answer or to its end where the check stopped it, and embedded says a call started. keywordStage
// and meaningStage are its two stages as its record holds them, in milliseconds from the stages'
// start, nil where the record holds none. runMatches, runKeyword and runMeaning are the time of
// its keyword_matches, keyword and meaning statements, with whether each ran. sent is every
// statement keptCountsStatements names as the gate's read and that check sent it.
type relatedPickReading struct {
	create                                       int
	ancestors, gateRead, gateKeys, gateScore     time.Duration
	checkPick, keyword, keywordMatches           time.Duration
	keywordStatement, fill, gatePick             time.Duration
	parented, gateKeyed, gateScored, keywordRan  bool
	gateCut                                      bool
	items, lexemes, terms                        int
	checkRun, embedCall                          time.Duration
	runMatches, runKeyword, runMeaning           time.Duration
	embedded, runMatched, runKeywordRan          bool
	runMeaningRan                                bool
	keywordStage, meaningStage                   *int
	checkAnswer                                  string
	gateParse, gateCounts                        time.Duration
	runParse, runCounts                          time.Duration
	answer                                       *int
	gateFound, checkFound, gateWords, checkWords string
	sent                                         map[relatedSentKey]relatedSentStatement
}

// keywordHalf is the check's keyword half summed from its parts read apart: the check's keyword
// stage, its pick included, and its work after its choice.
func (r relatedPickReading) keywordHalf() time.Duration { return r.keyword + r.fill }

// together is what the create waits on for both steps: the gate's whole read and the check as the
// create ran it.
func (r relatedPickReading) together() time.Duration { return r.gateRead + r.checkRun }

// keep records the statements one span of the clock took as check sent them.
func (r relatedPickReading) keep(check string, sent map[string]relatedSentStatement) {
	for sql, statement := range sent {
		r.sent[relatedSentKey{check: check, sql: sql}] = statement
	}
}

// relatedStageTime is a stage's milliseconds as a check's record holds them, and whether it holds
// any.
func relatedStageTime(ms *int) (time.Duration, bool) {
	if ms == nil {
		return 0, false
	}
	return time.Duration(*ms) * time.Millisecond, true
}

// read times one create's steps in the order the create runs them: its embedding started first,
// as a create starts it once its request is read, then the ancestor read, the gate's read and the
// check on that embedding; then, apart, the check's pick, its keyword stage, which picks again,
// and its work after its choice, and the gate's pick alone last. The gate's read takes
// nearCopyGateBound rather than production's duplicateGateTimeout, so a read past production's
// bound is timed whole rather than cut; a read past nearCopyGateBound is ended there and counted
// (gateCut), and every other failure of a step fails the test.
func (create relatedPickCreate) read(
	t *testing.T, ctx context.Context, srv *server, clock *relatedStatementClock, project string, index int,
) relatedPickReading {
	t.Helper()
	reading := relatedPickReading{create: index, sent: map[relatedSentKey]relatedSentStatement{}}
	input := relatedInput{project: project, text: create.title + "\n" + create.spec, title: create.title,
		source: suggestionSource{kind: "issue", issueKey: create.key}}
	embedding := srv.startRelatedEmbedding(ctx, input.text)
	defer embedding.end()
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

	// The gate, the check and its keyword stage below run past every route, so their context is given
	// the viewer each of their transactions reads (snapshotViewerOf), held for no credential.
	checked := withHeldViewer(ctx, create.viewer)

	clock.take()
	started := time.Now()
	near, read, err := srv.readDuplicateCandidates(checked, create.who, project, create.title, create.spec, ancestors,
		nearCopyGateBound, duplicateNudgeScore)
	reading.gateRead = time.Since(started)
	switch {
	case err == nil:
	case nearCopyBoundHit(err):
		reading.gateCut = true
	default:
		t.Fatalf("the gate's read for %s: %v", create.key, err)
	}
	statements, sent := clock.take()
	reading.gateKeys, reading.gateKeyed = relatedStepOf(statements, relatedStepGateKeys)
	reading.gateScore, reading.gateScored = relatedStepOf(statements, relatedStepGateScore)
	reading.keep(relatedSentByGate, sent)
	reading.gateParse, reading.gateCounts = statements[relatedTermsSQL], statements[relatedTermSetSQL]
	for _, candidate := range near {
		reading.gateFound += fmt.Sprintf(" %s:%v:%t", candidate.Key, candidate.Score, candidate.Refused)
	}

	run := input
	run.embedding, run.viewer, run.read = embedding, fixedRelatedViewer(create.viewer), read
	started = time.Now()
	run.meaningBy = srv.writeMeaningDeadline(started, reading.gateRead)
	suggestions, record := srv.runRelatedCheck(checked, run, started)
	answered := time.Now()
	reading.checkRun = answered.Sub(started)
	if took := embedding.took(answered); took != nil {
		reading.embedCall, reading.embedded = time.Duration(*took)*time.Millisecond, true
	}
	reading.keywordStage, reading.meaningStage, reading.answer = record.keywordMS, record.meaningMS, record.answerMS
	related, err := json.Marshal(suggestions.Related)
	if err != nil {
		t.Fatalf("print the related items of %s: %v", create.key, err)
	}
	reading.checkFound = string(related)
	reading.checkAnswer = strings.Join([]string{suggestions.Outcome, cmp.Or(suggestions.Search, "-"), cmp.Or(record.reason, "-")}, " ")
	srv.readWorkers.Wait()
	statements, sent = clock.take()
	reading.runMatches, reading.runMatched = relatedStepOf(statements, relatedStepMatches)
	reading.runKeyword, reading.runKeywordRan = relatedStepOf(statements, relatedStepKeyword)
	reading.runMeaning, reading.runMeaningRan = relatedStepOf(statements, relatedStepMeaning)
	reading.keep(relatedSentByCheck, sent)
	reading.runParse, reading.runCounts = statements[relatedTermsSQL], statements[relatedTermSetSQL]

	started = time.Now()
	picked, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, input.text, input.title,
		relatedExclusion{issueKey: create.key}, model.Actor{}, create.viewer, dropUnheldTerms)
	reading.checkPick = time.Since(started)
	if err != nil {
		t.Fatalf("the check's pick for %s: %v", create.key, err)
	}
	reading.items, reading.lexemes, reading.terms = picked.Items, picked.TextLexemes, len(picked.Terms)
	reading.checkWords = fmt.Sprintf("%d %+v", picked.Items, picked.Terms)
	started = time.Now()
	pick := &relatedPick{ready: make(chan struct{}), matched: make(chan struct{})}
	response, err := srv.relatedKeywordSearch(checked, project, input.text, input.title, relatedExclusion{issueKey: create.key},
		input.excluded(), false, pick)
	reading.keyword = time.Since(started)
	if err != nil {
		t.Fatalf("the check's keyword stage for %s: %v", create.key, err)
	}
	statements, _ = clock.take()
	reading.keywordMatches, reading.keywordRan = relatedStepOf(statements, relatedStepMatches)
	reading.keywordStatement, _ = relatedStepOf(statements, relatedStepKeyword)
	started = time.Now()
	fillRelatedItems(input, response.Results, &displaymodel.Suggestions{})
	reading.fill = time.Since(started)

	started = time.Now()
	gated, err := srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, duplicateGateText(create.title, create.spec), create.title,
		relatedExclusion{}, create.who, create.viewer, priceUnheldTerms)
	if err != nil {
		t.Fatalf("the gate's pick for %s: %v", create.key, err)
	}
	reading.gatePick = time.Since(started)
	reading.gateWords = fmt.Sprintf("%d %+v", gated.Items, gated.Terms)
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

// logRelatedPickTimings prints one table of each step's spread over readings, under pass, each
// p95 and p99 also as a share of relatedCreateBudgetP95 and relatedCreateBudgetP99, with how many
// checks chose no term, how many gate reads took longer than production's bound and how many of
// those the measurement's bound ended, and how the checks as the creates ran them answered, and
// answers the spread of a create's gate and check together as the create runs them. A step's row
// reads only the creates that ran it (relatedPickReading's flags); every other row reads every
// create.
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
		{"the check's embedding call, started with the create, to its answer or its end", func(r relatedPickReading) (time.Duration, bool) {
			return r.embedCall, r.embedded
		}},
		{"the check's keyword stage as the create ran it, its pick and statements (keyword_ms)", func(r relatedPickReading) (time.Duration, bool) {
			return relatedStageTime(r.keywordStage)
		}},
		{relatedStepMatches + " as the create ran it, once for both stages", func(r relatedPickReading) (time.Duration, bool) {
			return r.runMatches, r.runMatched
		}},
		{relatedStepKeyword + " as the create ran it, ended where the check answered first", func(r relatedPickReading) (time.Duration, bool) {
			return r.runKeyword, r.runKeywordRan
		}},
		{"the check's meaning stage as the create ran it, to its answer or the check's wait's end (meaning_ms)", func(r relatedPickReading) (time.Duration, bool) {
			return relatedStageTime(r.meaningStage)
		}},
		{relatedStepMeaning + " as the create ran it", func(r relatedPickReading) (time.Duration, bool) { return r.runMeaning, r.runMeaningRan }},
		{"the check, as the create runs it", func(r relatedPickReading) (time.Duration, bool) { return r.checkRun, true }},
		{"the gate's pick, as the creator, apart", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick, true }},
		{"the check's pick, as nobody, apart", func(r relatedPickReading) (time.Duration, bool) { return r.checkPick, true }},
		{"a create's two picks", func(r relatedPickReading) (time.Duration, bool) { return r.gatePick + r.checkPick, true }},
		{"the check's keyword stage, apart: its pick, keyword_matches and keyword statements in one transaction", func(r relatedPickReading) (time.Duration, bool) {
			return r.keyword, true
		}},
		{relatedStepMatches + ", apart", func(r relatedPickReading) (time.Duration, bool) { return r.keywordMatches, r.keywordRan }},
		{relatedStepKeyword + ", apart", func(r relatedPickReading) (time.Duration, bool) { return r.keywordStatement, r.keywordRan }},
		{"the check's work after its choice (fillRelatedItems), apart", func(r relatedPickReading) (time.Duration, bool) { return r.fill, true }},
		{"the check's keyword half: its keyword stage and its work after its choice, summed", func(r relatedPickReading) (time.Duration, bool) {
			return r.keywordHalf(), true
		}},
		{"a create's gate and the check's keyword half, summed", func(r relatedPickReading) (time.Duration, bool) {
			return r.gateRead + r.keywordHalf(), true
		}},
		{"a create's gate and check together, as the create runs them", func(r relatedPickReading) (time.Duration, bool) {
			return r.together(), true
		}},
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(columns, "step\treadings\tp50\tp95\tp99\tslowest\tp95 of %v\tp99 of %v\n", relatedCreateBudgetP95, relatedCreateBudgetP99)
	together := make([]time.Duration, 0, len(readings))
	for _, step := range steps {
		times := make([]time.Duration, 0, len(readings))
		for _, reading := range readings {
			if took, read := step.of(reading); read {
				times = append(times, took)
			}
		}
		if len(times) == 0 {
			_, _ = fmt.Fprintf(columns, "%s\t0\t\t\t\t\t\t\n", step.name)
			continue
		}
		spread := relatedSpreadOf(times)
		_, _ = fmt.Fprintf(columns, "%s\t%d\t%v\t%v\t%v\t%v\t%.0f%%\t%.0f%%\n", step.name, len(times), relatedTimingRound(spread.p50),
			relatedTimingRound(spread.p95), relatedTimingRound(spread.p99), relatedTimingRound(spread.slowest),
			100*spread.p95.Seconds()/relatedCreateBudgetP95.Seconds(), 100*spread.p99.Seconds()/relatedCreateBudgetP99.Seconds())
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("write the table of %s: %v", pass, err)
	}
	noTerm, pastBound, cut := 0, 0, 0
	answers := make([]string, 0, len(readings))
	for _, reading := range readings {
		together = append(together, reading.together())
		answers = append(answers, reading.checkAnswer)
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
	t.Logf("%s, %d creates (%d checks chose no term; %d gate reads took longer than production's %v bound, %d of them ended at the measurement's %v; "+
		"the checks as the creates ran them answered, by outcome, search and reason: %s):\n%s",
		pass, len(readings), noTerm, pastBound, duplicateGateTimeout, cut, nearCopyGateBound, keptCountsTally(answers), table.String())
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
		relatedCountReadStatements(project, lexemes, exclude))

	if len(lexemes) == 0 {
		t.Logf("%s for %s counted no lexeme, so no word of it is the most common", pick, create.key)
		return
	}
	_, df, err := readRelatedTermCounts(ctx, srv.deps.Store.Pool, project, lexemes, exclude, who, create.viewer)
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
		relatedCountReadStatements(project, []string{commonest}, exclude))
}

// relatedCountReadStatements is the count read of a pick of lexemes, leaving exclude out, as
// readRelatedTermCounts sends and binds it for a project off the not-filled list: the set statement
// over the kept counts.
func relatedCountReadStatements(project string, lexemes []string, exclude relatedExclusion) []benchtime.Statement {
	return []benchtime.Statement{{SQL: relatedTermSetSQL, Args: []any{lexemes, project, exclude.issueKey, exclude.artifact()}}}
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

// relatedExplained and relatedCounted are the names the measurement connection prepares an
// explained statement and its count statement under, one of each at a time.
const (
	relatedExplained = "related_explained"
	relatedCounted   = "related_counted"
)

// relatedPlanMode is one plan Postgres can run a prepared statement by, and the plan_cache_mode
// that makes it run that one.
type relatedPlanMode struct{ name, setting string }

// relatedPlanModes are the two plans of a statement the store's pool sends, which pgx prepares and
// caches on each connection: the plan made for the values bound, which Postgres runs for the first
// five executions, and the generic plan, which it may run from the sixth on.
var relatedPlanModes = []relatedPlanMode{
	{"the plan for its values", "force_custom_plan"},
	{"the generic plan", "force_generic_plan"},
}

// relatedPlanFaultRows is the count at which logRelatedPlanFaults names a node: a scan, a join
// filter or a lookup that reads that many rows or runs that many times is a third of the
// picker's relatedMatchBudget, the rows every chosen term may hold together in the project.
const relatedPlanFaultRows = 1000

// relatedTermFrequenciesSQL reads, for each lexeme of $1 in its order, the count of the project
// $2's rows that hold it as the word counts keep it, and the rows of search_items that hold it in
// that project and in all. Parameters: $1 the lexemes, $2 the project.
const relatedTermFrequenciesSQL = `
select w.lexeme,
       coalesce((select c.items from search_word_counts c where c.project_key = $2 and c.word = w.lexeme), 0)::bigint,
       (select count(*) from search_items s where s.search @@ quote_literal(w.lexeme)::tsquery and s.project_key = $2),
       (select count(*) from search_items s where s.search @@ quote_literal(w.lexeme)::tsquery)
  from unnest($1::text[]) with ordinality as w(lexeme, at)
 order by w.at`

// relatedProbeRowsSQL counts, by kind and by whether they are of the project $2, the rows of
// search_items the tsquery $1 matches: the rows the check's one probe of the GIN index hands its
// filters.
const relatedProbeRowsSQL = `
select s.kind, s.project_key is not distinct from $2, count(*)
  from search_items s
 where s.search @@ $1::tsquery
 group by 1, 2
 order by 1, 2`

// relatedKeptVectorsSQL follows a CTE keyword_matches, the rows the check's keyword_matches
// statement keeps, with a count, by kind, of those rows, of those whose vector search_items holds
// out of line in TOAST, and of the TOAST chunks those vectors fill: a chunk holds at most 1,996
// bytes of a stored value on 8 KB pages (TOAST_MAX_CHUNK_SIZE), and each read of such a vector
// fetches every chunk of it.
const relatedKeptVectorsSQL = `kept as (
  select s.kind, pg_column_toast_chunk_id(v.search) is not null as toasted, pg_column_size(v.search) as stored
    from keyword_matches s join search_items v on v.kind = s.kind and v.id = s.id
)
select k.kind, count(*), count(*) filter (where k.toasted),
       coalesce(sum(ceil(k.stored / 1996.0)) filter (where k.toasted), 0)::bigint
  from kept k
 group by k.kind
 order by k.kind`

// relatedGateArms names the four arms of duplicateScoreQuery's hits, in the order it unions them.
var relatedGateArms = []string{
	"issue rows of search_items", "issues the worker has not taken",
	"document rows of search_items", "documents the worker has not taken",
}

// explainRelatedCreates compares, for each statement of a create's two checks
// (keptCountsStatementList) and each of the two that sent it, the generic plan with the plan for
// the values a create bound. First it prints how often the measurement pool ran each statement's
// generic plan (logRelatedPlanChoices). Then, for the median and the slowest, by their gate and
// check together, of the warm creates that sent the statement, it explains the statement as that
// create sent it under each plan (explainRelatedSent). Last it prints one line for each statement
// and check, with what the generic plan costs against the plan for its values for each of the two
// creates (relatedPlanVerdict), and the statements no create sent. A pick of a project on the walk's
// list sends its live count (relatedTermCountsSQL) in place of its set statement, and the measured
// project is off the list, so where no create sent the live count it is bound from each pick's set
// statement as such a pick would bind it (relatedLiveCountSent).
func explainRelatedCreates(
	t *testing.T, ctx context.Context, conn *pgx.Conn, pool *store.Pool, creates []relatedPickCreate, readings []relatedPickReading,
) {
	t.Helper()
	choices := logRelatedPlanChoices(t, ctx, pool)
	verdicts, unsent := []string{}, []string{}
	for _, statement := range keptCountsStatementList {
		sent := false
		for _, check := range []string{relatedSentByGate, relatedSentByCheck} {
			senders, bound := relatedSendersOf(t, creates, readings, check, statement.sql)
			if len(senders) == 0 {
				continue
			}
			sent = true
			verdicts = append(verdicts, explainRelatedSenders(t, ctx, conn, creates, statement, check, senders, bound, choices[statement.sql]))
		}
		if !sent {
			unsent = append(unsent, statement.variant)
		}
	}
	t.Logf("each statement's generic plan against the plan for its values, as the warm creates sent it "+
		"(the generic plan's run against the other's run and planning, since a cached generic plan is planned once):\n  %s\nno measured create sent: %s",
		strings.Join(verdicts, "\n  "), cmp.Or(strings.Join(unsent, ", "), "none"))
}

// relatedSender is a warm create that sent a statement, with the statement as it sent it.
type relatedSender struct {
	reading relatedPickReading
	sent    relatedSentStatement
}

// relatedSendersOf is every reading of readings whose check sent sql, in the order of their gate
// and check together, and whether they are bound in place of what was sent: the live count of each
// pick that sent its set statement (relatedLiveCountSent), where no pick sent one.
func relatedSendersOf(
	t *testing.T, creates []relatedPickCreate, readings []relatedPickReading, check, sql string,
) ([]relatedSender, bool) {
	t.Helper()
	senders := []relatedSender{}
	for _, reading := range readings {
		if sent, held := reading.sent[relatedSentKey{check: check, sql: sql}]; held {
			senders = append(senders, relatedSender{reading: reading, sent: sent})
		}
	}
	bound := false
	if len(senders) == 0 && sql == relatedTermCountsSQL {
		for _, reading := range readings {
			if set, held := reading.sent[relatedSentKey{check: check, sql: relatedTermSetSQL}]; held {
				senders = append(senders, relatedSender{reading: reading, sent: relatedLiveCountSent(t, creates[reading.create], check, set)})
			}
		}
		bound = len(senders) > 0
	}
	slices.SortStableFunc(senders, func(a, b relatedSender) int { return cmp.Compare(a.reading.together(), b.reading.together()) })
	return senders, bound
}

// relatedLiveCountSent is the live count (relatedTermCountsSQL) that check's pick, which sent set, its
// set statement, sends for a project on the walk's list, bound as readRelatedTermCounts binds it: the
// set statement's own arguments, its lexemes, project and excluded owner, and then its reader, the
// create's caller for the gate's pick and no one for the check's.
func relatedLiveCountSent(t *testing.T, create relatedPickCreate, check string, set relatedSentStatement) relatedSentStatement {
	t.Helper()
	args := slices.DeleteFunc(slices.Clone(set.args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	if len(args) != 4 {
		t.Fatalf("a pick's set statement for %s was sent %d arguments, not its four", create.key, len(args))
	}
	who := model.Actor{}
	if check == relatedSentByGate {
		who = create.who
	}
	return relatedSentStatement{sql: relatedTermCountsSQL, args: append(args, refs.VisibilityArg(who), access.VisibilityArgument(create.viewer))}
}

// explainRelatedSenders explains statement as check sent it for the median and the slowest of
// senders (explainRelatedSent), and answers its verdict line: for each of the two, what the generic
// plan costs against the plan for its values (relatedPlanVerdict), with how often the measurement
// pool ran each plan of the statement (choice) and the plan_cache_mode its own transaction sets.
func explainRelatedSenders(
	t *testing.T, ctx context.Context, conn *pgx.Conn, creates []relatedPickCreate, statement keptCountsStatement, check string,
	senders []relatedSender, bound bool, choice relatedPlanChoice,
) string {
	t.Helper()
	names, picks := []string{"the median"}, []relatedSender{senders[(len(senders)-1)/2]}
	if len(senders) > 1 {
		names, picks = append(names, "the slowest"), append(picks, senders[len(senders)-1])
	}
	verdicts := make([]string, 0, len(picks))
	for index, pick := range picks {
		create, reading := creates[pick.reading.create], pick.reading
		name := fmt.Sprintf("%s (%s) as %s of %s of the %d warm creates that sent it, %s, sent it", statement.name, statement.variant, check,
			names[index], len(senders), create.key)
		t.Logf("%s: its gate and check together took %v; the gate's whole read %v, its scoring statement %v; the check as the create ran it %v, "+
			"its meaning statement %v; the check's keyword stage apart %v, its keyword statement %v",
			name, relatedTimingRound(reading.together()), relatedTimingRound(reading.gateRead), relatedTimingRound(reading.gateScore),
			relatedTimingRound(reading.checkRun), relatedTimingRound(reading.runMeaning), relatedTimingRound(reading.keyword),
			relatedTimingRound(reading.keywordStatement))
		explanations := explainRelatedSent(t, ctx, conn, name, statement, pick.sent)
		verdicts = append(verdicts, fmt.Sprintf("%s, %s: %s", names[index], create.key, relatedPlanVerdict(explanations)))
	}
	notes := fmt.Sprintf("the measurement pool's idle connections ran its generic plan %d times and a plan for its values %d times",
		choice.generic, choice.custom)
	for _, setting := range statement.setup {
		if strings.Contains(setting, "plan_cache_mode") {
			notes += "; its transaction sets " + strings.TrimPrefix(setting, "set local ")
		}
	}
	if bound {
		notes += "; no create sent it, so it is bound as a pick of a project on the walk's list binds it"
	}
	return fmt.Sprintf("%s (%s) as %s sent it: %s; %s", statement.name, statement.variant, check, strings.Join(verdicts, "; "), notes)
}

// relatedPlanVerdict says whether the generic plan of one explained statement is slower than the
// plan for its values: by how much its run exceeds the other's planning and run together, which is
// what planning it for its values on every run costs, with the three times.
func relatedPlanVerdict(explanations []relatedExplanation) string {
	var custom, generic relatedExplanation
	for _, explanation := range explanations {
		switch explanation.mode {
		case relatedPlanModes[0].name:
			custom = explanation
		case relatedPlanModes[1].name:
			generic = explanation
		}
	}
	slower := generic.execution - (custom.planning + custom.execution)
	verdict := fmt.Sprintf("generic plan slower by %.1f ms", slower)
	if slower <= 0 {
		verdict = fmt.Sprintf("generic plan not slower (%.1f ms faster)", -slower)
	}
	return fmt.Sprintf("%s (generic %.1f ms run; for its values %.1f ms run and %.1f ms planning)", verdict, generic.execution, custom.execution, custom.planning)
}

// explainRelatedSent explains statement as a create sent it (sent) on conn under each of
// relatedPlanModes, inside the settings its own transaction sets (explainRelatedStatement), and
// answers each plan. For the two statements whose parameters it reads by their places it prints
// more: for the gate's scoring statement, the df of each lexeme it scores by
// (logRelatedTermFrequencies) and the rows each arm of hits read and kept under each plan
// (logRelatedGateArms); for the check's keyword_matches statement, the df of each lexeme it
// searches by and the rows it reads and keeps (logRelatedKeywordMatches).
func explainRelatedSent(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, statement keptCountsStatement, sent relatedSentStatement) []relatedExplanation {
	t.Helper()
	bound := bindRelatedStatement(t, ctx, conn, name, sent)
	defer deallocateRelatedStatement(t, ctx, conn, name)
	switch sent.sql {
	case duplicateScoreQuery:
		logRelatedTermFrequencies(t, ctx, conn, name, relatedArgument[string](t, name, bound, 0),
			relatedArgument[[]string](t, name, bound, 1), relatedDecimals(t, name, relatedArgument[[]string](t, name, bound, 2)))
	case relatedKeywordMatchesQuery:
		logRelatedTermFrequencies(t, ctx, conn, name, relatedArgument[string](t, name, bound, 1),
			relatedArgument[[]string](t, name, bound, 2), relatedArgument[[]float64](t, name, bound, 3))
	}
	explanations := explainRelatedStatement(t, ctx, conn, name, bound, statement.setup)
	switch sent.sql {
	case duplicateScoreQuery:
		for _, explanation := range explanations {
			logRelatedGateArms(t, name, explanation)
		}
	case relatedKeywordMatchesQuery:
		logRelatedKeywordMatches(t, ctx, conn, name, bound, explanations)
	}
	return explanations
}

// relatedPlanChoice is how many of the measurement pool's idle connections hold a statement
// prepared, and how many times Postgres ran its generic plan and a plan for its values on them.
type relatedPlanChoice struct{ holding, generic, custom int64 }

// logRelatedPlanChoices prints, for each statement of keptCountsStatementList, how many of the
// measurement pool's connections hold it prepared and how many times Postgres ran its generic plan
// and a plan for its values on them (pg_prepared_statements, which each session keeps of its own),
// so a plan read below is tied to the one the measured creates ran, and answers them by text.
func logRelatedPlanChoices(t *testing.T, ctx context.Context, pool *store.Pool) map[string]relatedPlanChoice {
	t.Helper()
	conns := pool.AcquireAllIdle(ctx)
	defer func() {
		for _, conn := range conns {
			conn.Release()
		}
	}()
	choices := map[string]relatedPlanChoice{}
	for _, statement := range keptCountsStatementList {
		var choice relatedPlanChoice
		for _, conn := range conns {
			var genericHere, customHere int64
			err := conn.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, statement.sql).
				Scan(&genericHere, &customHere)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				continue
			case err != nil:
				t.Fatalf("read the plans %s ran on a connection of the measurement pool: %v", statement.variant, err)
			}
			choice = relatedPlanChoice{holding: choice.holding + 1, generic: choice.generic + genericHere, custom: choice.custom + customHere}
		}
		choices[statement.sql] = choice
		t.Logf("%s (%s): %d of the measurement pool's %d idle connections hold it prepared, and Postgres ran its generic plan %d times and a plan for its values %d times on them",
			statement.name, statement.variant, choice.holding, len(conns), choice.generic, choice.custom)
	}
	return choices
}

// relatedBound is a statement prepared on the measurement connection under relatedExplained: its
// text, the arguments its read sent, each parameter's type, and each argument written as the
// literal an EXECUTE takes in its place.
type relatedBound struct {
	sql      string
	args     []any
	types    []string
	literals []string
}

// bindRelatedStatement prepares sent on conn under relatedExplained and writes each argument as the
// text Postgres reads a value of its parameter's type from, quoted, so that an EXECUTE, which
// takes no bound parameter under EXPLAIN, binds the values the read bound. It prints each
// parameter. An argument that chooses how pgx sends the statement binds no parameter.
func bindRelatedStatement(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, sent relatedSentStatement) relatedBound {
	t.Helper()
	args := slices.DeleteFunc(slices.Clone(sent.args), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
	description, err := conn.Prepare(ctx, relatedExplained, sent.sql)
	if err != nil {
		t.Fatalf("%s: prepare the statement: %v", name, err)
	}
	if len(description.ParamOIDs) != len(args) {
		t.Fatalf("%s: the statement takes %d parameters and its read sent %d arguments", name, len(description.ParamOIDs), len(args))
	}
	oids := make([]int64, 0, len(description.ParamOIDs))
	for _, oid := range description.ParamOIDs {
		oids = append(oids, int64(oid))
	}
	rows, err := conn.Query(ctx, `select format_type(u.oid::oid, null) from unnest($1::bigint[]) with ordinality as u(oid, at) order by u.at`, oids)
	if err != nil {
		t.Fatalf("%s: read the parameters' types: %v", name, err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: read the parameters' types: %v", name, err)
	}
	bound := relatedBound{sql: sent.sql, args: args, types: types}
	var parameters strings.Builder
	for index, argument := range args {
		encoded, err := conn.TypeMap().Encode(description.ParamOIDs[index], pgtype.TextFormatCode, argument, nil)
		if err != nil {
			t.Fatalf("%s: write $%d, a %T, as %s: %v", name, index+1, argument, types[index], err)
		}
		literal := "null"
		if encoded != nil {
			literal = store.QuoteLiteral(string(encoded))
		}
		bound.literals = append(bound.literals, literal)
		shown := literal
		if len(shown) > 600 {
			shown = fmt.Sprintf("%s... (%d bytes in all)", shown[:600], len(literal))
		}
		fmt.Fprintf(&parameters, "\n  $%d %s = %s", index+1, types[index], shown)
	}
	t.Logf("%s, its bound parameters:%s", name, parameters.String())
	return bound
}

// deallocateRelatedStatement lets go of the statement bindRelatedStatement prepared, so the next
// can be prepared under the same name.
func deallocateRelatedStatement(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) {
	t.Helper()
	if err := conn.Deallocate(ctx, relatedExplained); err != nil {
		t.Errorf("%s: deallocate the prepared statement: %v", name, err)
	}
}

// relatedArgument is the argument at index, from 0, of a bound statement, as the type its read
// binds it with, which the statement's own comment gives.
func relatedArgument[T any](t *testing.T, name string, bound relatedBound, index int) T {
	t.Helper()
	if index >= len(bound.args) {
		t.Fatalf("%s: the statement was sent %d arguments, none at $%d", name, len(bound.args), index+1)
	}
	value, ok := bound.args[index].(T)
	if !ok {
		t.Fatalf("%s: $%d is a %T, not a %T", name, index+1, bound.args[index], value)
	}
	return value
}

// relatedDecimals is the weights the gate's scoring statement binds as numeric text
// (nearCopyDecimal), read as numbers.
func relatedDecimals(t *testing.T, name string, texts []string) []float64 {
	t.Helper()
	weights := make([]float64, len(texts))
	for index, text := range texts {
		weight, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("%s: weight %d is %q, not a number: %v", name, index+1, text, err)
		}
		weights[index] = weight
	}
	return weights
}

// logRelatedTermFrequencies prints each lexeme a statement searched by, with its idf as bound, the
// count of the project's rows that hold it as the word counts keep it, and the rows of
// search_items that hold it in the project and in all (relatedTermFrequenciesSQL): a probe of the
// GIN index for a lexeme reads every row that holds it, of every project and kind, before the
// statement's own filters.
func logRelatedTermFrequencies(t *testing.T, ctx context.Context, conn *pgx.Conn, name, project string, lexemes []string, weights []float64) {
	t.Helper()
	if len(weights) != len(lexemes) {
		t.Fatalf("%s: %d lexemes and %d weights", name, len(lexemes), len(weights))
	}
	rows, err := conn.Query(ctx, relatedTermFrequenciesSQL, lexemes, project)
	if err != nil {
		t.Fatalf("%s: count the rows that hold each lexeme: %v", name, err)
	}
	defer rows.Close()
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(columns, "lexeme\tidf\tkept count in %s\trows of %s\trows of every project\n", project, project)
	var inProject, everywhere int64
	for index := 0; rows.Next(); index++ {
		var lexeme string
		var kept, here, all int64
		if err := rows.Scan(&lexeme, &kept, &here, &all); err != nil {
			t.Fatalf("%s: read the rows that hold each lexeme: %v", name, err)
		}
		inProject, everywhere = inProject+here, everywhere+all
		_, _ = fmt.Fprintf(columns, "%s\t%.3f\t%d\t%d\t%d\n", lexeme, weights[index], kept, here, all)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the rows that hold each lexeme: %v", name, err)
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("%s: write the lexemes' table: %v", name, err)
	}
	t.Logf("%s searched by %d lexemes, which %d rows of %s and %d rows of every project hold, summed over the lexemes:\n%s",
		name, len(lexemes), inProject, project, everywhere, table.String())
}

// relatedPlanNode is one node of a plan as EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) writes it, with
// what the readings below read of it. Postgres writes a node's rows and its rows removed as the
// mean over its loops.
type relatedPlanNode struct {
	NodeType                  string            `json:"Node Type"`
	ParentRelationship        string            `json:"Parent Relationship"`
	SubplanName               string            `json:"Subplan Name"`
	RelationName              string            `json:"Relation Name"`
	Alias                     string            `json:"Alias"`
	IndexName                 string            `json:"Index Name"`
	CTEName                   string            `json:"CTE Name"`
	IndexCond                 string            `json:"Index Cond"`
	Filter                    string            `json:"Filter"`
	JoinFilter                string            `json:"Join Filter"`
	ActualTotalTime           float64           `json:"Actual Total Time"`
	ActualRows                float64           `json:"Actual Rows"`
	ActualLoops               float64           `json:"Actual Loops"`
	RowsRemovedByFilter       float64           `json:"Rows Removed by Filter"`
	RowsRemovedByJoinFilter   float64           `json:"Rows Removed by Join Filter"`
	RowsRemovedByIndexRecheck float64           `json:"Rows Removed by Index Recheck"`
	LossyHeapBlocks           float64           `json:"Lossy Heap Blocks"`
	SharedHitBlocks           float64           `json:"Shared Hit Blocks"`
	SharedReadBlocks          float64           `json:"Shared Read Blocks"`
	Plans                     []relatedPlanNode `json:"Plans"`
}

// took is the node's time over all its loops, in milliseconds.
func (n relatedPlanNode) took() float64 { return n.ActualTotalTime * n.ActualLoops }

// rows is the rows the node answered over all its loops.
func (n relatedPlanNode) rows() float64 { return n.ActualRows * n.ActualLoops }

// read is the rows the node read over all its loops: those it answered and those its filter and
// its index recheck removed.
func (n relatedPlanNode) read() float64 {
	return (n.ActualRows + n.RowsRemovedByFilter + n.RowsRemovedByIndexRecheck) * n.ActualLoops
}

// probes says whether the node is a scan of an index by a text search match (`@@` in its Index
// Cond), the GIN probe of search_items.
func (n relatedPlanNode) probes() bool { return strings.Contains(n.IndexCond, "@@") }

// label names the node as EXPLAIN's text does, with the subplan it heads.
func (n relatedPlanNode) label() string {
	label := n.NodeType
	switch {
	case n.RelationName != "":
		label += " on " + n.RelationName
	case n.CTEName != "":
		label += " on " + n.CTEName
	}
	if n.Alias != "" && n.Alias != n.RelationName && n.Alias != n.CTEName {
		label += " " + n.Alias
	}
	if n.IndexName != "" {
		label += " using " + n.IndexName
	}
	if n.SubplanName != "" {
		label = n.SubplanName + ": " + label
	}
	return label
}

// walk visits the node and every node under it, depth first, in the plan's order.
func (n relatedPlanNode) walk(visit func(relatedPlanNode)) {
	visit(n)
	for _, child := range n.Plans {
		child.walk(visit)
	}
}

// find answers the first node, depth first, that matches, and false where none does.
func (n relatedPlanNode) find(matches func(relatedPlanNode) bool) (relatedPlanNode, bool) {
	var found relatedPlanNode
	held := false
	n.walk(func(node relatedPlanNode) {
		if !held && matches(node) {
			found, held = node, true
		}
	})
	return found, held
}

// relatedTableReads are the blocks of search_items, of its indexes, of its TOAST table and of the
// TOAST table's index that reads found in shared buffers or read in, as pg_statio_all_tables counts
// them.
type relatedTableReads struct{ heap, index, toast, toastIndex int64 }

func (r relatedTableReads) minus(before relatedTableReads) relatedTableReads {
	return relatedTableReads{r.heap - before.heap, r.index - before.index, r.toast - before.toast, r.toastIndex - before.toastIndex}
}

func (r relatedTableReads) String() string {
	return fmt.Sprintf("%d blocks of search_items, %d of its indexes, %d of its TOAST table and %d of the TOAST table's index",
		r.heap, r.index, r.toast, r.toastIndex)
}

// readRelatedTableReads reads search_items' block counts on conn, with every statement conn sent
// before counted in them.
func readRelatedTableReads(t *testing.T, ctx context.Context, conn *pgx.Conn) relatedTableReads {
	t.Helper()
	// A backend hands its counts to pg_statio when it next goes idle, and at most once a second;
	// pg_stat_force_next_flush makes that next idle hand them all, and the snapshot is cleared so
	// the read below sees them.
	for _, statement := range []string{`select pg_stat_force_next_flush()`, `select pg_stat_clear_snapshot()`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var reads relatedTableReads
	if err := conn.QueryRow(ctx, `
		select coalesce(heap_blks_hit + heap_blks_read, 0), coalesce(idx_blks_hit + idx_blks_read, 0),
		       coalesce(toast_blks_hit + toast_blks_read, 0), coalesce(tidx_blks_hit + tidx_blks_read, 0)
		  from pg_statio_all_tables where relid = 'search_items'::regclass`).
		Scan(&reads.heap, &reads.index, &reads.toast, &reads.toastIndex); err != nil {
		t.Fatalf("read search_items' block counts: %v", err)
	}
	return reads
}

// relatedExplanation is one plan of an explained statement: the plan mode it was read under, its
// plan, its planning and execution times in milliseconds as EXPLAIN ANALYZE gave them, and the
// blocks of search_items the reading read.
type relatedExplanation struct {
	mode                string
	plan                relatedPlanNode
	planning, execution float64
	reads               relatedTableReads
}

// explainRelatedStatement explains bound, the statement prepared under relatedExplained, under each
// of relatedPlanModes on conn, whose JIT is off as production's is (benchtime.Open), after setup,
// what the statement's own transaction sets before it: once as EXPLAIN (ANALYZE, BUFFERS, SETTINGS,
// FORMAT JSON), around which it reads search_items' block counts, and once as EXPLAIN (ANALYZE,
// BUFFERS, SETTINGS), which it prints with those counts, the nodes that took the most time of
// their own (logRelatedSelfTimes) and what the plan shows of the faults a read of search_items can
// carry (logRelatedPlanFaults). It answers each plan.
func explainRelatedStatement(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, bound relatedBound, setup []string) []relatedExplanation {
	t.Helper()
	execute := "execute " + relatedExplained
	if len(bound.literals) > 0 {
		// Postgres refuses EXECUTE with an empty argument list (SQLSTATE 42601).
		execute += "(" + strings.Join(bound.literals, ", ") + ")"
	}
	explanations := make([]relatedExplanation, 0, len(relatedPlanModes))
	for _, mode := range relatedPlanModes {
		under := name + " under " + mode.name
		before := readRelatedTableReads(t, ctx, conn)
		raw := relatedExplain(t, ctx, conn, under, mode, setup, "analyze, buffers, settings, format json", execute)
		reads := readRelatedTableReads(t, ctx, conn).minus(before)
		var answers []struct {
			Plan      relatedPlanNode `json:"Plan"`
			Planning  float64         `json:"Planning Time"`
			Execution float64         `json:"Execution Time"`
		}
		if err := json.Unmarshal([]byte(raw), &answers); err != nil || len(answers) != 1 {
			t.Fatalf("%s: read the plan: %v:\n%s", under, err, raw)
		}
		t.Logf("%s, EXPLAIN (ANALYZE, BUFFERS, SETTINGS):\n%s", under,
			relatedExplain(t, ctx, conn, under, mode, setup, "analyze, buffers, settings", execute))
		t.Logf("%s read %s", under, reads)
		logRelatedSelfTimes(t, under, answers[0].Plan)
		logRelatedPlanFaults(t, under, answers[0].Plan)
		explanations = append(explanations, relatedExplanation{
			mode: mode.name, plan: answers[0].Plan, planning: answers[0].Planning, execution: answers[0].Execution, reads: reads,
		})
	}
	return explanations
}

// relatedExplain runs EXPLAIN (options) of execute on conn in a read-only transaction, after setup,
// under mode's plan_cache_mode and with a statement bound longer than any the measured reads hold,
// rolls it back, and answers the plan's lines.
func relatedExplain(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, mode relatedPlanMode, setup []string, options, execute string) string {
	t.Helper()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the explain: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	settings := append(slices.Clip(setup), `set local statement_timeout = '10min'`, `set local plan_cache_mode = `+mode.setting)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %s: %v", name, setting, err)
		}
	}
	rows, err := tx.Query(ctx, "explain ("+options+") "+execute, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatalf("%s: explain (%s): %v", name, options, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: explain (%s): %v", name, options, err)
	}
	return strings.Join(lines, "\n")
}

// logRelatedSelfTimes prints the ten nodes of plan that took the most time of their own: a node's
// time over its loops less its children's, where a CTE's time comes out of the first scan of it in
// the plan, the scan that runs it, rather than out of the node its plan hangs under. It is
// approximate where several scans of one CTE each run part of it.
func logRelatedSelfTimes(t *testing.T, name string, plan relatedPlanNode) {
	t.Helper()
	ctes := map[string]float64{}
	plan.walk(func(node relatedPlanNode) {
		if cte, ok := strings.CutPrefix(node.SubplanName, "CTE "); ok {
			ctes[cte] = node.took()
		}
	})
	type own struct {
		label       string
		took, loops float64
	}
	owns := []own{}
	charged := map[string]bool{}
	plan.walk(func(node relatedPlanNode) {
		took := node.took()
		for _, child := range node.Plans {
			if child.ParentRelationship != "InitPlan" {
				took -= child.took()
			}
		}
		if node.NodeType == "CTE Scan" && !charged[node.CTEName] {
			took -= ctes[node.CTEName]
			charged[node.CTEName] = true
		}
		owns = append(owns, own{node.label(), max(took, 0), node.ActualLoops})
	})
	slices.SortStableFunc(owns, func(a, b own) int { return cmp.Compare(b.took, a.took) })
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "node\tits own ms\tloops")
	for _, node := range owns[:min(len(owns), 10)] {
		_, _ = fmt.Fprintf(columns, "%s\t%.1f\t%.0f\n", node.label, node.took, node.loops)
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("%s: write the nodes' own times: %v", name, err)
	}
	t.Logf("%s, the ten nodes that took the most time of their own (approximate):\n%s", name, table.String())
}

// logRelatedPlanFaults prints what plan shows of the faults a read of search_items can carry, each
// with the node that shows it, at relatedPlanFaultRows rows or loops: a sequential scan of a table;
// a text search match tested as a join filter, which tests each vector rather than probing the GIN
// index; a table read once for each outer row, and a SubPlan run once for each row; a scan of
// search_items that keeps fewer rows than its filter drops, which reads other projects' and other
// kinds' rows; and a bitmap gone lossy. It also prints each GIN probe, with its loops and rows.
// These are readings of the plan's counts for a reader to judge, not verdicts.
func logRelatedPlanFaults(t *testing.T, name string, plan relatedPlanNode) {
	t.Helper()
	faults, probes := []string{}, []string{}
	plan.walk(func(node relatedPlanNode) {
		label := node.label()
		if node.NodeType == "Seq Scan" && node.read() >= relatedPlanFaultRows {
			faults = append(faults, fmt.Sprintf("%s reads %.0f rows and keeps %.0f: a scan of every row", label, node.read(), node.rows()))
		}
		if strings.Contains(node.JoinFilter, "@@") && node.RowsRemovedByJoinFilter*node.ActualLoops >= relatedPlanFaultRows {
			faults = append(faults, fmt.Sprintf("%s tests %s as a join filter and removes %.0f rows: each vector is tested, not probed through the GIN index",
				label, node.JoinFilter, node.RowsRemovedByJoinFilter*node.ActualLoops))
		}
		if node.RelationName != "" && node.ActualLoops >= relatedPlanFaultRows {
			faults = append(faults, fmt.Sprintf("%s runs %.0f times, once for each outer row, %.1f ms in all", label, node.ActualLoops, node.took()))
		}
		if node.ParentRelationship == "SubPlan" && node.ActualLoops >= relatedPlanFaultRows {
			faults = append(faults, fmt.Sprintf("%s runs %.0f times, once for each row it is tested on, %.1f ms in all", label, node.ActualLoops, node.took()))
		}
		if node.RelationName == "search_items" && node.RowsRemovedByFilter > node.ActualRows && node.read() >= relatedPlanFaultRows {
			faults = append(faults, fmt.Sprintf("%s keeps %.0f of the %.0f rows it read (Filter: %s): it reads rows its filter then drops",
				label, node.rows(), node.read(), node.Filter))
		}
		if node.LossyHeapBlocks > 0 {
			faults = append(faults, fmt.Sprintf("%s's bitmap went lossy over %.0f heap blocks and rechecked away %.0f rows",
				label, node.LossyHeapBlocks, node.RowsRemovedByIndexRecheck*node.ActualLoops))
		}
		if node.probes() {
			probes = append(probes, fmt.Sprintf("%s: %.0f loops, %.0f rows in all, %.1f ms in all (Index Cond: %s)",
				label, node.ActualLoops, node.rows(), node.took(), node.IndexCond))
		}
	})
	if len(faults) == 0 {
		faults = append(faults, fmt.Sprintf("none at %d rows or loops", relatedPlanFaultRows))
	}
	t.Logf("%s, what the plan shows of the faults a read of search_items can carry:\n  %s\nits probes of an index by a text search match:\n  %s",
		name, strings.Join(faults, "\n  "), strings.Join(probes, "\n  "))
}

// logRelatedGateArms prints, from one plan of the gate's scoring statement, the rows each arm of
// hits read and kept: under the Append of four members that unions them, each member's rows, the
// rows its scans of search_items read before their filters, its GIN probes, the times it read each
// other table and its time. A plan with no such Append says so; the plan above then shows the arms.
func logRelatedGateArms(t *testing.T, name string, explanation relatedExplanation) {
	t.Helper()
	under := name + " under " + explanation.mode
	union, found := explanation.plan.find(func(node relatedPlanNode) bool {
		if node.NodeType != "Append" && node.NodeType != "Merge Append" {
			return false
		}
		members := 0
		for _, child := range node.Plans {
			if child.ParentRelationship == "Member" {
				members++
			}
		}
		return members == len(relatedGateArms)
	})
	if !found {
		t.Logf("%s: the plan holds no Append of %d members, so the arms of hits are read from the plan above", under, len(relatedGateArms))
		return
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "arm\trows kept\tsearch_items rows read\tGIN probes (loops / rows)\tother tables read\tms")
	arm := 0
	for _, member := range union.Plans {
		if member.ParentRelationship != "Member" {
			continue
		}
		var read, probeLoops, probeRows float64
		lookups := map[string]float64{}
		member.walk(func(node relatedPlanNode) {
			switch {
			case node.RelationName == "search_items":
				read += node.read()
			case node.RelationName != "":
				lookups[node.RelationName] += node.ActualLoops
			}
			if node.probes() {
				probeLoops, probeRows = probeLoops+node.ActualLoops, probeRows+node.rows()
			}
		})
		others := []string{}
		for _, relation := range slices.Sorted(maps.Keys(lookups)) {
			others = append(others, fmt.Sprintf("%s x%.0f", relation, lookups[relation]))
		}
		_, _ = fmt.Fprintf(columns, "%s\t%.0f\t%.0f\t%.0f / %.0f\t%s\t%.1f\n", relatedGateArms[arm], member.rows(), read,
			probeLoops, probeRows, strings.Join(others, ", "), member.took())
		arm++
	}
	if err := columns.Flush(); err != nil {
		t.Fatalf("%s: write the arms' table: %v", under, err)
	}
	t.Logf("%s, the arms of hits (%s, its union of them, answered %.0f rows in %.1f ms):\n%s",
		under, union.label(), union.rows(), union.took(), table.String())
}

// logRelatedKeywordMatches prints the rows of the check's keyword_matches statement
// (relatedKeywordMatchesQuery). From each plan: the rows its scans of search_items read and kept,
// its GIN probes, the SubPlans it runs for the rows it keeps with their loops and time, and the
// blocks of search_items' TOAST the reading read. From count statements on conn: the rows the
// probe hands its filters, by kind and project
// (relatedProbeRowsSQL); and the rows it keeps, by kind, with those whose vector is held out of
// line in TOAST and the chunks those vectors fill (logRelatedKeptVectors).
func logRelatedKeywordMatches(
	t *testing.T, ctx context.Context, conn *pgx.Conn, name string, bound relatedBound, explanations []relatedExplanation,
) {
	t.Helper()
	for _, explanation := range explanations {
		under := name + " under " + explanation.mode
		var read, kept float64
		probes, subplans := []string{}, []string{}
		explanation.plan.walk(func(node relatedPlanNode) {
			if node.RelationName == "search_items" {
				read, kept = read+node.read(), kept+node.rows()
			}
			if node.probes() {
				probes = append(probes, fmt.Sprintf("%s: %.0f loops, %.0f rows", node.label(), node.ActualLoops, node.rows()))
			}
			if node.ParentRelationship == "SubPlan" {
				subplans = append(subplans, fmt.Sprintf("%s: %.0f loops, %.1f ms in all", node.label(), node.ActualLoops, node.took()))
			}
		})
		t.Logf("%s: it answered %.0f rows in %.1f ms; its scans of search_items read %.0f rows and kept %.0f; the reading read %d blocks of the TOAST table and %d of its index\n"+
			"its probes:\n  %s\nits SubPlans:\n  %s",
			under, explanation.plan.rows(), explanation.plan.took(), read, kept, explanation.reads.toast, explanation.reads.toastIndex,
			strings.Join(probes, "\n  "), strings.Join(subplans, "\n  "))
	}
	logRelatedProbeRows(t, ctx, conn, name, relatedArgument[string](t, name, bound, 0), relatedArgument[string](t, name, bound, 1))
	logRelatedKeptVectors(t, ctx, conn, name, bound)
}

// logRelatedProbeRows prints the rows of search_items the tsquery matches, by kind and by whether
// they are of project (relatedProbeRowsSQL).
func logRelatedProbeRows(t *testing.T, ctx context.Context, conn *pgx.Conn, name, tsquery, project string) {
	t.Helper()
	rows, err := conn.Query(ctx, relatedProbeRowsSQL, tsquery, project)
	if err != nil {
		t.Fatalf("%s: count the rows its probe matches: %v", name, err)
	}
	defer rows.Close()
	lines := []string{}
	var total int64
	for rows.Next() {
		var kind string
		var ofProject bool
		var count int64
		if err := rows.Scan(&kind, &ofProject, &count); err != nil {
			t.Fatalf("%s: read the rows its probe matches: %v", name, err)
		}
		where := "other projects or none"
		if ofProject {
			where = project
		}
		total += count
		lines = append(lines, fmt.Sprintf("%s of %s: %d", kind, where, count))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the rows its probe matches: %v", name, err)
	}
	t.Logf("%s: its tsquery matches %d rows of search_items, which its probe hands keyword_matches' filters:\n  %s",
		name, total, strings.Join(lines, "\n  "))
}

// logRelatedKeptVectors prints the rows the check's keyword_matches statement keeps, by kind, with
// the vectors among them held out of line in TOAST and the chunks they fill: the statement, bound
// as it was sent, as the CTE keyword_matches that relatedKeptVectorsSQL counts.
func logRelatedKeptVectors(t *testing.T, ctx context.Context, conn *pgx.Conn, name string, bound relatedBound) {
	t.Helper()
	prepare := fmt.Sprintf("prepare %s (%s) as with keyword_matches as (%s), %s", relatedCounted, strings.Join(bound.types, ", "),
		bound.sql, relatedKeptVectorsSQL)
	if _, err := conn.Exec(ctx, prepare, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("%s: prepare the count of keyword_matches: %v", name, err)
	}
	defer func() {
		if _, err := conn.Exec(ctx, "deallocate "+relatedCounted, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Errorf("%s: deallocate the count of keyword_matches: %v", name, err)
		}
	}()
	rows, err := conn.Query(ctx, "execute "+relatedCounted+"("+strings.Join(bound.literals, ", ")+")", pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatalf("%s: count keyword_matches: %v", name, err)
	}
	defer rows.Close()
	lines := []string{}
	var kept, toasted, chunks int64
	for rows.Next() {
		var kind string
		var rowsKept, rowsToasted, rowsChunks int64
		if err := rows.Scan(&kind, &rowsKept, &rowsToasted, &rowsChunks); err != nil {
			t.Fatalf("%s: read the count of keyword_matches: %v", name, err)
		}
		kept, toasted, chunks = kept+rowsKept, toasted+rowsToasted, chunks+rowsChunks
		lines = append(lines, fmt.Sprintf("%s: %d kept, %d of them held in TOAST in %d chunks", kind, rowsKept, rowsToasted, rowsChunks))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the count of keyword_matches: %v", name, err)
	}
	t.Logf("%s: keyword_matches keeps %d rows, %d of whose vectors are held in TOAST in %d chunks, which one read of each fetches:\n  %s",
		name, kept, toasted, chunks, strings.Join(lines, "\n  "))
}
