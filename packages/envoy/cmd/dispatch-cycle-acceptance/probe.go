package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// probeCount is how many probes cf-production's negative control names.
const probeCount = 6

// The probe's table and the graph it swaps and drops: the issue kind's own graph, which the
// present's meaning statement of an issue search walks (its meaning_issue_walk) and no other
// statement of a quiet server reads.
const (
	probeTable = "public.embeddings"
	probeGraph = "public.embeddings_cosine_issue"
)

// The words of the probe's two searches: the meaning search's, whose vector the embedder file
// names, and the keyword-only search's, which the seeded issue's title holds.
const (
	meaningWords = "cycle acceptance probe beacon"
	keywordWords = "lighthouse keeper ledger"
)

// probeOptions are probe's flags.
type probeOptions struct {
	binary, root, output, recordPass string
	timeout, settle                  time.Duration
	vectors                          int
}

func probeFlags(flags *flag.FlagSet) *probeOptions {
	o := &probeOptions{}
	flags.StringVar(&o.binary, "binary", "", "probe: the head's envoy-dispatch")
	flags.StringVar(&o.root, "root", "", "probe: the checkout's root, for scripts/e2e/lib/held-port.py")
	flags.StringVar(&o.recordPass, "record-pass", "", "probe: the passing record the altered copies are made from")
	flags.DurationVar(&o.timeout, "probe-timeout", 90*time.Minute, "probe: the whole probe's deadline")
	flags.DurationVar(&o.settle, "settle", 20*time.Second,
		"probe: how long after a statement every backend has written its index statistics (an idle backend writes them within 10 s)")
	flags.IntVar(&o.vectors, "vectors", 3000, "probe: synthetic issue vectors, so the planner walks the issue graph as it does at production's size")
	return o
}

func (o probeOptions) validate() error {
	if o.binary == "" || o.root == "" || o.output == "" || o.recordPass == "" {
		return errors.New("probe requires --binary, --root, --output and --record-pass")
	}
	if o.timeout <= 0 || o.settle <= 0 || o.vectors <= 0 {
		return errors.New("probe requires a positive --probe-timeout, --settle and --vectors")
	}
	return nil
}

// swap is a REINDEX INDEX CONCURRENTLY the probe ran in a window, the stand-in for the server's
// rebuild: the graph, when its replacement was swapped in, and the two OIDs.
type swap struct {
	Index     string    `json:"index"`
	At        time.Time `json:"at"`
	OIDBefore uint32    `json:"oid_before"`
	OIDAfter  uint32    `json:"oid_after"`
}

// window is a traffic window the probe made: its span, its swaps, the idx_scan readings inside it,
// the check's statements inside it, and the plans read after it.
type window struct {
	Name       string      `json:"name"`
	Start      time.Time   `json:"start"`
	End        time.Time   `json:"end"`
	Swaps      []swap      `json:"swaps"`
	Readings   []IndexScan `json:"readings"`
	Statements []Statement `json:"statements"`
	Plans      []Plan      `json:"plans"`
}

// record is the window as a record: its swaps as the server's rebuild lines, and its readings,
// statements and plans.
func (w window) record() *Record {
	lines := make([]ServerLine, 0, len(w.Swaps))
	for _, s := range w.Swaps {
		lines = append(lines, ServerLine{At: s.At, Level: "INFO", Message: indexupkeep.LineRebuild, Fields: map[string]string{
			"table": probeTable, "index": s.Index, "oid_before": strconv.FormatUint(uint64(s.OIDBefore), 10),
			"oid_after": strconv.FormatUint(uint64(s.OIDAfter), 10), "outcome": string(indexupkeep.OutcomeCompleted), "source": "probe swap"}})
	}
	return &Record{ServerLines: &ServerLines{ReadFrom: w.Start, ReadTo: w.End, Lines: lines}, IndexScans: &IndexScans{Readings: w.Readings},
		Statements: &Statements{Statements: w.Statements}, Plans: &Plans{Plans: w.Plans}}
}

// judge applies the evaluation's window rules to the window.
func (w window) judge() []Failure {
	record := w.record()
	inside := 0
	return windowFailures(record, rebuildsOf(record, "", w.Start, w.End), w.Start, w.End, &inside)
}

// probeResult is one probe's outcome and what it read.
type probeResult struct {
	Name     string         `json:"name"`
	Pass     bool           `json:"pass"`
	Detail   string         `json:"detail"`
	Evidence map[string]any `json:"evidence"`
}

// probeSummary is the probe's six results and the evaluation of the passing record and its copies.
type probeSummary struct {
	Probes          []probeResult `json:"probes"`
	UnalteredPassed bool          `json:"unaltered_passed"`
	AlteredFailed   int           `json:"altered_copies_failed"`
	BenignPassed    int           `json:"benign_copies_passed"`
	CopiesMade      int           `json:"copies_made"`
	Copies          []copyVerdict `json:"copies"`
}

