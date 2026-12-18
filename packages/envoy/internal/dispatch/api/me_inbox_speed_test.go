package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// meInboxSpeedReader is the login a seeded corpus gives a heavy reader's Inbox
// (`dispatch-seed --profile expert-press --inbox-reader inbox-reader@example.com`).
const meInboxSpeedReader = "inbox-reader@example.com"

// The benchmark's sizes (decision 10 of dispatch://INFRA-1152/artifact/plan-md): 200 alternating
// samples of each arm, a bootstrap of 10,000 resamples, and at most two reruns of an undecided gate
// with twice the samples each.
const (
	meInboxSpeedSamples    = 200
	meInboxSpeedResamples  = 10_000
	meInboxSpeedReruns     = 2
	meInboxSpeedEntryBytes = 160
)

// TestMeInboxNoSlowerOnSeededCorpus times GET /api/v2/me/inbox against the reads it replaces on
// a clone of a seeded corpus whose inbox reader holds a heavy reader's Inbox, and decides each
// gate by decision 10's rule: for p50 and p90, the bootstrap 95% interval of new minus old passes
// at or below the floor, the upper bound of the same interval for the old reads against
// themselves, and fails above it; otherwise it is undecided and reruns with twice the samples, at
// most twice, and an undecided gate fails the test as undecided. The gates are the page's read,
// the CLI's read and the Inbox number's; the body is held to the reads it replaces. It runs where
// DISPATCH_EXPERT_PRESS_DATABASE_URL names a disposable clone (openExpertPressClone), one run a
// clone, and prints every figure.
func TestMeInboxNoSlowerOnSeededCorpus(t *testing.T) {
	// Not parallel: concurrent tests would skew the timings by competing for CPU and I/O.
	dsn, optedIn := os.LookupEnv(expertPressDatabaseEnv)
	if !optedIn {
		t.Skipf("set %s to opt in on a disposable clone of `dispatch-seed --profile expert-press --inbox-reader %s`", expertPressDatabaseEnv, meInboxSpeedReader)
	}
	scale := os.Getenv(expertPressScaleEnv)
	database := openInboxSpeedClone(t, dsn, scale)
	bench := newMeInboxBench(t, database)
	var others int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from user_threads where login <> $1`, meInboxSpeedReader).Scan(&others); err != nil {
		t.Fatal(err)
	}
	t.Logf("corpus: %d user_threads rows of other readers", others)
	var waiting, inboxThreads int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from asks where asked_of = $1 and state = 'open'),
		       (select count(*) from user_threads where login = $1 and dismissed_at is null)`, meInboxSpeedReader).Scan(&waiting, &inboxThreads); err != nil {
		t.Fatal(err)
	}
	if waiting != 150 || inboxThreads != 600 {
		t.Fatalf("the clone's inbox reader has %d open asks and %d Inbox threads, want 150 and 600: clone a seed made with --inbox-reader %s", waiting, inboxThreads, meInboxSpeedReader)
	}

	gates := []struct {
		name     string
		new, old []string
	}{
		{"page", []string{"/api/v2/me/inbox"},
			[]string{"/api/v1/inbox", "/api/v1/me/replies?kind=reply,agent&state=inbox"}},
		{"CLI", []string{"/api/v2/me/inbox?state=unread"},
			[]string{"/api/v1/inbox?assignee=me", "/api/v1/me/replies?kind=reply,agent"}},
		{"number", []string{"/api/v2/me/inbox?shape=counts"},
			[]string{"/api/v1/me/asks/waiting-count", "/api/v1/me/replies?kind=reply,agent&limit=1"}},
	}
	// Every read is served twice before any is timed: a text the clone holds no display tree of is
	// read for display and its tree stored by the first read that meets it, as a server's
	// text-tree fill would have stored it, so no timed read pays that reading.
	for _, gate := range gates {
		for range 2 {
			bench.serve(t, gate.new)
			bench.serve(t, gate.old)
		}
	}
	for _, gate := range gates {
		t.Run(gate.name, func(t *testing.T) {
			attrReset()
			verdict := bench.decide(t, gate.new, gate.old)
			attrReport(t, gate.name)
			if verdict != meInboxPassed {
				t.Errorf("the %s gate is %s: %v is not shown no slower than %v", gate.name, verdict, gate.new, gate.old)
			}
		})
	}
	t.Run("explain", func(t *testing.T) {
		attrMu.Lock()
		captured := maps.Clone(attrSQL)
		attrMu.Unlock()
		for label, statement := range captured {
			var plan []string
			for range 3 {
				plan = plan[:0]
				rows, err := database.Pool.Query(t.Context(), "explain (analyze, buffers, summary) "+statement.sql, statement.args...)
				if err != nil {
					t.Logf("EXPLAIN %s: %v", label, err)
					break
				}
				for rows.Next() {
					var line string
					if err := rows.Scan(&line); err != nil {
						t.Fatal(err)
					}
					plan = append(plan, line)
				}
				rows.Close()
			}
			t.Logf("EXPLAIN %s\n%s", label, strings.Join(plan, "\n"))
		}
	})
	t.Run("body", func(t *testing.T) { bench.checkBody(t, scale) })
	t.Run("the /api/v2 pair, reported", func(t *testing.T) {
		// A list that renders each ask whole reads at most includedPageMax a page, so the asks are
		// read in as many pages of that as the reader's waiting asks fill.
		var pair []string
		for offset := 0; offset < waiting; offset += includedPageMax {
			pair = append(pair, fmt.Sprintf("/api/v2/asks?state=open&waiting_on=me&include=thread&limit=%d&offset=%d", includedPageMax, offset))
		}
		for page := range 4 {
			pair = append(pair, fmt.Sprintf("/api/v2/me/threads?kind=reply,agent&state=inbox&limit=200&offset=%d", 200*page))
		}
		samples := bench.sample(t, pair, meInboxSpeedSamples)
		t.Logf("the /api/v2 pair read whole: p50 %s p90 %s, db p50 %s", samples.percentile(50), samples.percentile(90), samples.dbPercentile(50))
	})
}

