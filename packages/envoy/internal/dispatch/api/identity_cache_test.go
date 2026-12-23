package api_test

// This file is of the external test package: the state table of the drops reaches the sign-out
// and the sign-in callback, which are the router's (internal/dispatch/routes), and the router
// imports this package, so only a test outside it can build the router as main does.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cacheSigningKey is the one-key set this file's processes sign their cookies with.
var cacheSigningKey = auth.SingleSigningKey("identity-cache-signing-key")

// identityStatements are the statements an identity read runs, each by what runs it, as the
// server sends them: a cookie's session generation
// (peoplestore.PgSessionStore.CurrentSessionGeneration) and its membership
// (peoplestore.PgPeopleStore.Membership), a person's record for IAP and header identity
// (peoplestore.PgPeopleStore.Record), and a personal token's lookup, one statement over both of
// its tables (lookUpPersonalToken).
var identityStatements = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"CurrentSessionGeneration", regexp.MustCompile(`(?is)^\s*select\s+generation\s+from\s+user_sessions\s+where\s+login\b`)},
	{"PgPeopleStore.Membership", regexp.MustCompile(`(?is)^\s*select\s+refresh_token\s*,\s*now\(\)\s*-\s*confirmed_at\b.*\bfrom\s+people\b`)},
	{"PgPeopleStore.Record", regexp.MustCompile(`(?is)^\s*insert\s+into\s+people\s*\(\s*email\s*\)\s*values\s*\(\s*\$1\s*\)\s*on\s+conflict\b`)},
	{"the personal token's lookup", regexp.MustCompile(`(?is)\bfrom\s+agent_(read_)?tokens\s+where\s+token_hash\b`)},
}

// tokenUse is the statement that writes a personal token's use (agentTokenUse).
var tokenUse = regexp.MustCompile(`(?is)^\s*update\s+agent_(read_)?tokens\s+set\s+last_used_at\b`)

// counted is how many times each identity statement ran, by its name, and how many token use
// writes ran (use).
type counted struct {
	statements map[string]int
	use        int
}

// total is how many identity statements ran.
func (c counted) total() int {
	sum := 0
	for _, n := range c.statements {
		sum += n
	}
	return sum
}

// String names each identity statement that ran, with how many times, and the use writes.
func (c counted) String() string {
	parts := []string{}
	for _, statement := range identityStatements {
		if n := c.statements[statement.name]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s ×%d", statement.name, n))
		}
	}
	if c.use > 0 {
		parts = append(parts, fmt.Sprintf("the personal token's use ×%d", c.use))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// statementCounter counts the statements a process's store sent (storetest.SentStore) from the
// last take on.
type statementCounter struct {
	sent *storetest.SentStatements
	from int
}

// take counts the identity statements and use writes sent since the last take. It fails t when
// the recorder could not read a connection, since an unread statement may be one it counts.
func (c *statementCounter) take(t *testing.T) counted {
	t.Helper()
	if blind := c.sent.Blind(); len(blind) > 0 {
		t.Fatalf("the statement recorder could not read what the server sent: %v", blind)
	}
	statements := c.sent.Statements()
	got := counted{statements: map[string]int{}}
	for _, statement := range statements[c.from:] {
		for _, identityStatement := range identityStatements {
			if identityStatement.pattern.MatchString(statement.SQL) {
				got.statements[identityStatement.name]++
			}
		}
		if tokenUse.MatchString(statement.SQL) {
			got.use++
		}
	}
	c.from = len(statements)
	return got
}

// cacheProcess is one Dispatch server process over a store of its own whose every statement is
// counted: raw is the store untraced, for a test's own reads and writes; people and sessions are
// the process's stores over the counted one; cache is its identity cache, on clock, or nil for a
// process built with api.DepsInput.IdentityCacheOff.
type cacheProcess struct {
	raw      *store.Store
	counter  *statementCounter
	people   *peoplestore.PgPeopleStore
	sessions *peoplestore.PgSessionStore
	cache    *identity.Cache
	clock    *clocktest.Fake
	handler  http.Handler
}

// newCacheStores opens the process's stores over raw, a database of the test's own: raw itself,
// and a store over it whose every statement the process's counter reads.
func newCacheStores(t *testing.T, off bool, raw *store.Store) (*cacheProcess, *store.Store) {
	t.Helper()
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, raw, sent)
	process := &cacheProcess{
		raw:      raw,
		counter:  &statementCounter{sent: sent},
		people:   peoplestore.NewPgPeopleStore(recorded.Pool, cacheSigningKey, nil),
		sessions: peoplestore.NewPgSessionStore(recorded.Pool),
		clock:    clocktest.New(time.Now()),
	}
	if !off {
		process.cache = identity.NewCache(process.clock)
	}
	return process, recorded
}