// copyVerdict is one copy's evaluation against what alter says it must answer.
type copyVerdict struct {
	Copy
	Rules    []string `json:"failed_rules"`
	AsWanted bool     `json:"as_wanted"`
}

// probeVerdict is verdict.json.
type probeVerdict struct {
	Check         string `json:"check"`
	Pass          bool   `json:"pass"`
	Probes        int    `json:"probes"`
	AlteredFailed int    `json:"altered_copies_failed"`
	BenignPassed  int    `json:"benign_copies_passed"`
}

// verdict passes only when every probe passed, the unaltered record passed, and every copy alter
// made answered as it must: each altered copy failing on its own rule alone, each benign copy
// passing.
func (s probeSummary) verdict() probeVerdict {
	wantFail, wantPass := 0, 0
	for _, alteration := range alterations {
		if alteration.Expect == expectFail {
			wantFail++
		} else {
			wantPass++
		}
	}
	passed := 0
	for _, probe := range s.Probes {
		if probe.Pass {
			passed++
		}
	}
	return probeVerdict{Check: "cf-production-probe", Probes: passed, AlteredFailed: s.AlteredFailed, BenignPassed: s.BenignPassed,
		Pass: len(s.Probes) == probeCount && passed == probeCount && s.UnalteredPassed && s.AlteredFailed == wantFail &&
			s.BenignPassed == wantPass && s.CopiesMade == wantFail+wantPass}
}

// probe is one run's state.
type probe struct {
	o        probeOptions
	out      io.Writer
	db       *store.Store
	read     reader
	api      apiClient
	vector   []float32
	identity string
	graphs   []string
}

// runProbe runs the probe and writes probes.json and verdict.json under the output directory.
func runProbe(ctx context.Context, o probeOptions, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	if entries, err := os.ReadDir(o.output); err == nil && len(entries) > 0 {
		fmt.Fprintln(stderr, "--output must be empty; earlier evidence is not reused")
		return 2
	}
	if err := os.MkdirAll(o.output, 0o700); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	p := &probe{o: o, out: stdout}
	summary, err := p.run(ctx)
	if writeErr := writeJSON(filepath.Join(o.output, "probes.json"), summary); writeErr != nil {
		err = errors.Join(err, writeErr)
	}
	verdict := summary.verdict()
	if err != nil {
		fmt.Fprintln(stderr, err)
		verdict.Pass = false
	}
	if writeErr := writeJSON(filepath.Join(o.output, "verdict.json"), verdict); writeErr != nil {
		fmt.Fprintln(stderr, writeErr)
		return 1
	}
	fmt.Fprintf(stdout, "verdict: %+v\n", verdict)
	if !verdict.Pass {
		return 1
	}
	return 0
}