// meInboxVerdict is a gate's decision: passed, failed or undecided.
type meInboxVerdict string

const (
	meInboxPassed    meInboxVerdict = "passed"
	meInboxFailed    meInboxVerdict = "failed"
	meInboxUndecided meInboxVerdict = "undecided"
)

// meInboxBench serves the reader's requests on one server over the clone, with the reader's own
// signed session cookie and the display trees, as the page reads.
type meInboxBench struct {
	handler http.Handler
	cookie  *http.Cookie
	db      *meInboxDBTime
	random  *rand.Rand
}

func newMeInboxBench(t *testing.T, database *store.Store) *meInboxBench {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), meInboxSpeedReader)
	if err != nil {
		t.Fatalf("establish the reader's session: %v", err)
	}
	seedPeople(t, database, meInboxSpeedReader)
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(meInboxSpeedReader, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	db := &meInboxDBTime{}
	handler, _, _ := newTestServer(t, testServerOptions{
		store: database, tracer: db,
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		settle:   xidFixtureSettlesNothing,
	})
	return &meInboxBench{handler: handler, cookie: cookie, db: db, random: rand.New(rand.NewPCG(1152, 5))}
}

// serve sends the reads of one arm together, as the page sends them, and answers the wall time
// of the slowest and the database time of all of them; each read must answer 200. Each read runs
// under the pprof label reads, its arm's targets, which every goroutine it starts inherits, so a
// CPU profile of the run (go test -cpuprofile) gives each arm's own CPU time (pprof -tagfocus).
func (b *meInboxBench) serve(t *testing.T, targets []string) (time.Duration, time.Duration) {
	t.Helper()
	before := b.db.total.Load()
	var wait sync.WaitGroup
	codes := make([]int, len(targets))
	started := time.Now()
	arm := pprof.Labels("reads", strings.Join(targets, " "))
	for index, target := range targets {
		wait.Add(1)
		go func() {
			defer wait.Done()
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.AddCookie(b.cookie)
			request.Header.Set(displayTreesHeader, "1")
			response := httptest.NewRecorder()
			pprof.Do(request.Context(), arm, func(context.Context) {
				handlerStarted := time.Now()
				b.handler.ServeHTTP(response, request)
				attrRecord("HANDLER "+strings.Join(targets, " ")+" | "+target, time.Since(handlerStarted))
			})
			codes[index] = response.Code
		}()
	}
	wait.Wait()
	elapsed := time.Since(started)
	for index, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("GET %s answered %d, want 200", targets[index], code)
		}
	}
	return elapsed, time.Duration(b.db.total.Load() - before)
}