// standingDatabaseClock is database reopened so that its unqualified now() answers at, whatever
// the time: a schema of the test's own, holding the function, goes before pg_catalog in the
// search path. A row that dates a token's use a few seconds short of a minute back then reads it
// short of the minute however long the runner takes between its statements.
func standingDatabaseClock(t *testing.T, database *store.Store, at time.Time) *store.Store {
	t.Helper()
	at = at.UTC().Truncate(time.Microsecond)
	const schema = "standing_clock"
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create schema %[1]s;
		create function %[1]s.now() returns timestamptz language sql stable as $$ select '%[2]s'::timestamptz $$;
	`, schema, at.Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("stand the database's clock still: %v", err)
	}
	standing := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	})
	var now time.Time
	if err := standing.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil || !now.Equal(at) {
		t.Fatalf("the standing clock reads %s (%v), want %s", now, err, at)
	}
	return standing
}

// documentsFor is a document service over database for person, shut down once t ends.
func documentsFor(t *testing.T, database *store.Store, broker *events.Broker, person identity.Identity) *docs.Service {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return documents
}

// newAPIProcess is the API main serves, alone, over a process's stores on raw: Identity is what
// person builds from them and the process's cache, and the API keeps its personal tokens in the
// same cache, or in none where off builds it with api.DepsInput.IdentityCacheOff.
func newAPIProcess(t *testing.T, off bool, raw *store.Store, person func(*cacheProcess) identity.Identity) *cacheProcess {
	t.Helper()
	process, recorded := newCacheStores(t, off, raw)
	broker := events.NewBroker()
	caller := person(process)
	deps, err := api.NewDeps(api.DepsInput{
		Store: recorded, Identity: caller, IdentityCache: process.cache, IdentityCacheOff: off,
		Docs: documentsFor(t, recorded, broker, caller), Events: broker,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	process.handler = mux
	return process
}

// serve answers request on the process.
func (p *cacheProcess) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	p.handler.ServeHTTP(response, request)
	return response
}

// mintToken mints a personal token holding scopes through the route a person mints one on, as
// the person request names (asPerson), and answers its id and secret.
func (p *cacheProcess) mintToken(t *testing.T, asPerson func(*http.Request) *http.Request, name string, scopes []string) (id, secret string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "scopes": scopes})
	if err != nil {
		t.Fatal(err)
	}
	request := asPerson(httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/v1/me/agent-tokens", strings.NewReader(string(body))))
	request.Header.Set("Content-Type", "application/json")
	response := p.serve(request)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint the %q token: status=%d body=%s", name, response.Code, response.Body.String())
	}
	var minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &minted); err != nil {
		t.Fatalf("read the minted token: %v", err)
	}
	return minted.ID, minted.Token
}

// bearer is GET /api/v1/whoami with token.
func bearer(token string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	return request
}

// withCookie is GET /api/v1/whoami carrying cookie.
func withCookie(cookie *http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil)
	request.AddCookie(cookie)
	return request
}

// headerPerson is the header identity's caller of the cache tests.
const headerPerson = "header.person@d.example"

// asHeaderPerson sends request as headerPerson under header identity.
func asHeaderPerson(request *http.Request) *http.Request {
	request.Header.Set(identity.UserHeader, headerPerson)
	return request
}

// refusedRefresh is a sign-in issuer the cache tests' confirmations never need: each stands, so
// a refresh is a test's failure, and it answers one as the issuer refusing the grant.
type refusedRefresh struct{ t *testing.T }

func (r refusedRefresh) Refresh(context.Context, string) (oidc.Session, error) {
	r.t.Errorf("a membership confirmed at the row's sign-in was refreshed")
	return oidc.Session{}, oidc.ErrGrantRefused
}

// cacheRow is one credential of TestRepeatedRequestsOnOneCredentialRunNoIdentityStatement: the
// process it is presented to, a request presenting it, and what its first request reads.
type cacheRow struct {
	name string
	// build is the process and the request that presents the row's credential, made before any
	// counted request.
	build func(t *testing.T, off bool) (*cacheProcess, func() *http.Request)
	// reads is the identity statements one read of the credential runs, each once, whether
	// the read writes the token's use, and whether its answers carry Dispatch-Token-Expires.
	reads   []string
	use     bool
	expires bool
}

// cacheRows are the credentials the cache keeps: a sign-in cookie whose membership is confirmed, a
// personal token that writes, a read-only one, header identity and Identity-Aware Proxy's.
func cacheRows() []cacheRow {
	const cookiePerson = "cookie.person@d.example"
	tokenRow := func(scopes []string) func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
		return func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
			process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
				return identity.HeaderIdentity{People: p.people, Cache: p.cache}
			})
			_, secret := process.mintToken(t, asHeaderPerson, "the cache's token", scopes)
			return process, func() *http.Request { return bearer(secret) }
		}
	}
	return []cacheRow{
		{
			name: "a sign-in cookie",
			build: func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
				process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
					return identity.CookieIdentity{SigningKey: cacheSigningKey, Sessions: p.sessions, Cache: p.cache, Membership: &identity.Membership{
						People: p.people, Sessions: p.sessions, SignIn: refusedRefresh{t}, Rule: identity.GroupRule{Group: "dispatch-members"}, Cache: p.cache,
					}}
				})
				ctx := t.Context()
				if err := process.people.SignIn(ctx, cookiePerson, "refresh-token", ""); err != nil {
					t.Fatalf("record the sign-in: %v", err)
				}
				generation, err := process.sessions.EnsureSession(ctx, cookiePerson)
				if err != nil {
					t.Fatalf("establish the session: %v", err)
				}
				cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(cookiePerson, generation, cacheSigningKey, false))
				if err != nil {
					t.Fatalf("parse the session cookie: %v", err)
				}
				return process, func() *http.Request { return withCookie(cookie) }
			},
			reads: []string{"CurrentSessionGeneration", "PgPeopleStore.Membership"},
		},
		{name: "a personal token that writes", build: tokenRow([]string{model.ScopePerson}), reads: []string{"the personal token's lookup"}, use: true, expires: true},
		{name: "a read-only personal token", build: tokenRow([]string{model.ScopeRead, model.ScopePerson}), reads: []string{"the personal token's lookup"}, use: true, expires: true},
		{
			name: "header identity",
			build: func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
				process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
					return identity.HeaderIdentity{People: p.people, Cache: p.cache}
				})
				return process, func() *http.Request {
					return asHeaderPerson(httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil))
				}
			},
			reads: []string{"PgPeopleStore.Record"},
		},
		{
			name: "Identity-Aware Proxy's identity",
			build: func(t *testing.T, off bool) (*cacheProcess, func() *http.Request) {
				const audience = "/projects/123456789012/global/backendServices/9876543210"
				keys := oidctest.New(t)
				signing := oidctest.NewES256Key(t, "iap-key")
				keys.Publish(signing)
				// The assertion's times are judged on a clock of their own that stands still, so
				// moving the cache's clock past an entry never expires the assertion.
				judged := clocktest.New(time.Now())
				process := newAPIProcess(t, off, storetest.Open(t), func(p *cacheProcess) identity.Identity {
					return identity.IAPIdentity{
						Verifier: oidc.NewIAPVerifierOn(audience, oidc.NewKeysAt(keys.URL()+"/keys"), judged),
						Rule:     identity.DomainRule{Domain: "example.com"},
						People:   p.people,
						Cache:    p.cache,
					}
				})
				assertion := keys.Mint(t, signing, map[string]any{
					"iss": oidc.IAPIssuer, "aud": audience, "sub": "accounts.google.com:118000000000000000001",
					"email": "a.person@example.com", "hd": "example.com",
					"iat": judged.Now().Add(-time.Minute).Unix(), "exp": judged.Now().Add(10 * time.Minute).Unix(),
				})
				return process, func() *http.Request {
					request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil)
					request.Header.Set(identity.IAPAssertionHeader, assertion)
					return request
				}
			},
			reads: []string{"PgPeopleStore.Record"},
		},
	}
}

// oneRead is what one read of the row's credential runs: each of its identity statements once,
// and the token's use written once where it writes one.
func (row cacheRow) oneRead() counted {
	once := counted{statements: map[string]int{}}
	for _, name := range row.reads {
		once.statements[name] = 1
	}
	if row.use {
		once.use = 1
	}
	return once
}

// identityCacheOff reports whether the test's environment sets DISPATCH_IDENTITY_CACHE_TEST=off,
// the cache tests' negative control: every process is then built with
// api.DepsInput.IdentityCacheOff and identities with no cache.
func identityCacheOff(t *testing.T) bool {
	t.Helper()
	off := os.Getenv("DISPATCH_IDENTITY_CACHE_TEST") == "off"
	if off {
		t.Log("DISPATCH_IDENTITY_CACHE_TEST=off: every process runs with no identity cache, so every row fails")
	}
	return off
}

// Within an entry's 5 seconds, repeated requests and socket checks on one credential run no
// identity statement: for each credential the cache keeps (cacheRows), 100 requests inside 5
// seconds on the cache's clock, which moves just short of 5 seconds across them, run its
// identity statements once, at the first request, and none after it; a token's use is written
// once. Every answer to a token names the expiry the first did (Dispatch-Token-Expires), so a kept
// answer is the same credential as a read one. Once the clock is at 5 seconds from the first read,
// the next request reads once again, and writes no use, which was written under a minute ago. The
// statements are read off the process's connections (storetest.SentStore), by their text.
//
// Its negative control is DISPATCH_IDENTITY_CACHE_TEST=off in the test's environment
// (identityCacheOff): every process is then built with api.DepsInput.IdentityCacheOff and
// identities with no cache, each request reads its credential again, and each row fails naming
// the statements its later requests ran.
func TestRepeatedRequestsOnOneCredentialRunNoIdentityStatement(t *testing.T) {
	t.Parallel()
	off := identityCacheOff(t)
	const requests = 100
	for _, row := range cacheRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process, present := row.build(t, off)
			process.counter.take(t)
			want := row.oneRead()
			start := process.clock.Now()
			step := (identity.IdentityCacheTTL - time.Millisecond) / requests
			var expiry string
			later := counted{statements: map[string]int{}}
			for n := range requests {
				response := process.serve(present())
				if response.Code != http.StatusOK {
					t.Fatalf("request %d: status=%d body=%s, want 200", n+1, response.Code, response.Body.String())
				}
				switch got := response.Header().Get("Dispatch-Token-Expires"); {
				case n == 0:
					if row.expires && got == "" {
						t.Errorf("request 1 carried no Dispatch-Token-Expires header")
					}
					expiry = got
				case got != expiry:
					t.Errorf("request %d named the token's expiry %q, want %q as the first did", n+1, got, expiry)
				}
				got := process.counter.take(t)
				if n == 0 {
					if got.String() != want.String() {
						t.Errorf("the first request ran %s, want %s", got, want)
					}
				} else {
					for name, ran := range got.statements {
						later.statements[name] += ran
					}
					later.use += got.use
				}
				process.clock.Advance(step)
			}
			if later.total() > 0 || later.use > 0 {
				t.Errorf("requests 2 to %d, inside %s of the first, ran %s, want no identity statement and no use written",
					requests, identity.IdentityCacheTTL, later)
			}
			process.clock.Set(start.Add(identity.IdentityCacheTTL))
			if response := process.serve(present()); response.Code != http.StatusOK {
				t.Fatalf("the request %s after the first: status=%d body=%s, want 200", identity.IdentityCacheTTL, response.Code, response.Body.String())
			}
			again := counted{statements: want.statements}
			if got := process.counter.take(t); got.String() != again.String() {
				t.Errorf("the request %s after the first ran %s, want one read again, %s, and no use written within the minute", identity.IdentityCacheTTL, got, again)
			}
		})
	}
}

// Concurrent misses on one credential share one read: for each credential the cache keeps
// (cacheRows), twenty first requests on a fresh process, released together once each stands at a
// barrier, run its identity statements once between them and write a token's use once. Each is
// answered 200, and for a token each names the one expiry (Dispatch-Token-Expires).
//
// Its negative control is TestRepeatedRequestsOnOneCredentialRunNoIdentityStatement's
// (identityCacheOff): each request then reads its credential on its own, as it does on a cache
// whose concurrent misses are not joined, and each row fails naming the reads the twenty ran.
func TestConcurrentFirstRequestsOnOneCredentialShareOneRead(t *testing.T) {
	t.Parallel()
	off := identityCacheOff(t)
	const requests = 20
	for _, row := range cacheRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process, present := row.build(t, off)
			process.counter.take(t)
			presented := make([]*http.Request, requests)
			for n := range presented {
				presented[n] = present()
			}
			var standing sync.WaitGroup
			standing.Add(requests)
			barrier := make(chan struct{})
			answers := make(chan *httptest.ResponseRecorder, requests)
			for _, request := range presented {
				go func() {
					standing.Done()
					<-barrier
					answers <- process.serve(request)
				}()
			}
			testwait.Returns(t, "the twenty requests to stand at the barrier", standing.Wait)
			close(barrier)
			expiries := make([]string, 0, requests)
			for n := range requests {
				response := testwait.Receive(t, fmt.Sprintf("answer %d of the twenty", n+1), answers)
				if response.Code != http.StatusOK {
					t.Errorf("a concurrent first request: status=%d body=%s, want 200", response.Code, response.Body.String())
				}
				expiries = append(expiries, response.Header().Get("Dispatch-Token-Expires"))
			}
			if named := slices.Compact(slices.Sorted(slices.Values(expiries))); len(named) != 1 || (named[0] != "") != row.expires {
				t.Errorf("the twenty answers named the token's expiry as %q, want each to name the same one for a token and none otherwise", named)
			}
			if got, want := process.counter.take(t), row.oneRead(); got.String() != want.String() {
				t.Errorf("twenty concurrent first requests ran %s, want %s: one read between them", got, want)
			}
		})
	}
}

// Each process writes a personal token's use at most once a minute, across the entries a busy
// token's requests refill: a token whose use SQL dates 59 seconds back is read three times, each
// read past the entry of the one before on the cache's clock, and none of the three writes its
// use, since the database finds a minute not yet passed at each; one whose use is dated 61
// seconds back has its use written by the first read alone, and the two refills after it, each a
// read of last_used_at again, write none. Requests inside an entry write nothing either. The
// database's clock stands still (standingDatabaseClock), so the second short of the minute stays
// short of it however long the runner takes.
func TestATokensUseIsWrittenAtMostOnceAMinuteAcrossRefills(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		ago    time.Duration
		writes []int
	}{
		{"its use 59 seconds ago", 59 * time.Second, []int{0, 0, 0}},
		{"its use 61 seconds ago", 61 * time.Second, []int{1, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process := newAPIProcess(t, false, standingDatabaseClock(t, storetest.Open(t), time.Now()), func(p *cacheProcess) identity.Identity {
				return identity.HeaderIdentity{People: p.people, Cache: p.cache}
			})
			id, secret := process.mintToken(t, asHeaderPerson, "a busy agent's token", []string{model.ScopePerson})
			var dated time.Time
			if err := process.raw.Pool.QueryRow(t.Context(), `
				update agent_tokens set last_used_at = now() - make_interval(secs => $2) where id = $1 returning last_used_at
			`, id, row.ago.Seconds()).Scan(&dated); err != nil {
				t.Fatalf("date the token's use %s back: %v", row.ago, err)
			}
			process.counter.take(t)
			for read, want := range row.writes {
				for range 3 {
					if response := process.serve(bearer(secret)); response.Code != http.StatusOK {
						t.Fatalf("read %d: status=%d body=%s, want 200", read+1, response.Code, response.Body.String())
					}
				}
				got := process.counter.take(t)
				if got.statements["the personal token's lookup"] != 1 || got.use != want {
					t.Errorf("read %d of the token, three requests inside one entry: ran %s, want the lookup once and the use written %d times", read+1, got, want)
				}
				process.clock.Advance(identity.IdentityCacheTTL)
			}
			var lastUsed time.Time
			if err := process.raw.Pool.QueryRow(t.Context(), `select last_used_at from agent_tokens where id = $1`, id).Scan(&lastUsed); err != nil {
				t.Fatalf("read the token's last use: %v", err)
			}
			if written := lastUsed.After(dated); written != (row.writes[0] == 1) {
				t.Errorf("the token's last use moved from %s to %s, want it moved %t", dated.Format(time.RFC3339Nano), lastUsed.Format(time.RFC3339Nano), row.writes[0] == 1)
			}
		})
	}
}

// revocationProcess is a whole Dispatch process, the router main serves (routes.BuildAppContext,
// routes.New), signing in the people of example.com through a fake issuer in Google's place, with
// one identity cache that its cookie identity, its membership, its API and its sign-in routes
// share, on a clock that stands still: every entry stands for the whole row, so only a drop ends
// one. membership is the cookie identity's, whose sign-in rule a row may wrap before its first
// request.
type revocationProcess struct {
	*cacheProcess
	issuer     *oidctest.Issuer
	membership *identity.Membership
}

// revokedPerson is the person every row of the state table signs in.
const revokedPerson = "a.person@example.com"

func newRevocationProcess(t *testing.T) *revocationProcess {
	t.Helper()
	process, recorded := newCacheStores(t, false, storetest.Open(t))
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "client-secret", "http://dispatch.test/auth/callback")
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "client-secret", "example.com", oidc.WithWaitArm(testwait.BoundArm(t)))
	rule := identity.DomainRule{Domain: "example.com"}
	membership := &identity.Membership{
		People: process.people, Sessions: process.sessions, SignIn: flow, Rule: rule, Cache: process.cache,
		Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	}
	person := identity.CookieIdentity{SigningKey: cacheSigningKey, Sessions: process.sessions, Cache: process.cache, Membership: membership}
	broker := events.NewBroker()
	appCtx, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: cacheSigningKey, People: process.people, Sessions: process.sessions, Identity: person, IdentityCache: process.cache,
		SignIn: flow, SignInRule: rule, Store: recorded, Docs: documentsFor(t, recorded, broker, person), Events: broker,
		InsecureCookie: true, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx)
	testcleanup.Add(t, background.Wait)
	process.handler = handler
	return &revocationProcess{cacheProcess: process, issuer: issuer, membership: membership}
}

// signIn signs revokedPerson in on the process with the Google account subject, as a browser
// does: GET /auth/start, the issuer's sign-in, and the callback, whose session cookie it answers.
func (p *revocationProcess) signIn(t *testing.T, subject string) *http.Cookie {
	t.Helper()
	p.issuer.SignInAs(map[string]any{"sub": subject, "email": revokedPerson, "email_verified": true, "hd": "example.com"})
	started := p.serve(httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/start", nil))
	if started.Code != http.StatusFound {
		t.Fatalf("GET /auth/start: status=%d body=%s, want a redirect to the issuer", started.Code, started.Body.String())
	}
	code, state := p.issuer.Authorize(t, started.Header().Get("Location"))
	callback := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
	for _, cookie := range started.Result().Cookies() {
		callback.AddCookie(cookie)
	}
	signedIn := p.serve(callback)
	for _, cookie := range signedIn.Result().Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatalf("the sign-in callback set no session cookie: status=%d body=%s", signedIn.Code, signedIn.Body.String())
	return nil
}

// write is a write of the person at a browser holding cookie: same-origin, as the page sends it.
func write(cookie *http.Cookie, method, target string, body any) *http.Request {
	var payload string
	if body != nil {
		encoded, _ := json.Marshal(body)
		payload = string(encoded)
	}
	request := httptest.NewRequest(method, "http://dispatch.test"+target, strings.NewReader(payload))
	request.Header.Set("Origin", "http://dispatch.test")
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(cookie)
	return request
}

// keptOnce requires that request resolves on the process, and that a second one runs no identity
// statement: the process holds an entry for the credential, which only a drop can end before the
// row's next request, since the cache's clock stands still.
func (p *revocationProcess) keptOnce(t *testing.T, request func() *http.Request) {
	t.Helper()
	if response := p.serve(request()); response.Code != http.StatusOK {
		t.Fatalf("the credential before its end: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	p.counter.take(t)
	if response := p.serve(request()); response.Code != http.StatusOK {
		t.Fatalf("the credential's second request before its end: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if got := p.counter.take(t); got.total() != 0 {
		t.Fatalf("the credential's second request ran %s, want none: the process keeps no entry for it, so the row proves no drop", got)
	}
}

// refused requires that response is a 401 with code.
func refused(t *testing.T, what string, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusUnauthorized || refusal.Code != code {
		t.Errorf("%s: status=%d body=%s, want 401 %s", what, response.Code, response.Body.String(), code)
	}
}

// The process that writes a revocation drops its own kept answer for that credential at once. This
// is the state table of the drops: one row for each writer that ends a credential on the
// census (credentialWriters in internal/dispatch/identity, endsACredential), run on one process
// through the routes a person and the sign-in issuer reach. In each row the credential resolves,
// and a second request runs no identity statement, so the process holds an entry for it on a
// clock that never moves; the writer then runs on the same process; and the next request on the
// credential is refused, or acts under the scopes the write left, which only the writer's drop of
// that entry allows.
//
//   - A sign-out (POST /auth/logout: PgSessionStore.RevokeSessions, PgPeopleStore.End).
//   - A sign-in that Membership ends (DomainRule.End: PgPeopleStore.EndSubject). Another process
//     signed the person out and in again, and their new sign-in's confirmation has lapsed; the new
//     cookie, of a newer generation than the old cookie's entry, reads through, and the issuer
//     refuses its refresh, which ends the sign-in. The old cookie is then refused here, where its
//     entry would otherwise have served it.
//   - A sign-in under another Google account (GET /auth/callback: PgPeopleStore.signIn),
//     which ends every session of the address.
//   - A retirement of a refresh token an earlier release stored in plain text
//     (PgPeopleStore.RetirePlainRefreshTokens: PgPeopleStore.retire), as the leased boot repair
//     runs it on a process that serves, beside a confirmation of that release within the hour.
//   - The same retirement while a refresh of the cookie's lapsed confirmation is held after its
//     write (SignInRule.WriteConfirm) and before it returns. This row keeps no entry: the request
//     after the retirement reads through, finds the refresh token gone, and is refused, rather
//     than joining the held refresh and taking the answer from before the retirement
//     (Membership.Confirm). The row lets the refresh return once that request is answered or
//     waits on it (waitsOnARefresh).
//   - A revoke of a personal token that writes, and of a read-only one (DELETE
//     /api/v1/me/agent-tokens/{id}: revokeAgentTokenOf), each then 401 TOKEN_REVOKED. The path
//     spells the id in upper case, which the route and Postgres read as the token's id, and the
//     drop still finds the entry the lower-case id::text keyed.
//   - A change of a token's scopes (PATCH /api/v1/me/agent-tokens/{id}: updateAgentTokenScopesFrom)
//     from person and approve to person alone, which the next request acts under.
func TestARevocationOnTheSameProcessIsRefusedAtTheNextRequest(t *testing.T) {
	t.Parallel()
	asPerson := func(cookie *http.Cookie) func(*http.Request) *http.Request {
		return func(request *http.Request) *http.Request {
			request.Header.Set("Origin", "http://dispatch.test")
			request.AddCookie(cookie)
			return request
		}
	}
	tokenRevoke := func(scopes []string) func(t *testing.T, p *revocationProcess) {
		return func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			id, secret := p.mintToken(t, asPerson(cookie), "the revoked token", scopes)
			p.keptOnce(t, func() *http.Request { return bearer(secret) })
			if response := p.serve(write(cookie, http.MethodDelete, "/api/v1/me/agent-tokens/"+strings.ToUpper(id), nil)); response.Code != http.StatusNoContent {
				t.Fatalf("revoke the token: status=%d body=%s, want 204", response.Code, response.Body.String())
			}
			refused(t, "the token's next request after its revoke", p.serve(bearer(secret)), "TOKEN_REVOKED")
		}
	}
	// heldRefresh holds a cookie's refresh once it has written the person's confirmation, retires
	// the refresh token while it is held, and sends a second request: the one that began after the
	// retirement is refused, and the held one, whose refresh confirmed the person first, is answered.
	// Both requests read path, which reads the person and then the person's viewer (requestViewerOf).
	heldRefresh := func(path string) func(t *testing.T, p *revocationProcess) {
		request := func(cookie *http.Cookie) *http.Request {
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil)
			request.AddCookie(cookie)
			return request
		}
		return func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			if _, err := p.raw.Pool.Exec(t.Context(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, revokedPerson); err != nil {
				t.Fatalf("date the confirmation two hours back: %v", err)
			}
			held := &heldConfirmation{SignInRule: p.membership.Rule, wrote: make(chan struct{}), letGo: make(chan struct{})}
			p.membership.Rule = held
			release := sync.OnceFunc(func() { close(held.letGo) })
			testcleanup.Add(t, release)
			confirmed := make(chan *httptest.ResponseRecorder, 1)
			go func() { confirmed <- p.serve(request(cookie)) }()
			testwait.Receive(t, "the cookie's request to write its refresh's confirmation", held.wrote)
			p.retireAnEarlierReleasesToken(t)
			ids, answered := make(chan uint64, 1), make(chan *httptest.ResponseRecorder, 1)
			go func() {
				ids <- goroutinetest.ID()
				answered <- p.serve(request(cookie))
			}()
			after := testwait.Receive(t, "the request after the retirement to start", ids)
			testwait.Until(t, "the request after the retirement to be answered or to wait on the held refresh", func() (bool, bool) {
				settled := len(answered) > 0 || waitsOnARefresh(after)
				return settled, settled
			})
			release()
			refused(t, "the cookie's request that began after the retirement", testwait.Receive(t, "the request after the retirement to be answered", answered), "NO_IDENTITY")
			if response := testwait.Receive(t, "the held request to be answered", confirmed); response.Code != http.StatusOK {
				t.Errorf("the request whose refresh was held: status=%d body=%s, want 200: its refresh confirmed the person before the retirement", response.Code, response.Body.String())
			}
		}
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T, p *revocationProcess)
	}{
		{"a sign-out", func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(cookie) })
			if response := p.serve(write(cookie, http.MethodPost, "/auth/logout", nil)); response.Code != http.StatusOK {
				t.Fatalf("sign out: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			refused(t, "the cookie's next request after the sign-out", p.serve(withCookie(cookie)), "NO_IDENTITY")
		}},
		{"a sign-in that Membership ends", func(t *testing.T, p *revocationProcess) {
			old := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(old) })
			// Another process's sign-out and sign-in, as they leave the database: the session
			// generation one past the old cookie's, and a cookie of it. The new sign-in's
			// confirmation has lapsed since, and the issuer refuses its refresh.
			sessions := peoplestore.NewPgSessionStore(p.raw.Pool)
			if err := sessions.RevokeSessions(t.Context(), revokedPerson); err != nil {
				t.Fatalf("sign out on another process: %v", err)
			}
			generation, _, err := sessions.CurrentSessionGeneration(t.Context(), revokedPerson)
			if err != nil {
				t.Fatalf("read the session generation: %v", err)
			}
			newer, err := http.ParseSetCookie(auth.IssueSessionCookie(revokedPerson, generation, cacheSigningKey, false))
			if err != nil {
				t.Fatalf("parse the newer cookie: %v", err)
			}
			if _, err := p.raw.Pool.Exec(t.Context(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, revokedPerson); err != nil {
				t.Fatalf("date the confirmation two hours back: %v", err)
			}
			p.issuer.RevokeGrants()
			refused(t, "the newer cookie, whose refresh the issuer refuses", p.serve(withCookie(newer)), "NO_IDENTITY")
			if ended, _, err := sessions.CurrentSessionGeneration(t.Context(), revokedPerson); err != nil || ended != generation+1 {
				t.Fatalf("the session generation after Membership's end = %d (%v), want %d: Membership ended no sign-in", ended, err, generation+1)
			}
			refused(t, "the old cookie's next request after Membership's end", p.serve(withCookie(old)), "NO_IDENTITY")
		}},
		{"a sign-in under another Google account", func(t *testing.T, p *revocationProcess) {
			old := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(old) })
			taken := p.signIn(t, "google-subject-b")
			refused(t, "the first account's cookie after another account signed in to the address", p.serve(withCookie(old)), "NO_IDENTITY")
			if response := p.serve(withCookie(taken)); response.Code != http.StatusOK {
				t.Errorf("the second account's own cookie: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
		}},
		{"a retirement of a refresh token stored in plain text", func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			p.keptOnce(t, func() *http.Request { return withCookie(cookie) })
			p.retireAnEarlierReleasesToken(t)
			refused(t, "the cookie's next request after the retirement", p.serve(withCookie(cookie)), "NO_IDENTITY")
		}},
		{"a retirement while a refresh of the cookie's confirmation is held", heldRefresh("/api/v1/whoami")},
		{"a retirement while a refresh of the cookie's confirmation is held, on GET /api/v2/me", heldRefresh("/api/v2/me")},
		{"a revoke of a personal token that writes", tokenRevoke([]string{model.ScopePerson})},
		{"a revoke of a read-only personal token", tokenRevoke([]string{model.ScopeRead, model.ScopePerson})},
		{"a change of a personal token's scopes", func(t *testing.T, p *revocationProcess) {
			cookie := p.signIn(t, "google-subject-a")
			id, secret := p.mintToken(t, asPerson(cookie), "the narrowed token", []string{model.ScopePerson, model.ScopeApprove})
			scopes := func() []string {
				t.Helper()
				response := p.serve(bearer(secret))
				if response.Code != http.StatusOK {
					t.Fatalf("whoami with the token: status=%d body=%s", response.Code, response.Body.String())
				}
				var answer struct {
					Scopes []string `json:"scopes"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatalf("read whoami's answer: %v", err)
				}
				slices.Sort(answer.Scopes)
				return answer.Scopes
			}
			if before := scopes(); !slices.Equal(before, []string{model.ScopeApprove, model.ScopePerson}) {
				t.Fatalf("the token acts under %q before the change, want approve and person", before)
			}
			p.keptOnce(t, func() *http.Request { return bearer(secret) })
			if response := p.serve(write(cookie, http.MethodPatch, "/api/v1/me/agent-tokens/"+id, map[string]any{"scopes": []string{model.ScopePerson}})); response.Code != http.StatusOK {
				t.Fatalf("change the token's scopes: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			if after := scopes(); !slices.Equal(after, []string{model.ScopePerson}) {
				t.Errorf("the token's next request after its scopes changed acts under %q, want person alone", after)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newRevocationProcess(t))
		})
	}
}