func (p *probe) say(format string, args ...any) {
	fmt.Fprintf(p.out, "%s "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
}

func (p *probe) run(ctx context.Context) (summary probeSummary, err error) {
	dsn, stopDB, err := p.database(ctx)
	if err != nil {
		return summary, err
	}
	defer stopDB()
	server, err := p.serve(ctx, dsn)
	if err != nil {
		return summary, err
	}
	defer func() { err = errors.Join(err, server.stop()) }()
	p.api = apiClient{base: server.url, user: probeUser}
	if err := p.seed(ctx); err != nil {
		return summary, fmt.Errorf("seed: %w", err)
	}
	graphs, err := p.read.hnswIndexes(ctx, "the table's HNSW indexes", probeTable)
	if err != nil {
		return summary, err
	}
	for _, graph := range graphs {
		p.graphs = append(p.graphs, graph.Name)
	}
	if !slices.Contains(p.graphs, probeGraph) {
		return summary, fmt.Errorf("the migrated table holds no %s; its HNSW indexes are %v", probeGraph, p.graphs)
	}
	for _, step := range []struct {
		name string
		run  func(context.Context) probeResult
	}{
		{"keyword-only search leaves the graph unscanned", p.keywordOnly},
		{"meaning search scans the graph, before and after a swap", p.meaningScans},
		{"the check's catalog and statistics reads leave every graph unscanned", p.catalogReads},
		{"diagnostic EXPLAIN (ANALYZE) without index-reading traffic fails the evaluation", p.diagnosticExplain},
		{"traffic before a swap and none after it fails on the replacement", p.trafficBeforeSwap},
		{"meaning search of a dropped graph neither finds nor scans it", p.droppedGraph},
	} {
		p.say("probe=%q begin", step.name)
		result := step.run(ctx)
		result.Name = step.name
		p.say("probe=%q pass=%t %s", step.name, result.Pass, result.Detail)
		summary.Probes = append(summary.Probes, result)
		if ctx.Err() != nil {
			return summary, ctx.Err()
		}
	}
	summary.UnalteredPassed, summary.AlteredFailed, summary.BenignPassed, summary.CopiesMade, summary.Copies, err = p.copies()
	writeErr := writeJSON(filepath.Join(p.o.output, "statements.json"), Statements{Statements: p.read.log.all()})
	return summary, errors.Join(err, writeErr)
}

// database makes the probe's own database on DATABASE_URL's loopback server, migrated by the head's
// store with its search indexes built, and answers its URL.
func (p *probe) database(ctx context.Context) (string, func(), error) {
	raw := os.Getenv("DATABASE_URL")
	config, err := store.ConnConfig(raw)
	if err != nil {
		return "", nil, errors.New("DATABASE_URL does not parse")
	}
	serverURL, err := url.Parse(raw)
	if err != nil || (serverURL.Scheme != "postgres" && serverURL.Scheme != "postgresql") {
		return "", nil, errors.New("DATABASE_URL must be a PostgreSQL URL")
	}
	hosts := []string{config.Host}
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		if !routes.LoopbackName(host) {
			return "", nil, errors.New("DATABASE_URL must name localhost or a loopback IP literal only")
		}
	}
	config.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return "", nil, errors.New("cannot connect to the scratch PostgreSQL's admin database")
	}
	defer admin.Close(context.Background())
	var version int
	if err := admin.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
		return "", nil, err
	}
	if version < 180000 || version >= 190000 {
		return "", nil, fmt.Errorf("the probe needs PostgreSQL 18, not %d", version)
	}
	name, err := testdb.NewDatabaseName("cycle_probe")
	if err != nil {
		return "", nil, err
	}
	if _, err := admin.Exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()+` strategy file_copy`); err != nil {
		return "", nil, err
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return "", nil, err
	}
	dsn := testdb.DatabaseURL(*serverURL, name)
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return "", nil, err
	}
	if err := db.Migrate(ctx); err != nil {
		db.Pool.Close()
		return "", nil, err
	}
	if _, err := db.BuildSearchIndexes(ctx); err != nil {
		db.Pool.Close()
		return "", nil, err
	}
	p.db = db
	// The head's server signs in as DATABASE_URL's login, so its freeze's relations are that login's.
	p.read = reader{q: db.Pool, log: &statementLog{}, login: config.User}
	p.say("stage=database name=%s version=%d", name, version)
	return dsn, db.Pool.Close, nil
}

// serve writes the embedder file, whose one listed text is the meaning search's words, and starts
// the head's server with it.
func (p *probe) serve(ctx context.Context, dsn string) (*serverProcess, error) {
	p.vector = make([]float32, embed.Dimension)
	for at := range p.vector {
		p.vector[at] = float32(math.Sin(float64(at+1))) / float32(math.Sqrt(float64(embed.Dimension)/2))
	}
	path := filepath.Join(p.o.output, "embedder.json")
	if err := writeJSON(path, map[string][]float32{meaningWords: p.vector}); err != nil {
		return nil, err
	}
	client, err := embed.NewFile(path)
	if err != nil {
		return nil, err
	}
	p.identity = client.Identity()
	server, err := startServer(ctx, p.o.binary, p.o.root, p.o.output, dsn, map[string]string{"DISPATCH_TEST_EMBEDDER_FILE": path})
	if err != nil {
		return nil, err
	}
	p.say("stage=server url=%s identity=%s", server.url, p.identity)
	return server, nil
}