// meInboxSamples is one arm's wall times and database times.
type meInboxSamples struct {
	wall, db []time.Duration
}

func (s meInboxSamples) percentile(p int) time.Duration { return percentileOf(s.wall, p) }

func (s meInboxSamples) dbPercentile(p int) time.Duration { return percentileOf(s.db, p) }

// sample serves targets count times.
func (b *meInboxBench) sample(t *testing.T, targets []string, count int) meInboxSamples {
	t.Helper()
	var samples meInboxSamples
	for range count {
		wall, db := b.serve(t, targets)
		samples.wall, samples.db = append(samples.wall, wall), append(samples.db, db)
	}
	return samples
}

// alternate serves first and second count times each, one after the other in turn, so drift over
// the run falls on both.
func (b *meInboxBench) alternate(t *testing.T, first, second []string, count int) (meInboxSamples, meInboxSamples) {
	t.Helper()
	var a, c meInboxSamples
	for range count {
		wall, db := b.serve(t, first)
		a.wall, a.db = append(a.wall, wall), append(a.db, db)
		wall, db = b.serve(t, second)
		c.wall, c.db = append(c.wall, wall), append(c.db, db)
	}
	return a, c
}

// decide times newer against older and older against itself, and decides the gate by decision 10's
// rule for p50 and p90; a gate passes only where both pass.
func (b *meInboxBench) decide(t *testing.T, newer, older []string) meInboxVerdict {
	t.Helper()
	count := meInboxSpeedSamples
	for run := 0; ; run++ {
		newSamples, oldSamples := b.alternate(t, newer, older, count)
		floorA, floorB := b.alternate(t, older, older, count)
		verdict := meInboxPassed
		for _, p := range []int{50, 90} {
			low, high := bootstrapDifference(b.random, newSamples.wall, oldSamples.wall, p)
			_, floor := bootstrapDifference(b.random, floorB.wall, floorA.wall, p)
			pVerdict := meInboxUndecided
			switch {
			case high <= floor:
				pVerdict = meInboxPassed
			case low > floor:
				pVerdict = meInboxFailed
			}
			t.Logf("run %d, %d samples, p%d: new %s, old %s (db new %s, old %s); new minus old in [%s, %s], floor %s: %s",
				run, count, p, newSamples.percentile(p), oldSamples.percentile(p), newSamples.dbPercentile(p),
				oldSamples.dbPercentile(p), low, high, floor, pVerdict)
			switch {
			case pVerdict == meInboxFailed:
				verdict = meInboxFailed
			case pVerdict == meInboxUndecided && verdict == meInboxPassed:
				verdict = meInboxUndecided
			}
		}
		if verdict != meInboxUndecided || run == meInboxSpeedReruns {
			return verdict
		}
		count *= 2
	}
}

