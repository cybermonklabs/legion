package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	meInboxSpeedReader     = "inbox-reader@example.com" // dispatch-seed --profile expert-press --inbox-reader
	meInboxSpeedSamples    = 200
	meInboxSpeedResamples  = 10_000
	meInboxSpeedReruns     = 2
	meInboxSpeedEntryBytes = 160
	meInboxThreadPageSize  = 200
)

// MeasureMeInboxSpeed compares the page, command line, and badge's Inbox reads against their
// predecessors on a disposable clone. It reports wall and query times and checks response sizes.
// A slower or undecided comparison fails the command, as does a clone without the seeded reader.
func MeasureMeInboxSpeed(ctx context.Context, out io.Writer, databaseURL, scale string) (err error) {
	database, err := openInboxSpeedClone(ctx, databaseURL, scale)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	logf := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }

	var others, waiting, inboxThreads int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from user_threads where login <> $1),
		       (select count(*) from asks where asked_of = $1 and state = 'open'),
		       (select count(*) from user_threads where login = $1 and dismissed_at is null)
	`, meInboxSpeedReader).Scan(&others, &waiting, &inboxThreads); err != nil {
		return fmt.Errorf("count the clone's Inbox rows: %w", err)
	}
	logf("corpus: %d user_threads rows of other readers", others)
	if waiting != 150 || inboxThreads != 600 {
		return fmt.Errorf("the clone's inbox reader has %d open asks and %d Inbox threads, want 150 and 600: clone a seed made with --inbox-reader %s", waiting, inboxThreads, meInboxSpeedReader)
	}

	keys := auth.SingleSigningKey("signing-key")
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(ctx, meInboxSpeedReader)
	if err != nil {
		return fmt.Errorf("establish the reader's session: %w", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, keys, nil)
	for _, login := range []string{meInboxSpeedReader, "alice", "bob"} {
		if err := people.Record(ctx, login); err != nil {
			return fmt.Errorf("record person %q: %w", login, err)
		}
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(meInboxSpeedReader, generation, keys, true))
	if err != nil {
		return fmt.Errorf("parse the reader's session cookie: %w", err)
	}
	bench := meInboxBench{cookie: cookie, random: rand.New(rand.NewPCG(1152, 5))}
	pool, err := tracedCorpusPool(ctx, database.Pool, &bench.db)
	if err != nil {
		return fmt.Errorf("open the Inbox API's traced pool: %w", err)
	}
	defer pool.Close()
	traced := &store.Store{Pool: pool}

	const serverURL = "https://dispatch.example"
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: traced, Events: broker, Origins: text.ServerOrigins(serverURL, nil, nil), Settle: 24 * time.Hour,
	})
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if shutdownErr := documents.Shutdown(stopCtx); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shut down document service: %w", shutdownErr))
		}
	}()
	deps, err := NewDeps(DepsInput{
		Store: traced, Identity: identity.CookieIdentity{SigningKey: keys, Sessions: sessions},
		ServerURL: serverURL, Docs: documents, Events: broker,
	})
	if err != nil {
		return fmt.Errorf("create Inbox API dependencies: %w", err)
	}
	mux := http.NewServeMux()
	lifetime, stop := context.WithCancel(ctx)
	background := Register(mux, lifetime, deps)
	defer func() {
		stop()
		background.Wait()
	}()
	bench.handler = mux
	return bench.measure(ctx, logf, scale, waiting)
}

// openInboxSpeedClone admits only a migrated and writable loopback clone, on any explicit
// port so the shell driver can use a PostgreSQL sidecar. The URL does not carry the password.
func openInboxSpeedClone(ctx context.Context, databaseURL, scale string) (_ *store.Store, err error) {
	if scale != "0.001" && scale != "1" {
		return nil, errors.New("--scale must be 0.001 or 1")
	}
	if os.Getenv("PGSERVICE") != "" {
		return nil, errors.New("unset PGSERVICE before timing the private clone")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil || parsed.Port() == "" || databaseURL != "postgres://legion_test@127.0.0.1:"+parsed.Port()+"/dispatch_press_trace?sslmode=disable" {
		return nil, errors.New("--database-url must be postgres://legion_test@127.0.0.1:<port>/dispatch_press_trace?sslmode=disable; supply the password in PGPASSWORD")
	}
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("read the clone's connection configuration: %w", err)
	}
	if config.Host != "127.0.0.1" || config.Port == 0 || config.Database != "dispatch_press_trace" || config.User != "legion_test" ||
		config.TLSConfig != nil || len(config.Fallbacks) != 0 || config.ValidateConnect != nil ||
		len(config.RuntimeParams) != 1 || config.RuntimeParams["jit"] != "off" {
		return nil, errors.New("effective PostgreSQL configuration must use the private clone without connection fallbacks or extra startup parameters")
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open the clone: %w", err)
	}
	defer func() {
		if err != nil {
			database.Pool.Close()
		}
	}()
	var loopback bool
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(current_database() = 'dispatch_press_trace'
			and current_user = 'legion_test' and session_user = 'legion_test'
			and inet_server_addr() = '127.0.0.1'::inet and inet_server_port() = $1
			and current_schemas(false) = array['public']::name[]
			and current_setting('transaction_read_only') = 'off' and not pg_is_in_recovery(), false)
	`, int32(config.Port)).Scan(&loopback); err != nil {
		return nil, fmt.Errorf("read the connected database's identity: %w", err)
	}
	if !loopback {
		return nil, errors.New("the connected database is not the writable loopback clone dispatch_press_trace with the public schema")
	}
	versions, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("check the clone's migration records: %w", err)
	}
	if !versions.OK() || len(versions.Pending) != 0 || len(versions.Backfills) != 0 {
		var report strings.Builder
		versions.Write(&report)
		return nil, fmt.Errorf("the clone must already be migrated for this build:\n%s", report.String())
	}
	return database, nil
}