// retireAnEarlierReleasesToken writes what an earlier release's confirmation of revokedPerson
// leaves in the row during a roll, the refresh token in plain text beside the confirmation, and
// retires it on the process (PgPeopleStore.RetirePlainRefreshTokens), which drops the person's
// entries from its cache.
func (p *revocationProcess) retireAnEarlierReleasesToken(t *testing.T) {
	t.Helper()
	if _, err := p.raw.Pool.Exec(t.Context(), `update people set refresh_token = $2, confirmed_at = now() where email = $1`, revokedPerson, "an earlier release's token"); err != nil {
		t.Fatalf("store the refresh token in plain text: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(p.raw.Pool, cacheSigningKey, revokesEveryToken{})
	if retired, failed, err := people.RetirePlainRefreshTokens(t.Context(), p.cache.ForgetLogin); err != nil || retired != 1 || failed != 0 {
		t.Fatalf("RetirePlainRefreshTokens = %d retired, %d failed, %v; want 1, 0", retired, failed, err)
	}
}

// revokesEveryToken is a sign-in pool that revokes every refresh token it is sent, for the
// retirement rows, whose process signs in through an issuer that serves no revocation.
type revokesEveryToken struct{}

func (revokesEveryToken) Revoke(context.Context, string) error { return nil }

// heldConfirmation is a sign-in rule whose first confirmation holds the refresh that writes it:
// once the write has returned it closes wrote, and the refresh returns only once letGo closes.
type heldConfirmation struct {
	identity.SignInRule
	once         sync.Once
	wrote, letGo chan struct{}
}

func (r *heldConfirmation) WriteConfirm(ctx context.Context, people auth.PeopleStore, email, subject, refreshToken string) error {
	err := r.SignInRule.WriteConfirm(ctx, people, email, subject, refreshToken)
	r.once.Do(func() {
		close(r.wrote)
		<-r.letGo
	})
	return err
}

// refreshWait is a run of frames in the trace of a goroutine that waits on a refresh another
// request started, each frame's function as the trace names it: Membership.Confirm joined to the
// person's refresh in flight, in singleflight's Do, waiting on the WaitGroup that the refresh's
// return releases. The goroutine that runs the refresh calls Confirm from Do too, but runs the
// refresh from it rather than waiting.
var refreshWait = []string{
	"sync.(*WaitGroup).Wait",
	"golang.org/x/sync/singleflight.(*Group).Do",
	"github.com/sjawhar/envoy/internal/dispatch/identity.(*Membership).Confirm",
}

// waitsOnARefresh reports whether a goroutine that the goroutine whose id is parent started waits
// on a refresh another request started (refreshWait), read from one dump of every goroutine. A
// cookie is read on a goroutine the cache starts for the request (Cache.join), so parent is the
// request's own, and another test's request waiting the same way is never taken for this one. No
// state the row can read shows that wait: the request's last statement before it is its read of
// the membership, which comes before the join.
func waitsOnARefresh(parent uint64) bool {
	createdIn := fmt.Sprintf(" in goroutine %d\n", parent)
	for _, trace := range goroutinetest.Traces() {
		var functions []string
		started := false
		for line := range strings.Lines(trace) {
			if strings.HasPrefix(line, "created by ") {
				started = strings.HasSuffix(line, createdIn)
			} else if open := strings.LastIndex(line, "("); open > 0 && !strings.HasPrefix(line, "\t") {
				functions = append(functions, line[:open])
			}
		}
		for i := 0; started && i+len(refreshWait) <= len(functions); i++ {
			if slices.Equal(functions[i:i+len(refreshWait)], refreshWait) {
				return true
			}
		}
	}
	return false
}