// checkBody holds the one read's body to the reads it replaces: no larger than the page's two
// reads together, GET /api/v1/inbox and GET /api/v1/me/replies?kind=reply,agent&state=inbox, and
// no larger than the items its entries equal, GET /api/v1/inbox?assignee=me's and the
// /api/v2/me/threads pages', with meInboxSpeedEntryBytes an entry for what an entry adds. On the
// scale-1 corpus, where the reader can see other people's open asks as production readers do, it
// is also smaller than GET /api/v1/inbox's alone (dispatch://INFRA-1152/spec#b-r-p99): at 0.001
// that read answers little more than the reader's own asks.
func (b *meInboxBench) checkBody(t *testing.T, scale string) {
	t.Helper()
	read := func(target string) []byte {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.AddCookie(b.cookie)
		request.Header.Set(displayTreesHeader, "1")
		response := httptest.NewRecorder()
		b.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d", target, response.Code)
		}
		return response.Body.Bytes()
	}
	one := read("/api/v2/me/inbox")
	var entries struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(one, &entries); err != nil {
		t.Fatal(err)
	}
	mine := len(read("/api/v1/inbox?assignee=me"))
	threads := 0
	for offset := 0; ; offset += 200 {
		page := read(fmt.Sprintf("/api/v2/me/threads?kind=reply,agent&state=inbox&limit=200&offset=%d", offset))
		threads += len(page)
		var listed struct {
			Items []any `json:"items"`
		}
		if err := json.Unmarshal(page, &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed.Items) < 200 {
			break
		}
	}
	every, replies := len(read("/api/v1/inbox")), len(read("/api/v1/me/replies?kind=reply,agent&state=inbox"))
	items := mine + threads + meInboxSpeedEntryBytes*len(entries.Items)
	t.Logf("body: the one read %d bytes for %d entries; the page's reads %d (GET /api/v1/inbox %d, GET /api/v1/me/replies %d); the items %d (GET /api/v1/inbox?assignee=me %d, the threads pages %d, %d an entry)",
		len(one), len(entries.Items), every+replies, every, replies, items, mine, threads, meInboxSpeedEntryBytes)
	if len(one) > every+replies || len(one) > items {
		t.Errorf("the one read's body is %d bytes, want at most the page's reads' %d and the items' %d", len(one), every+replies, items)
	}
	if scale == "1" && len(one) >= every {
		t.Errorf("the one read's body is %d bytes, want less than GET /api/v1/inbox's %d", len(one), every)
	}
}

// bootstrapDifference is the 95% interval of the p-th percentile of newer less that of older,
// over meInboxSpeedResamples resamples of each with replacement.
func bootstrapDifference(random *rand.Rand, newer, older []time.Duration, p int) (time.Duration, time.Duration) {
	differences := make([]time.Duration, meInboxSpeedResamples)
	a, c := make([]time.Duration, len(newer)), make([]time.Duration, len(older))
	for index := range differences {
		for k := range a {
			a[k] = newer[random.IntN(len(newer))]
		}
		for k := range c {
			c[k] = older[random.IntN(len(older))]
		}
		differences[index] = percentileOf(a, p) - percentileOf(c, p)
	}
	slices.Sort(differences)
	return differences[meInboxSpeedResamples*25/1000], differences[meInboxSpeedResamples*975/1000-1]
}

// percentileOf is the p-th percentile of values, nearest rank.
func percentileOf(values []time.Duration, p int) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := max(1, (p*len(sorted)+99)/100)
	return sorted[rank-1]
}

// meInboxDBTime sums the time of every statement the server sends (a pgx.QueryTracer).
type meInboxDBTime struct {
	total atomic.Int64
}

type meInboxDBStarted struct{}

func (d *meInboxDBTime) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	arm, _ := pprof.Label(ctx, "reads")
	label := strings.Join(strings.Fields(data.SQL), " ")
	if strings.HasPrefix(label, "set transaction snapshot") {
		label = "set transaction snapshot"
	}
	counting := strings.Contains(label, "select now(), pg_current_snapshot()::text, 0,")
	if len(label) > 90 {
		label = label[:90]
	}
	if counting || strings.HasPrefix(label, "select coalesce(a.author->>'kind'") || strings.HasPrefix(label, "with recursive picked") {
		attrMu.Lock()
		if _, held := attrSQL[label]; !held {
			attrSQL[label] = attrStatement{sql: data.SQL, args: slices.Clone(data.Args)}
		}
		attrMu.Unlock()
	}
	ctx = context.WithValue(ctx, attrKey{}, arm+" | "+label)
	return context.WithValue(ctx, meInboxDBStarted{}, time.Now())
}