type meInboxBench struct {
	handler http.Handler
	cookie  *http.Cookie
	db      meInboxDBTime
	random  *rand.Rand
}

func (b *meInboxBench) measure(ctx context.Context, logf func(string, ...any), scale string, waiting int) error {
	gates := []struct {
		name     string
		new, old meInboxArm
	}{
		{"page", newMeInboxArm("/api/v2/me/inbox"),
			newMeInboxArm("/api/v1/inbox", "/api/v1/me/replies?kind=reply,agent&state=inbox")},
		{"CLI", newMeInboxArm("/api/v2/me/inbox?state=unread"),
			newMeInboxArm("/api/v1/inbox?assignee=me", "/api/v1/me/replies?kind=reply,agent")},
		{"number", newMeInboxArm("/api/v2/me/inbox?shape=counts"),
			newMeInboxArm("/api/v1/me/asks/waiting-count", "/api/v1/me/replies?kind=reply,agent&limit=1")},
	}
	// Run both arms twice before sampling so a timed read does not fill cold display trees.
	for _, gate := range gates {
		for range 2 {
			if _, _, err := b.serve(ctx, gate.new); err != nil {
				return fmt.Errorf("warm up the %s gate: %w", gate.name, err)
			}
			if _, _, err := b.serve(ctx, gate.old); err != nil {
				return fmt.Errorf("warm up the %s baseline: %w", gate.name, err)
			}
		}
	}
	var failures error
	for _, gate := range gates {
		logf("gate: %s", gate.name)
		verdict, err := b.decide(ctx, logf, gate.new, gate.old)
		if err != nil {
			return errors.Join(failures, fmt.Errorf("%s gate: %w", gate.name, err))
		}
		if verdict != meInboxPassed {
			failures = errors.Join(failures, fmt.Errorf("the %s gate is %s: %v is not shown no slower than %v", gate.name, verdict, gate.new.targets, gate.old.targets))
		}
	}
	failures = errors.Join(failures, b.checkBody(ctx, logf, scale))

	// For comparison, report the other v2 routes with all of the reader's ask and thread pages.
	var pair []string
	for offset := 0; offset < waiting; offset += includedPageMax {
		pair = append(pair, fmt.Sprintf("/api/v2/asks?state=open&waiting_on=me&include=thread&limit=%d&offset=%d", includedPageMax, offset))
	}
	for page := range 4 {
		pair = append(pair, meInboxThreadPage(page*meInboxThreadPageSize))
	}
	arm := newMeInboxArm(pair...)
	samples := newMeInboxSamples(meInboxSpeedSamples)
	for index := range samples.wall {
		wall, db, err := b.serve(ctx, arm)
		if err != nil {
			return errors.Join(failures, fmt.Errorf("sample the /api/v2 pair: %w", err))
		}
		samples.wall[index], samples.db[index] = wall, db
	}
	logf("the /api/v2 pair read whole: p50 %s p90 %s, db p50 %s", samples.percentile(50), samples.dbPercentile(50))
	return failures
}

