//go:build testhooks

package api

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
			verdict := bench.decide(t, gate.new, gate.old)
			if verdict != meInboxPassed {
				t.Errorf("the %s gate is %s: %v is not shown no slower than %v", gate.name, verdict, gate.new, gate.old)
			}
		})
	}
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