// seed writes an issue, a message and an ask through the API, waits for the embedding queue to
// embed each kind and for the keyword search to find the issue, then adds the synthetic issue
// vectors the planner needs to walk the issue graph, and waits out one settle so every backend's
// statistics are written.
func (p *probe) seed(ctx context.Context) error {
	if err := p.api.call(ctx, "POST", "/api/v1/projects", nil, map[string]string{"key": "PROBE", "name": "Probe"}, nil); err != nil {
		return err
	}
	var issue struct {
		Key string `json:"key"`
	}
	for at, title := range []string{"Lighthouse keeper ledger", "Harbour pilot rota", "Tide table drift"} {
		var created struct {
			Key string `json:"key"`
		}
		body := map[string]string{"project": "PROBE", "title": title, "body": "The " + strings.ToLower(title) + " the probe writes."}
		if err := p.api.call(ctx, "POST", "/api/v1/issues", nil, body, &created); err != nil {
			return err
		}
		if at == 0 {
			issue = created
		}
	}
	if err := p.api.call(ctx, "POST", "/api/v1/issues/"+issue.Key+"/messages", nil,
		map[string]string{"body": "The keeper logs each passing ship in the ledger at dawn."}, nil); err != nil {
		return err
	}
	if err := p.api.call(ctx, "POST", "/api/v1/issues/"+issue.Key+"/asks", nil,
		map[string]string{"question": "Which ledger does the keeper keep for passing ships?"}, nil); err != nil {
		return err
	}
	if err := await(ctx, 5*time.Minute, "the embedding queue to embed an issue, a message block and an ask part", func() (bool, error) {
		var kinds int
		err := p.read.queryRow(ctx, "fixture: the seeded kinds embedded",
			`select count(distinct kind) from public.embeddings where model = $1 and embedding is not null and kind = any($2::text[])`,
			p.identity, []string{"issue", "message_block", "ask_part"}).Scan(&kinds)
		return kinds == 3, err
	}); err != nil {
		return err
	}
	if err := await(ctx, 5*time.Minute, "the keyword search to find the seeded issue", func() (bool, error) {
		// A search refused while the server still builds or fills is read again.
		answer, _, err := p.api.search(ctx, keywordWords, "issue", true)
		return err == nil && answer.Total != nil && *answer.Total > 0, nil
	}); err != nil {
		return err
	}
	started := time.Now()
	if _, err := p.db.Pool.Exec(ctx, `insert into public.embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, project_key)
select 'issue', 'PROBE-S' || g, 'probe vector ' || g, md5('probe' || g), md5('probe' || g), $1,
       array(select random() - 0.5 from generate_series(1, $3::int) i where g > 0)::vector, now(), 'PROBE'
  from generate_series(1, $2::int) g`, p.identity, p.o.vectors, embed.Dimension); err != nil {
		return fmt.Errorf("insert the synthetic issue vectors: %w", err)
	}
	p.read.log.record("fixture: the synthetic issue vectors", "insert into public.embeddings ...")
	if _, err := p.db.Pool.Exec(ctx, `analyze public.embeddings`); err != nil {
		return err
	}
	p.read.log.record("fixture: analyze", "analyze public.embeddings")
	p.say("stage=seed vectors=%d took=%s", p.o.vectors, time.Since(started).Round(time.Second))
	p.settle(ctx)
	return nil
}

func (p *probe) settle(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(p.o.settle):
	}
}

// scanOf is idx_scan of index among readings, and -1 where none names it.
func scanOf(readings []IndexScan, index string) int64 {
	for _, reading := range readings {
		if reading.Index == index {
			return reading.IdxScan
		}
	}
	return -1
}

// graphScans is idx_scan of each HNSW index of the table among readings.
func (p *probe) graphScans(readings []IndexScan) map[string]int64 {
	scans := map[string]int64{}
	for _, graph := range p.graphs {
		scans[graph] = scanOf(readings, graph)
	}
	return scans
}

// explain reads the executed plan of the statement the search of words and kind sends, through the
// read login, recording it as a statement that can scan a measured index.
func (p *probe) explain(ctx context.Context, purpose, words, kind string, keywordsOnly bool) (Plan, api.SearchPlan, error) {
	request := api.SearchPlanRequest{Words: words, Kind: kind, KeywordsOnly: keywordsOnly}
	if !keywordsOnly {
		request.Vector, request.Embedder = p.vector, p.identity
	}
	at := time.Now().UTC()
	plan, err := api.ExplainSearch(ctx, p.db.Pool, request)
	p.read.log.recordAt(at, purpose, "explain (analyze, format json) "+plan.Statement)
	if err != nil {
		return Plan{}, plan, err
	}
	return Plan{Kind: kind, Words: words, Shape: plan.Shape, ExplainedAt: at, Plan: plan.Plan}, plan, nil
}