type meInboxArm struct {
	targets []string
	labels  pprof.LabelSet
	codes   []int
}

func newMeInboxArm(targets ...string) meInboxArm {
	return meInboxArm{targets: targets, labels: pprof.Labels("reads", strings.Join(targets, " ")), codes: make([]int, len(targets))}
}

func (b *meInboxBench) read(ctx context.Context, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.AddCookie(b.cookie)
	request.Header.Set(displayTreesHeader, "1")
	return measureRoute(b.handler, request)
}

// serve sends an arm's reads together, as the page does. It measures the wall time until all
// responses finish and sums the traced queries, which can overlap. Each read must answer 200.
func (b *meInboxBench) serve(ctx context.Context, arm meInboxArm) (time.Duration, time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	before := b.db.total.Load()
	var wait sync.WaitGroup
	started := time.Now()
	for index, target := range arm.targets {
		wait.Go(func() {
			pprof.Do(ctx, arm.labels, func(ctx context.Context) {
				arm.codes[index] = b.read(ctx, target).Code
			})
		})
	}
	wait.Wait()
	elapsed := time.Since(started)
	for index, code := range arm.codes {
		if code != http.StatusOK {
			return 0, 0, fmt.Errorf("GET %s answered %d, want 200", arm.targets[index], code)
		}
	}
	return elapsed, time.Duration(b.db.total.Load() - before), nil
}

type meInboxSamples struct {
	wall, db []time.Duration
}

func newMeInboxSamples(count int) meInboxSamples {
	return meInboxSamples{wall: make([]time.Duration, count), db: make([]time.Duration, count)}
}

func (s meInboxSamples) percentile(p int) time.Duration { return meInboxPercentile(s.wall, p) }

func (s meInboxSamples) dbPercentile(p int) time.Duration { return meInboxPercentile(s.db, p) }

// alternate serves each arm once per pair of samples so drift over the run falls on both.
func (b *meInboxBench) alternate(ctx context.Context, first, second meInboxArm, count int) (a, c meInboxSamples, err error) {
	a, c = newMeInboxSamples(count), newMeInboxSamples(count)
	for index := range count {
		a.wall[index], a.db[index], err = b.serve(ctx, first)
		if err != nil {
			return a, c, err
		}
		c.wall[index], c.db[index], err = b.serve(ctx, second)
		if err != nil {
			return a, c, err
		}
	}
	return a, c, nil
}

type meInboxVerdict string

const (
	meInboxPassed    meInboxVerdict = "passed"
	meInboxFailed    meInboxVerdict = "failed"
	meInboxUndecided meInboxVerdict = "undecided"
)