func (d *meInboxDBTime) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if started, ok := ctx.Value(meInboxDBStarted{}).(time.Time); ok {
		elapsed := time.Since(started)
		d.total.Add(int64(elapsed))
		if key, ok := ctx.Value(attrKey{}).(string); ok {
			attrRecord(key, elapsed)
		}
	}
}

type attrKey struct{}

var (
	attrMu    sync.Mutex
	attrTimes = map[string][]time.Duration{}
	attrSQL   = map[string]attrStatement{}
)

type attrStatement struct {
	sql  string
	args []any
}

func attrRecord(key string, d time.Duration) {
	attrMu.Lock()
	attrTimes[key] = append(attrTimes[key], d)
	attrMu.Unlock()
}

func attrReport(t *testing.T, gate string) {
	attrMu.Lock()
	defer attrMu.Unlock()
	keys := make([]string, 0, len(attrTimes))
	for key := range attrTimes {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		times := attrTimes[key]
		t.Logf("ATTR %s: %s n=%d p50=%s p90=%s", gate, key, len(times), percentileOf(times, 50), percentileOf(times, 90))
	}
	clear(attrTimes)
}

func attrReset() {
	attrMu.Lock()
	clear(attrTimes)
	attrMu.Unlock()
}

// openInboxSpeedClone opens the clone dsn names, which must be the database dispatch_press_trace
// on a loopback PostgreSQL, with no password in the URL (PGPASSWORD gives it), no TLS fallback and
// no other startup parameter than the store's own, at scale 0.001 or 1. It admits any port, unlike
// openExpertPressClone, so a builds Job runs it on its PostgreSQL sidecar (inbox-speed-job.sh).
func openInboxSpeedClone(t *testing.T, dsn, scale string) *store.Store {
	t.Helper()
	if scale != "0.001" && scale != "1" {
		t.Fatalf("%s must be 0.001 or 1", expertPressScaleEnv)
	}
	if os.Getenv("PGSERVICE") != "" {
		t.Fatal("unset PGSERVICE before timing the private clone")
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("read %s: %v", expertPressDatabaseEnv, err)
	}
	if _, hasPassword := parsed.User.Password(); hasPassword {
		t.Fatalf("%s names a password; give it in PGPASSWORD", expertPressDatabaseEnv)
	}
	config, err := store.ConnConfig(dsn)
	if err != nil {
		t.Fatalf("read the clone's connection configuration: %v", err)
	}
	if config.Host != "127.0.0.1" || config.Database != "dispatch_press_trace" || config.TLSConfig != nil ||
		len(config.Fallbacks) != 0 || len(config.RuntimeParams) != 1 || config.RuntimeParams["jit"] != "off" {
		t.Fatal("the PostgreSQL configuration must name dispatch_press_trace on 127.0.0.1, with no fallbacks or extra startup parameters")
	}
	database, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open the clone: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	var loopback bool
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(current_database() = 'dispatch_press_trace' and inet_server_addr() = '127.0.0.1'::inet
			and current_setting('transaction_read_only') = 'off' and not pg_is_in_recovery(), false)`).Scan(&loopback); err != nil {
		t.Fatalf("read the connected database's identity: %v", err)
	}
	if !loopback {
		t.Fatal("the connected database is not the writable loopback clone dispatch_press_trace")
	}
	versions, err := store.CheckVersions(t.Context(), dsn)
	if err != nil {
		t.Fatalf("check the clone's migration records: %v", err)
	}
	if !versions.OK() || len(versions.Pending) != 0 || len(versions.Backfills) != 0 {
		t.Fatal("the clone must already be migrated for this build")
	}
	return database
}