// reindex swaps the graph for a rebuilt one with REINDEX INDEX CONCURRENTLY, the stand-in for the
// server's rebuild. It is no statement of the check's, so the check's log does not hold it.
func (p *probe) reindex(ctx context.Context, index string) (swap, error) {
	oidOf := func() (uint32, error) {
		var oid int64
		err := p.db.Pool.QueryRow(ctx, `select $1::regclass::oid::bigint`, index).Scan(&oid)
		return uint32(oid), err
	}
	before, err := oidOf()
	if err != nil {
		return swap{}, err
	}
	conn, err := p.db.Pool.Acquire(ctx)
	if err != nil {
		return swap{}, err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set maintenance_work_mem = '512MB'`); err != nil {
		return swap{}, err
	}
	if _, err := conn.Exec(ctx, `reindex index concurrently `+index); err != nil {
		return swap{}, fmt.Errorf("reindex %s: %w", index, err)
	}
	_, _ = conn.Exec(ctx, `reset maintenance_work_mem`)
	after, err := oidOf()
	if err != nil {
		return swap{}, err
	}
	if after == before {
		return swap{}, fmt.Errorf("the reindex of %s left its OID %d", index, before)
	}
	return swap{Index: index, At: time.Now().UTC(), OIDBefore: before, OIDAfter: after}, nil
}

// meaningSearches runs n meaning searches of the issue kind through the API.
func (p *probe) meaningSearches(ctx context.Context, n int) ([]string, error) {
	var ids []string
	for range n {
		answer, _, err := p.api.search(ctx, meaningWords, "issue", false)
		if err != nil {
			return ids, err
		}
		ids = append(ids, answer.SearchID)
	}
	return ids, nil
}

// failed is a probe that could not take its readings.
func failed(err error, evidence map[string]any) probeResult {
	return probeResult{Detail: "could not take the readings: " + err.Error(), Evidence: evidence}
}

// keywordOnly: a keyword-only search with the graph present leaves its idx_scan flat, and its
// plan shows no scan of it.
func (p *probe) keywordOnly(ctx context.Context) probeResult {
	evidence := map[string]any{}
	before, err := p.read.indexScans(ctx, "idx_scan before the keyword-only search", probeTable)
	if err != nil {
		return failed(err, evidence)
	}
	answer, at, err := p.api.search(ctx, keywordWords, "issue", true)
	if err != nil {
		return failed(err, evidence)
	}
	record, err := p.api.recordOf(ctx, answer.SearchID, at)
	if err != nil {
		return failed(err, evidence)
	}
	p.settle(ctx)
	after, err := p.read.indexScans(ctx, "idx_scan after the keyword-only search", probeTable)
	if err != nil {
		return failed(err, evidence)
	}
	plan, _, err := p.explain(ctx, "executed plan of the keyword-only search", keywordWords, "issue", true)
	if err != nil {
		return failed(err, evidence)
	}
	scans, err := planScans(plan.Plan)
	if err != nil {
		return failed(err, evidence)
	}
	evidence["search_record"], evidence["before"], evidence["after"], evidence["plan_scans"], evidence["plan"] =
		record, p.graphScans(before), p.graphScans(after), scans, plan
	var problems []string
	for _, graph := range p.graphs {
		if scanOf(after, graph) != scanOf(before, graph) {
			problems = append(problems, fmt.Sprintf("%s's idx_scan moved from %d to %d", graph, scanOf(before, graph), scanOf(after, graph)))
		}
		if slices.Contains(scans, unqualified(graph)) {
			problems = append(problems, "the plan scans "+graph)
		}
	}
	if !record.KeywordsOnly || record.Shape != plan.Shape || record.Status != "ok" {
		problems = append(problems, fmt.Sprintf("the search's record (keywords_only %t, shape %q, status %q) is not the keyword-only search the plan explains (shape %q)",
			record.KeywordsOnly, record.Shape, record.Status, plan.Shape))
	}
	return verdictOf(problems, fmt.Sprintf("every graph's idx_scan stayed flat over %s, and the plan scans %v", p.o.settle, scans), evidence)
}

// meaningScans: a meaning search of the issue kind with the graph present raises its idx_scan, and
// its plan shows the scan; and in a window with a swap and meaning searches after it, the
// replacement's idx_scan rises and the window passes the evaluation's rules, the control that a
// window can pass at all.
func (p *probe) meaningScans(ctx context.Context) probeResult {
	evidence := map[string]any{}
	before, err := p.read.indexScans(ctx, "idx_scan before the meaning search", probeTable)
	if err != nil {
		return failed(err, evidence)
	}
	answer, at, err := p.api.search(ctx, meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	var after []IndexScan
	risen := await(ctx, 3*p.o.settle, "the issue graph's idx_scan to rise", func() (bool, error) {
		readings, err := p.read.indexScans(ctx, "idx_scan after the meaning search", probeTable)
		after = readings
		return err == nil && scanOf(readings, probeGraph) > scanOf(before, probeGraph), err
	})
	rise := time.Since(at)
	record, err := p.api.recordOf(ctx, answer.SearchID, at)
	if err != nil {
		return failed(err, evidence)
	}
	plan, _, err := p.explain(ctx, "executed plan of the meaning search", meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	scans, err := planScans(plan.Plan)
	if err != nil {
		return failed(err, evidence)
	}
	evidence["search_record"], evidence["before"], evidence["after"], evidence["rise_seen_after"], evidence["plan_scans"], evidence["plan"] =
		record, p.graphScans(before), p.graphScans(after), rise.Round(time.Millisecond).String(), scans, plan
	var problems []string
	if risen != nil {
		problems = append(problems, fmt.Sprintf("%s's idx_scan did not rise from %d: %v", probeGraph, scanOf(before, probeGraph), risen))
	} else if rise > p.o.settle {
		problems = append(problems, fmt.Sprintf("the rise showed %s after the search, past the settle of %s the flat probes wait", rise, p.o.settle))
	}
	if !slices.Contains(scans, unqualified(probeGraph)) {
		problems = append(problems, fmt.Sprintf("the plan scans %v, not %s", scans, probeGraph))
	}
	if record.Shape != plan.Shape || record.Status != "ok" || record.Embedder == nil || *record.Embedder != p.identity {
		problems = append(problems, fmt.Sprintf("the search's record (shape %q, status %q) is not the meaning search the plan explains (shape %q)", record.Shape, record.Status, plan.Shape))
	}
	w, err := p.window(ctx, "control: meaning traffic after a swap", func(w *window) error {
		s, err := p.reindex(ctx, probeGraph)
		if err != nil {
			return err
		}
		w.Swaps = append(w.Swaps, s)
		if err := p.windowReading(ctx, w, "idx_scan just after the swap"); err != nil {
			return err
		}
		if _, err := p.meaningSearches(ctx, 3); err != nil {
			return err
		}
		p.settle(ctx)
		return nil
	})
	if err != nil {
		return failed(err, evidence)
	}
	plan, _, err = p.explain(ctx, "executed plan of the meaning search after the window", meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	w.Plans = append(w.Plans, plan)
	evidence["window"] = w
	if failures := w.judge(); len(failures) > 0 {
		problems = append(problems, fmt.Sprintf("the window with traffic after its swap failed: %+v", failures))
	}
	return verdictOf(problems, fmt.Sprintf("%s's idx_scan rose %s after the search, the plan scans it, and the window with traffic after its swap passed", probeGraph, rise.Round(time.Millisecond)), evidence)
}

// catalogReads: the check's own catalog and statistics reads, run inside a window with no API
// traffic, leave each graph's idx_scan flat, and the window's statements pass the timing rule.
func (p *probe) catalogReads(ctx context.Context) probeResult {
	evidence := map[string]any{}
	w, err := p.window(ctx, "the check's catalog and statistics reads", func(w *window) error {
		for range 2 {
			if _, err := p.read.hnswIndexes(ctx, "the table's HNSW indexes", probeTable); err != nil {
				return err
			}
			for _, graph := range p.graphs {
				if _, _, err := p.read.indexPresence(ctx, graph); err != nil {
					return err
				}
			}
			if _, _, _, _, err := p.read.tableStats(ctx, probeTable); err != nil {
				return err
			}
			present, err := p.read.writeCountsPresent(ctx)
			if err != nil {
				return err
			}
			if present {
				if _, err := p.read.writeCounts(ctx, "the write counts of the hour", time.Now().Add(-time.Hour), time.Now()); err != nil {
					return err
				}
			}
			evidence["write_counts_read"] = present
			activity, err := p.read.activity(ctx)
			if err != nil {
				return err
			}
			evidence["activity_read"] = activity != nil
			if _, _, err := p.read.ages(ctx); err != nil {
				return err
			}
		}
		p.settle(ctx)
		return nil
	})
	if err != nil {
		return failed(err, evidence)
	}
	evidence["window"] = w
	var problems []string
	first, last := w.Readings, w.Readings
	if len(w.Readings) > 0 {
		first = readingsAt(w.Readings, w.Readings[0].ReadAt)
		last = readingsAt(w.Readings, w.Readings[len(w.Readings)-1].ReadAt)
	}
	for _, graph := range p.graphs {
		if scanOf(first, graph) != scanOf(last, graph) || scanOf(first, graph) < 0 {
			problems = append(problems, fmt.Sprintf("%s's idx_scan moved from %d to %d", graph, scanOf(first, graph), scanOf(last, graph)))
		}
	}
	reads := 0
	for _, statement := range w.Statements {
		if !strings.HasPrefix(statement.Purpose, "idx_scan") {
			reads++
		}
	}
	if reads == 0 {
		problems = append(problems, "the window holds none of the check's catalog and statistics reads")
	}
	if failures := w.judge(); len(failures) > 0 {
		problems = append(problems, fmt.Sprintf("the window's statements failed: %+v", failures))
	}
	return verdictOf(problems, fmt.Sprintf("%d catalog and statistics reads inside the window left every graph's idx_scan flat and passed the timing rule", reads), evidence)
}

// diagnosticExplain: an EXPLAIN (ANALYZE) inside a window, with no API traffic, fails the
// evaluation on the timing rule though its scan raises the counter; and with the EXPLAIN after the
// window and no API traffic inside it, the window fails on the replacement's flat counter.
func (p *probe) diagnosticExplain(ctx context.Context) probeResult {
	evidence := map[string]any{}
	var problems []string
	inside, err := p.window(ctx, "an EXPLAIN (ANALYZE) inside the window", func(w *window) error {
		if _, _, err := p.explain(ctx, "diagnostic EXPLAIN (ANALYZE) of the meaning search's statement", meaningWords, "issue", false); err != nil {
			return err
		}
		p.settle(ctx)
		return nil
	})
	if err != nil {
		return failed(err, evidence)
	}
	evidence["inside"] = inside
	if got := failedRules(Verdict{Failures: inside.judge()}); !slices.Equal(got, []string{"statement-in-window"}) {
		problems = append(problems, fmt.Sprintf("the window with an EXPLAIN inside it failed on %v, want statement-in-window alone", got))
	}
	if len(inside.Readings) == 0 {
		return failed(errors.New("the window holds no reading of idx_scan"), evidence)
	}
	first, last := readingsAt(inside.Readings, inside.Readings[0].ReadAt), readingsAt(inside.Readings, inside.Readings[len(inside.Readings)-1].ReadAt)
	evidence["inside_explain_raised"] = scanOf(last, probeGraph) > scanOf(first, probeGraph)
	afterWindow, err := p.window(ctx, "an EXPLAIN (ANALYZE) after the window, a swap and no traffic inside it", func(w *window) error {
		s, err := p.reindex(ctx, probeGraph)
		if err != nil {
			return err
		}
		w.Swaps = append(w.Swaps, s)
		if err := p.windowReading(ctx, w, "idx_scan just after the swap"); err != nil {
			return err
		}
		p.settle(ctx)
		return nil
	})
	if err != nil {
		return failed(err, evidence)
	}
	plan, _, err := p.explain(ctx, "diagnostic EXPLAIN (ANALYZE) after the window", meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	afterWindow.Plans = append(afterWindow.Plans, plan)
	p.settle(ctx)
	later, err := p.read.indexScans(ctx, "idx_scan after the EXPLAIN that followed the window", probeTable)
	if err != nil {
		return failed(err, evidence)
	}
	evidence["after"], evidence["after_explain_scans"] = afterWindow, scanOf(later, probeGraph)
	if got := failedRules(Verdict{Failures: afterWindow.judge()}); !slices.Equal(got, []string{"replacement-scans"}) {
		problems = append(problems, fmt.Sprintf("the window whose EXPLAIN followed it failed on %v, want replacement-scans alone", got))
	}
	return verdictOf(problems, "an EXPLAIN inside the window failed on the timing rule, and one after a window with no traffic failed on the replacement's flat counter", evidence)
}

// trafficBeforeSwap: API traffic before a swap, with none after it, fails the evaluation on the
// replacement, though the old index's counter rose.
func (p *probe) trafficBeforeSwap(ctx context.Context) probeResult {
	evidence := map[string]any{}
	w, err := p.window(ctx, "meaning traffic before a swap and none after it", func(w *window) error {
		if _, err := p.meaningSearches(ctx, 3); err != nil {
			return err
		}
		p.settle(ctx)
		if err := p.windowReading(ctx, w, "idx_scan after the traffic, before the swap"); err != nil {
			return err
		}
		s, err := p.reindex(ctx, probeGraph)
		if err != nil {
			return err
		}
		w.Swaps = append(w.Swaps, s)
		if err := p.windowReading(ctx, w, "idx_scan just after the swap"); err != nil {
			return err
		}
		p.settle(ctx)
		return nil
	})
	if err != nil {
		return failed(err, evidence)
	}
	plan, _, err := p.explain(ctx, "executed plan of the meaning search after the window", meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	w.Plans = append(w.Plans, plan)
	evidence["window"] = w
	var problems []string
	oldRose := false
	for _, reading := range w.Readings {
		if reading.OID == w.Swaps[0].OIDBefore && reading.IdxScan > w.Readings[0].IdxScan {
			oldRose = true
		}
	}
	if !oldRose {
		problems = append(problems, "the old graph's idx_scan did not rise with the traffic before the swap, so the window shows no traffic at all")
	}
	if got := failedRules(Verdict{Failures: w.judge()}); !slices.Equal(got, []string{"replacement-scans"}) {
		problems = append(problems, fmt.Sprintf("the window failed on %v, want replacement-scans alone", got))
	}
	return verdictOf(problems, "the old graph's idx_scan rose before the swap, and the window failed on the replacement's flat counter", evidence)
}

// droppedGraph: with the issue graph dropped, the catalog names it neither in pg_class nor in
// pg_index, a meaning search of the issue kind still answers, and its plan shows no scan of it.
func (p *probe) droppedGraph(ctx context.Context) probeResult {
	evidence := map[string]any{}
	if _, err := p.db.Pool.Exec(ctx, `drop index concurrently `+probeGraph); err != nil {
		return failed(fmt.Errorf("drop %s: %w", probeGraph, err), evidence)
	}
	inClass, inIndex, err := p.read.indexPresence(ctx, probeGraph)
	if err != nil {
		return failed(err, evidence)
	}
	answer, at, err := p.api.search(ctx, meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	record, err := p.api.recordOf(ctx, answer.SearchID, at)
	if err != nil {
		return failed(err, evidence)
	}
	plan, _, err := p.explain(ctx, "executed plan of the meaning search with the graph dropped", meaningWords, "issue", false)
	if err != nil {
		return failed(err, evidence)
	}
	scans, err := planScans(plan.Plan)
	if err != nil {
		return failed(err, evidence)
	}
	evidence["in_pg_class"], evidence["in_pg_index"], evidence["search_record"], evidence["plan_scans"], evidence["plan"] = inClass, inIndex, record, scans, plan
	var problems []string
	if inClass || inIndex {
		problems = append(problems, fmt.Sprintf("the dropped graph is still in pg_class (%t) or pg_index (%t)", inClass, inIndex))
	}
	if slices.Contains(scans, unqualified(probeGraph)) {
		problems = append(problems, "the plan scans the dropped graph")
	}
	if record.Status != "ok" || record.Shape != plan.Shape {
		problems = append(problems, fmt.Sprintf("the search's record (shape %q, status %q) is not the meaning search the plan explains (shape %q)", record.Shape, record.Status, plan.Shape))
	}
	return verdictOf(problems, fmt.Sprintf("the dropped graph is in neither pg_class nor pg_index, the search answered, and its plan scans %v", scans), evidence)
}

// window runs body inside a traffic window: a reading of idx_scan at its start, the body, a reading
// at its end, and the check's statements from start to end. It first waits out one settle, so the
// statistics of what ran before it, an EXPLAIN that closed the last window among them, are written
// before its first reading and do not show inside it.
func (p *probe) window(ctx context.Context, name string, body func(*window) error) (window, error) {
	p.settle(ctx)
	w := window{Name: name, Start: time.Now().UTC()}
	if err := p.windowReading(ctx, &w, "idx_scan at the window's start"); err != nil {
		return w, err
	}
	if err := body(&w); err != nil {
		return w, err
	}
	if err := p.windowReading(ctx, &w, "idx_scan at the window's end"); err != nil {
		return w, err
	}
	w.End = time.Now().UTC()
	w.Statements = p.read.log.between(w.Start, w.End)
	return w, nil
}

// windowReading reads idx_scan of the table's graphs into the window.
func (p *probe) windowReading(ctx context.Context, w *window, purpose string) error {
	readings, err := p.read.indexScans(ctx, purpose, probeTable)
	if err != nil {
		return err
	}
	for _, reading := range readings {
		if slices.Contains(p.graphs, reading.Index) {
			w.Readings = append(w.Readings, reading)
		}
	}
	return nil
}

// readingsAt is the readings of one read, taken at at.
func readingsAt(readings []IndexScan, at time.Time) []IndexScan {
	var taken []IndexScan
	for _, reading := range readings {
		if reading.ReadAt.Equal(at) {
			taken = append(taken, reading)
		}
	}
	return taken
}

func unqualified(index string) string { return index[strings.LastIndex(index, ".")+1:] }

func verdictOf(problems []string, passing string, evidence map[string]any) probeResult {
	if len(problems) > 0 {
		return probeResult{Detail: strings.Join(problems, "; "), Evidence: evidence}
	}
	return probeResult{Pass: true, Detail: passing, Evidence: evidence}
}

// copies evaluates the passing record and every copy alter makes of it, each against what alter
// says it must answer.
func (p *probe) copies() (unaltered bool, alteredFailed, benignPassed, made int, verdicts []copyVerdict, err error) {
	record, err := readRecord(p.o.recordPass)
	if err != nil {
		return false, 0, 0, 0, nil, err
	}
	unaltered = evaluate(record, r4Deadline).Pass
	into := filepath.Join(p.o.output, "copies")
	if err := alter(p.o.recordPass, into); err != nil {
		return unaltered, 0, 0, 0, nil, err
	}
	for _, alteration := range alterations {
		copied, err := readRecord(filepath.Join(into, alteration.Name))
		if err != nil {
			return unaltered, alteredFailed, benignPassed, made, verdicts, err
		}
		made++
		verdict := evaluate(copied, r4Deadline)
		if err := writeJSON(filepath.Join(into, alteration.Name, "verdict.json"), verdict); err != nil {
			return unaltered, alteredFailed, benignPassed, made, verdicts, err
		}
		rules := failedRules(verdict)
		wanted := false
		switch alteration.Expect {
		case expectFail:
			wanted = slices.Equal(rules, []string{alteration.Rule})
			if wanted {
				alteredFailed++
			}
		default:
			wanted = verdict.Pass
			if wanted {
				benignPassed++
			}
		}
		verdicts = append(verdicts, copyVerdict{Copy: alteration.Copy, Rules: rules, AsWanted: wanted})
	}
	return unaltered, alteredFailed, benignPassed, made, verdicts, nil
}

// failedRules is each rule a verdict failed on, once each, in order.
func failedRules(verdict Verdict) []string {
	rules := make([]string, 0, len(verdict.Failures))
	for _, failure := range verdict.Failures {
		if !slices.Contains(rules, failure.Rule) {
			rules = append(rules, failure.Rule)
		}
	}
	return rules
}