// A percentile passes when the upper bound of new minus old is no higher than that of old
// minus old, and fails when its lower bound is higher. A gate passes only when both pass.
func (b *meInboxBench) decide(ctx context.Context, logf func(string, ...any), newer, older meInboxArm) (meInboxVerdict, error) {
	count := meInboxSpeedSamples
	for run := 0; ; run++ {
		newSamples, oldSamples, err := b.alternate(ctx, newer, older, count)
		if err != nil {
			return "", err
		}
		floorA, floorB, err := b.alternate(ctx, older, older, count)
		if err != nil {
			return "", err
		}
		verdict := meInboxPassed
		for _, p := range []int{50, 90} {
			low, high := meInboxBootstrapDifference(b.random, newSamples.wall, oldSamples.wall, p)
			_, floor := meInboxBootstrapDifference(b.random, floorB.wall, floorA.wall, p)
			pVerdict := meInboxUndecided
			switch {
			case high <= floor:
				pVerdict = meInboxPassed
			case low > floor:
				pVerdict = meInboxFailed
			}
			logf("run %d, %d samples, p%d: new %s, old %s (db new %s, old %s); new minus old in [%s, %s], floor %s: %s",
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
			return verdict, nil
		}
		count *= 2
	}
}

func meInboxThreadPage(offset int) string {
	return fmt.Sprintf("/api/v2/me/threads?kind=reply,agent&state=inbox&limit=%d&offset=%d", meInboxThreadPageSize, offset)
}

// checkBody compares the Inbox body against the old page reads, and against the equivalent
// items plus the per-entry allowance. At full scale it must also beat the old asks read alone.
func (b *meInboxBench) checkBody(ctx context.Context, logf func(string, ...any), scale string) error {
	read := func(target string) ([]byte, error) {
		response := b.read(ctx, target)
		if response.Code != http.StatusOK {
			return nil, fmt.Errorf("GET %s answered %d, want 200", target, response.Code)
		}
		return response.Body.Bytes(), nil
	}
	one, err := read("/api/v2/me/inbox")
	if err != nil {
		return err
	}
	var entries struct {
		Items []struct{} `json:"items"`
	}
	if err := json.Unmarshal(one, &entries); err != nil {
		return fmt.Errorf("decode the Inbox body: %w", err)
	}
	mine, err := read("/api/v1/inbox?assignee=me")
	if err != nil {
		return err
	}
	threads := 0
	for offset := 0; ; offset += meInboxThreadPageSize {
		page, err := read(meInboxThreadPage(offset))
		if err != nil {
			return err
		}
		threads += len(page)
		var listed struct {
			Items []struct{} `json:"items"`
		}
		if err := json.Unmarshal(page, &listed); err != nil {
			return fmt.Errorf("decode thread page at offset %d: %w", offset, err)
		}
		if len(listed.Items) < meInboxThreadPageSize {
			break
		}
	}
	every, err := read("/api/v1/inbox")
	if err != nil {
		return err
	}
	replies, err := read("/api/v1/me/replies?kind=reply,agent&state=inbox")
	if err != nil {
		return err
	}
	pageBytes := len(every) + len(replies)
	items := len(mine) + threads + meInboxSpeedEntryBytes*len(entries.Items)
	logf("body: the one read %d bytes for %d entries; the page's reads %d (GET /api/v1/inbox %d, GET /api/v1/me/replies %d); the items %d (GET /api/v1/inbox?assignee=me %d, the threads pages %d, %d an entry)",
		len(one), len(entries.Items), pageBytes, len(every), len(replies), items, len(mine), threads, meInboxSpeedEntryBytes)
	var failures error
	if len(one) > pageBytes || len(one) > items {
		failures = fmt.Errorf("the one read's body is %d bytes, want at most the page's reads' %d and the items' %d", len(one), pageBytes, items)
	}
	if scale == "1" && len(one) >= len(every) {
		failures = errors.Join(failures, fmt.Errorf("the one read's body is %d bytes, want less than GET /api/v1/inbox's %d", len(one), len(every)))
	}
	return failures
}

// meInboxBootstrapDifference returns the 95% interval of the difference at percentile p,
// resampling each arm with replacement. The scratch slices are filled anew each draw.
func meInboxBootstrapDifference(random *rand.Rand, newer, older []time.Duration, p int) (time.Duration, time.Duration) {
	differences := make([]time.Duration, meInboxSpeedResamples)
	a, c := make([]time.Duration, len(newer)), make([]time.Duration, len(older))
	for index := range differences {
		for k := range a {
			a[k] = newer[random.IntN(len(newer))]
		}
		for k := range c {
			c[k] = older[random.IntN(len(older))]
		}
		differences[index] = meInboxSortPercentile(a, p) - meInboxSortPercentile(c, p)
	}
	slices.Sort(differences)
	return differences[meInboxSpeedResamples*25/1000], differences[meInboxSpeedResamples*975/1000-1]
}

func meInboxPercentile(values []time.Duration, p int) time.Duration {
	return meInboxSortPercentile(slices.Clone(values), p)
}

// meInboxSortPercentile sorts values in place and takes the nearest rank. An arm has samples.
func meInboxSortPercentile(values []time.Duration, p int) time.Duration {
	slices.Sort(values)
	return values[(p*len(values)+99)/100-1]
}

// meInboxDBTime sums client-side query spans on the handler's pool, excluding cookie lookup
// on the separate session pool. Spans include consumption of rows, not just database work.
type meInboxDBTime struct {
	total atomic.Int64
}

type meInboxDBStarted struct{}

func (d *meInboxDBTime) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, meInboxDBStarted{}, time.Now())
}

func (d *meInboxDBTime) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if started, ok := ctx.Value(meInboxDBStarted{}).(time.Time); ok {
		d.total.Add(int64(time.Since(started)))
	}
}
