package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person signed in through the sign-in issuer reads a document's question map with the session
// cookie the sign-in callback gives them: the session row holds the cookie's generation and the
// people row a confirmation the store measures fresh. The server is the API Register mounts with
// production's cookie identity (identity.CookieIdentity with an identity.Membership over
// store.PgSessionStore and store.PgPeopleStore), and the read goes through an HTTP test server. It
// answers the map of each of the page graph's two documents, and on the request's own context it
// runs the session-generation read and the membership read once each, inserts no people row and
// asks the issuer for no refresh (productionCookieAdmission). A server that swaps the cookie path
// for the header identity, or drops the Membership, serves the same map, and the check refuses
// each. A second replica, with its own pool, stores, code flow and Membership over the same
// database, ends the sign-in as Membership ends one the issuer refuses (SignInRule.End), and the
// next request with the same cookie is refused 401 NO_IDENTITY: the generation is read live on each
// request, and no clock moves before the refusal.
func TestPageScenarioUsesProductionCookieMembership(t *testing.T) {
	t.Parallel()
	rig := newCookieMapRig(t, documentSocketSigningKey(t))
	for _, document := range rig.documents {
		read := rig.production.read(t, rig, document.id, false)
		read.requireMap(t, document)
		if err := productionCookieAdmission(read.request, read.refreshes); err != nil {
			t.Fatalf("the cookie read of %s's question map was not admitted as production admits a signed-in person: %v (it ran %s)", document.name, err, read.request)
		}
		t.Logf("the cookie read of %s's question map ran %s", document.name, read.request)
	}

	spec := rig.documents[0]
	for _, substitute := range []struct {
		name       string
		identityOn func(*store.Pool) identity.Identity
		header     bool
	}{
		{"a header identity", func(pool *store.Pool) identity.Identity {
			return identity.HeaderIdentity{People: store.NewPgPeopleStore(pool, testSigningKey, nil)}
		}, true},
		{"a cookie identity with no Membership", func(pool *store.Pool) identity.Identity {
			return identity.CookieIdentity{SigningKey: testSigningKey, Sessions: store.NewPgSessionStore(pool)}
		}, false},
	} {
		t.Run(substitute.name, func(t *testing.T) {
			read := rig.serve(t, substitute.identityOn).read(t, rig, spec.id, substitute.header)
			read.requireMap(t, spec)
			err := productionCookieAdmission(read.request, read.refreshes)
			if err == nil {
				t.Fatalf("the check admitted a read served by %s as production's cookie admission (it ran %s)", substitute.name, read.request)
			}
			t.Logf("the check refuses the read served by %s: %v", substitute.name, err)
		})
	}

	replica := cookieMapIdentity(t, storetest.Reopened(t, rig.database, func(*pgxpool.Config) {}).Pool, rig.codeFlow(t))
	asked := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, cookieMapTarget(spec.id), nil)
	asked.AddCookie(rig.cookie)
	if login, err := replica.Login(asked); err != nil || login != cookieMapPerson {
		t.Fatalf("the second replica reads the cookie as %q, %v; want %s", login, err, cookieMapPerson)
	}
	ending := replica.Membership
	if err := ending.Rule.End(testwait.Context(t), ending.People, ending.Sessions, cookieMapPerson, "", "the second replica ends the sign-in"); !errors.Is(err, identity.ErrNoIdentity) {
		t.Fatalf("the second replica's end of the sign-in answered %v, want %v", err, identity.ErrNoIdentity)
	}
	refused := rig.production.read(t, rig, spec.id, false)
	var refusal refusedAnswer
	if err := json.Unmarshal(refused.body, &refusal); err != nil || refused.status != http.StatusUnauthorized || refusal.Code != "NO_IDENTITY" {
		t.Fatalf("the cookie's read after the second replica ended its sign-in: status=%d body=%s, want 401 NO_IDENTITY", refused.status, refused.body)
	}
	if got := refused.request.of(cookieMapGeneration).statements; got != 1 || refused.refreshes != 0 {
		t.Fatalf("the refused read ran %d %ss and %d refreshes at the sign-in issuer, want 1 and 0 (it ran %s)", got, cookieMapGeneration, refused.refreshes, refused.request)
	}
	if _, err := replica.Login(asked); !errors.Is(err, identity.ErrNoIdentity) {
		t.Fatalf("the second replica reads the cookie of the sign-in it ended with %v, want %v", err, identity.ErrNoIdentity)
	}
}

// BenchmarkCookieQuestionMapBurst measures what the cookie's two identity reads cost a question-map
// read when ten readers read at once. It reads the page graph's two documents
// (loadtest/testdata/map-page-seed.json's A_spec and A_second) through an HTTP test server in front
// of the API with production's cookie identity, as TestPageScenarioUsesProductionCookieMembership's
// person, against DISPATCH_TEST_DATABASE_URL. One op is one burst: cookieMapReaders reads sent at
// once, half of them to each document, and waited for together. One burst before the timed loop,
// left out of every figure, opens the pool's connections and prepares their statements. Every read
// must answer the map the first read of its document answered and pass productionCookieAdmission.
// Beside ns/op it reports, per request, the session-generation read's and the membership read's
// round trips (statements and the prepares pgx sent before them), the mean time a pooled connection
// was held for each of the two reads, from its acquire to its release, the route's own statements,
// their time and the time connections were held for them, and the share of the handler's time
// spent holding connections for the two reads; and over the run, the route's p50, p95 and p99 as
// the client saw them (p*_ms) and as the handler took them (srv_p*_ms). Run it with
// -benchtime=100x -count=3.
func BenchmarkCookieQuestionMapBurst(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))
	rig := newCookieMapRig(b, oidctest.NewKey(b, "signing-key"))
	served := rig.production
	want := map[string][]byte{}
	for _, document := range rig.documents {
		read := served.read(b, rig, document.id, false)
		read.requireMap(b, document)
		want[document.id] = read.body
	}
	ctx := testwait.Context(b)
	if _, err := served.burst(ctx, rig, want); err != nil {
		b.Fatalf("the burst before the count: %v", err)
	}
	served.take(b, cookieMapReaders)

	refreshes := rig.issuer.Refreshes()
	var latencies []time.Duration
	for b.Loop() {
		burst, err := served.burst(ctx, rig, want)
		if err != nil {
			b.Fatalf("burst %d: %v", len(latencies)/cookieMapReaders, err)
		}
		latencies = append(latencies, burst...)
	}
	requests := served.take(b, len(latencies))
	if refreshed := rig.issuer.Refreshes() - refreshes; refreshed != 0 {
		b.Fatalf("the sign-in issuer answered %d refreshes during the bursts, want none", refreshed)
	}
	for _, request := range requests {
		if err := productionCookieAdmission(request, 0); err != nil {
			b.Fatalf("a read of the bursts was not admitted as production admits a signed-in person: %v (it ran %s)", err, request)
		}
	}
	reportCookieMapBurst(b, requests, latencies)
}

// cookieMapReaders is how many readers BenchmarkCookieQuestionMapBurst runs at once: the page
// scenario's ten clients.
const cookieMapReaders = 10

// The sign-in issuer's client and the person it signs in, as newDocumentSocketRig's pool does.
const (
	cookieMapClientID = "dispatch-client"
	cookieMapSecret   = "dispatch-secret"
	cookieMapRedirect = "https://dispatch.example/auth/callback"
	cookieMapPerson   = "alice@d.example"
)

// cookieMapPageSecond is the page graph's second document, A_second (review-notes.md), as
// loadtest/testdata/map-page-seed.json holds it.
const cookieMapPageSecond = "# Review notes\n\nThe second document keeps its own ledger.\n\n:::ask{#n1 urgency=\"med\" multiple=\"false\"}\nWhich way does n1 settle?\n\n- Yes\n- No\n:::\n"

// cookieMapPageSpec is the page graph's spec, A_spec, as loadtest/testdata/map-page-seed.json holds
// it: the 4,096-byte spec of three question blocks that packages/dispatch/e2e/question-map-fixture.ts
// writes (specOf). The seed lives in another package's testdata, which this package's test target
// does not carry, so the spec is built here as specOf builds it.
func cookieMapPageSpec() string {
	const size = 4_096
	head := "# Issue A\n\n"
	blocks := make([]string, 0, 3)
	for _, id := range []string{"q1", "q2", "q3"} {
		blocks = append(blocks, ":::ask{#"+id+` urgency="med" multiple="false"}`+"\nWhich way does "+id+" settle?\n\n- Yes\n- No\n:::\n")
	}
	tail := strings.Join(blocks, "\n")
	room := size - len(head) - len(tail) - 2
	filler := strings.TrimRight(strings.Repeat("the ledger and the mirror each keep a clock of their own, and a reader compares the two. ", 3), " ")
	var paragraphs strings.Builder
	for n := 1; paragraphs.Len() < room; n++ {
		fmt.Fprintf(&paragraphs, "Paragraph %d: %s\n\n", n, filler)
	}
	prose := strings.TrimRightFunc(paragraphs.String()[:room], unicode.IsSpace)
	prose += strings.Repeat(".", room-len(prose))
	return head + prose + "\n\n" + tail
}

// cookieMapTarget is the question-map read of document.
func cookieMapTarget(document string) string {
	return "/api/v1/references/questions?kind=artifact&id=" + url.QueryEscape(document)
}

// cookieMapRig is a person signed in through a sign-in issuer as the sign-in callback signs one in
// (a refresh token sealed in their people row, confirmed at the database's now(), and a session
// row whose generation their cookie carries), with the page graph's two documents settled on its
// database, and the server production builds for that person (production).
type cookieMapRig struct {
	database   *store.Store
	issuer     *oidctest.Issuer
	cookie     *http.Cookie
	issueKey   string
	documents  []cookieMapDocument
	production *cookieMapServer
}

// cookieMapDocument is one of the page graph's documents and the question map its read answers.
type cookieMapDocument struct {
	name string
	id   string
	want questionMapAnswer
}

// newCookieMapRig signs cookieMapPerson in through an issuer signing with signing, builds the
// production server on a database of its own, and seeds the page graph through that server.
func newCookieMapRig(tb testing.TB, signing *oidctest.Key) *cookieMapRig {
	tb.Helper()
	ctx := testwait.Context(tb)
	rig := &cookieMapRig{issuer: oidctest.New(tb)}
	rig.issuer.Publish(signing)
	rig.issuer.EnableCodeFlow(signing, cookieMapClientID, cookieMapSecret, cookieMapRedirect)
	rig.issuer.SignInAs(map[string]any{
		"sub":              "person-subject",
		"cognito:username": "ExampleIdP_" + cookieMapPerson,
		"cognito:groups":   []string{"dispatch-members"},
		"identities":       []map[string]any{{"providerName": "ExampleIdP"}},
	})
	flow := rig.codeFlow(tb)
	authURL, err := flow.AuthURL(ctx, cookieMapRedirect, "state", "nonce")
	if err != nil {
		tb.Fatalf("start the sign-in: %v", err)
	}
	code, _ := rig.issuer.Authorize(tb, authURL)
	signIn, err := flow.Exchange(ctx, cookieMapRedirect, code, "nonce")
	if err != nil {
		tb.Fatalf("exchange the sign-in code: %v", err)
	}

	rig.database = storetest.Open(tb)
	people := store.NewPgPeopleStore(rig.database.Pool, testSigningKey, nil)
	if err := people.SignIn(ctx, cookieMapPerson, signIn.RefreshToken, signIn.Claims.Name); err != nil {
		tb.Fatalf("record the sign-in: %v", err)
	}
	membership, found, err := people.Membership(ctx, cookieMapPerson)
	if err != nil || !found || !membership.Confirmed || membership.ConfirmedAge >= identity.MembershipMaxAge {
		tb.Fatalf("the stored membership after the sign-in: %+v found=%t err=%v, want a confirmation younger than %s", membership, found, err, identity.MembershipMaxAge)
	}
	generation, err := store.NewPgSessionStore(rig.database.Pool).EnsureSession(ctx, cookieMapPerson)
	if err != nil {
		tb.Fatalf("establish the session: %v", err)
	}
	if rig.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(cookieMapPerson, generation, testSigningKey, false)); err != nil {
		tb.Fatalf("parse the session cookie: %v", err)
	}
	rig.production = rig.serve(tb, func(pool *store.Pool) identity.Identity { return cookieMapIdentity(tb, pool, flow) })
	rig.seed(tb)
	return rig
}

// codeFlow is a code flow of its own at the rig's issuer, as each Dispatch process builds one.
func (rig *cookieMapRig) codeFlow(tb testing.TB) *oidc.CodeFlow {
	return oidc.NewCodeFlow(rig.issuer.URL(), cookieMapClientID, cookieMapSecret, "", oidc.WithWaitArm(testwait.BoundArm(tb)))
}

// cookieMapIdentity is the identity a Dispatch process with a sign-in pool resolves a browser with:
// the session cookie, its generation read from pool, and the person's membership confirmed by a
// Membership whose stores read pool and whose refresh goes through flow.
func cookieMapIdentity(tb testing.TB, pool *store.Pool, flow identity.Refresher) identity.CookieIdentity {
	sessions := store.NewPgSessionStore(pool)
	return identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: &identity.Membership{
		People: store.NewPgPeopleStore(pool, testSigningKey, nil), Sessions: sessions, SignIn: flow,
		Rule: identity.GroupRule{Group: "dispatch-members"}, Clock: clocktest.TimeoutsAtGiveUp(tb, clock.Real()),
	}}
}

// seed writes the page graph's issue through the production server as the person, its spec
// A_spec, and its second document A_second uploaded beside it, and waits for each document's
// question blocks to settle into asks.
func (rig *cookieMapRig) seed(tb testing.TB) {
	tb.Helper()
	handler := rig.production.handler
	signedIn := func(method, target string, body any) *httptest.ResponseRecorder {
		request := newDispatchRequest(tb, method, target, body, "")
		request.AddCookie(rig.cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if created := signedIn(http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}); created.Code != http.StatusCreated {
		tb.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	created := signedIn(http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": "Issue A", "spec": cookieMapPageSpec()})
	if created.Code != http.StatusCreated {
		tb.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](tb, created)
	rig.issueKey = issue.Key
	uploaded := sessionRequest(tb, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "review-notes.md", "content": cookieMapPageSecond,
	})
	if uploaded.Code != http.StatusCreated {
		tb.Fatalf("upload the second document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	second := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](tb, uploaded).Artifact.ID
	rig.documents = []cookieMapDocument{
		rig.settled(tb, "A_spec", issue.PrimaryArtifactID, "q1", "q2", "q3"),
		rig.settled(tb, "A_second", second, "n1"),
	}
}

// settled waits until document owes no settlement and holds an ask for each of blocks, and answers
// the map its read must then answer: each block, in order, with its ask and the ask's address.
func (rig *cookieMapRig) settled(tb testing.TB, name, document string, blocks ...string) cookieMapDocument {
	tb.Helper()
	ctx := testwait.Context(tb)
	testwait.Until(tb, fmt.Sprintf("%s (%s) to owe no settlement and hold the asks of %v", name, document, blocks), func() (string, bool) {
		var pending, asks int
		if err := rig.database.Pool.QueryRow(ctx, `
			select (select count(*) from doc_settlements_pending where artifact_id = $1::uuid),
			       (select count(*) from asks where block_artifact_id = $1::uuid)
		`, document).Scan(&pending, &asks); err != nil {
			tb.Fatalf("read the settlement of %s: %v", name, err)
		}
		return fmt.Sprintf("%d settlements pending, %d asks", pending, asks), pending == 0 && asks == len(blocks)
	})
	rows, err := rig.database.Pool.Query(ctx, `select block_id, id::text from asks where block_artifact_id = $1::uuid order by block_id`, document)
	if err != nil {
		tb.Fatalf("read the asks of %s: %v", name, err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (questionMapEntry, error) {
		var entry questionMapEntry
		err := row.Scan(&entry.BlockID, &entry.Ask)
		entry.Reference = "dispatch://" + rig.issueKey + "/ask/" + entry.Ask
		return entry, err
	})
	if err != nil {
		tb.Fatalf("read the asks of %s: %v", name, err)
	}
	got := make([]string, len(entries))
	for index, entry := range entries {
		got[index] = entry.BlockID
	}
	if !slices.Equal(got, blocks) {
		tb.Fatalf("the asks of %s are of the blocks %v, want %v", name, got, blocks)
	}
	return cookieMapDocument{name: name, id: document, want: questionMapAnswer{Document: document, Questions: entries}}
}

// cookieMapServer is a server over the rig's database whose pool traces every statement, prepare
// and pooled connection a request makes (cookieMapTracer), behind an HTTP test server that marks
// each request it serves and keeps what that request ran once it has been handled. handler is the
// server itself, which no mark reaches, for the writes that seed it.
type cookieMapServer struct {
	handler http.Handler
	url     string
	client  *http.Client
	mu      sync.Mutex
	served  []*cookieMapRequest
}

// serve builds the API server on a pool of its own over the rig's database, with the identity
// identityOn builds on that pool, so the identity's reads are traced with the route's.
func (rig *cookieMapRig) serve(tb testing.TB, identityOn func(*store.Pool) identity.Identity) *cookieMapServer {
	tb.Helper()
	tracer := &cookieMapTracer{holds: map[*pgx.Conn]*cookieMapHold{}}
	traced := storetest.Reopened(tb, rig.database, func(config *pgxpool.Config) {
		// Ahead of the store's own tracers, which every pool of a deployment carries (the access
		// line's database time and the release of large arguments), so the pool runs as one does.
		config.ConnConfig.Tracer = multitracer.New(tracer, config.ConnConfig.Tracer)
	})
	handler, _, _ := newTestServer(tb, testServerOptions{store: traced, identity: identityOn(traced.Pool)})
	served := &cookieMapServer{handler: handler}
	server := httptest.NewServer(served.marking(handler))
	testcleanup.Add(tb, server.Close)
	// The client's own transport, so another test's server Close, which closes the idle
	// connections of http.DefaultTransport, breaks none of these reads.
	transport := &http.Transport{MaxIdleConnsPerHost: cookieMapReaders}
	testcleanup.Add(tb, transport.CloseIdleConnections)
	served.url, served.client = server.URL, &http.Client{Transport: transport}
	return served
}

// marking marks each request with a cookieMapRequest of its own, which the tracer fills from every
// statement run on a context derived from the request's, and keeps it with the time the handler
// took once the handler has returned.
func (s *cookieMapServer) marking(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := &cookieMapRequest{}
		started := time.Now()
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), cookieMapRequestKey{}, request)))
		handled := time.Since(started)
		s.mu.Lock()
		defer s.mu.Unlock()
		request.handled = handled
		s.served = append(s.served, request)
	})
}

// take waits until the server has handled n requests since the last take, and answers them.
func (s *cookieMapServer) take(tb testing.TB, n int) []*cookieMapRequest {
	tb.Helper()
	taken := testwait.Until(tb, fmt.Sprintf("the test server to finish the %d requests sent to it", n), func() (int, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.served), len(s.served) >= n
	})
	if taken != n {
		tb.Fatalf("the test server handled %d requests, want the %d sent to it", taken, n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := s.served
	s.served = nil
	return requests
}

// cookieMapRead is one read of a question map through a cookieMapServer: its answer, what the
// request ran, and how many refresh grants the sign-in issuer answered while it ran.
type cookieMapRead struct {
	status    int
	body      []byte
	request   *cookieMapRequest
	refreshes int
}

// read reads document's question map with the rig's cookie, and, where header is set, with the
// person named in identity.UserHeader as well, for the header identity, which reads no cookie.
func (s *cookieMapServer) read(tb testing.TB, rig *cookieMapRig, document string, header bool) cookieMapRead {
	tb.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(tb), http.MethodGet, s.url+cookieMapTarget(document), nil)
	if err != nil {
		tb.Fatalf("build the question-map read: %v", err)
	}
	request.AddCookie(rig.cookie)
	if header {
		request.Header.Set(identity.UserHeader, cookieMapPerson)
	}
	refreshes := rig.issuer.Refreshes()
	response, err := s.client.Do(request)
	if err != nil {
		tb.Fatalf("read the question map of %s: %v", document, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		tb.Fatalf("read the question map of %s: %v", document, err)
	}
	return cookieMapRead{status: response.StatusCode, body: body, request: s.take(tb, 1)[0], refreshes: rig.issuer.Refreshes() - refreshes}
}

// requireMap fails tb unless the read answered document's map.
func (r cookieMapRead) requireMap(tb testing.TB, document cookieMapDocument) {
	tb.Helper()
	if r.status != http.StatusOK {
		tb.Fatalf("the question map of %s: status=%d body=%s, want 200", document.name, r.status, r.body)
	}
	var answer questionMapAnswer
	if err := json.Unmarshal(r.body, &answer); err != nil {
		tb.Fatalf("decode the question map of %s %q: %v", document.name, r.body, err)
	}
	if answer.Document != document.want.Document || !slices.Equal(answer.Questions, document.want.Questions) {
		tb.Fatalf("the question map of %s is %+v, want %+v", document.name, answer, document.want)
	}
}

// burst sends cookieMapReaders reads at once, reader i reading the rig's document i modulo two,
// and answers how long each took the client, from its send to the end of its body. A read that
// does not answer the map want holds for its document is an error.
func (s *cookieMapServer) burst(ctx context.Context, rig *cookieMapRig, want map[string][]byte) ([]time.Duration, error) {
	latencies := make([]time.Duration, cookieMapReaders)
	failures := make([]error, cookieMapReaders)
	var readers sync.WaitGroup
	for reader := range cookieMapReaders {
		document := rig.documents[reader%len(rig.documents)]
		readers.Go(func() {
			latencies[reader], failures[reader] = s.timedRead(ctx, rig.cookie, document.id, want[document.id])
		})
	}
	readers.Wait()
	return latencies, errors.Join(failures...)
}

func (s *cookieMapServer) timedRead(ctx context.Context, cookie *http.Cookie, document string, want []byte) (time.Duration, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+cookieMapTarget(document), nil)
	if err != nil {
		return 0, err
	}
	request.AddCookie(cookie)
	started := time.Now()
	response, err := s.client.Do(request)
	if err != nil {
		return 0, err
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	elapsed := time.Since(started)
	if err != nil {
		return elapsed, err
	}
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, want) {
		return elapsed, fmt.Errorf("the question map of %s: status=%d body=%s, want 200 with %s", document, response.StatusCode, body, want)
	}
	return elapsed, nil
}

// productionCookieAdmission is nil where request was admitted as production admits a signed-in
// person's cookie at this commit: one session-generation read (CookieIdentity.Login) and one
// membership read (Membership.Confirm, which finds the confirmation fresh), no people Record
// insert, which the header identity makes on every request and the cookie path never does, and no
// refresh at the sign-in issuer while it ran (refreshes). Otherwise it names each way the request
// differs.
func productionCookieAdmission(request *cookieMapRequest, refreshes int) error {
	var differs []string
	for _, read := range []struct {
		op   cookieMapOp
		want int
	}{{cookieMapGeneration, 1}, {cookieMapMembership, 1}, {cookieMapRecord, 0}} {
		if got := request.of(read.op).statements; got != read.want {
			differs = append(differs, fmt.Sprintf("%d %ss, want %d", got, read.op, read.want))
		}
	}
	if refreshes != 0 {
		differs = append(differs, fmt.Sprintf("%d refreshes at the sign-in issuer, want 0", refreshes))
	}
	if len(differs) == 0 {
		return nil
	}
	return errors.New(strings.Join(differs, "; "))
}

// reportCookieMapBurst reports, beside ns/op, the per-request costs of requests and the
// percentiles of the client's latencies and of the server's handling (see
// BenchmarkCookieQuestionMapBurst).
func reportCookieMapBurst(b *testing.B, requests []*cookieMapRequest, latencies []time.Duration) {
	var spent [cookieMapOps]cookieMapTrips
	handled := make([]time.Duration, len(requests))
	var handling time.Duration
	for index, request := range requests {
		for op := range cookieMapOps {
			spent[op] = spent[op].plus(request.of(op))
		}
		handled[index] = request.handled
		handling += request.handled
	}
	count := float64(len(requests))
	generation, membership, route := spent[cookieMapGeneration], spent[cookieMapMembership], spent[cookieMapRoute]
	b.ReportMetric(float64(generation.trips())/count, "gen_trips/req")
	b.ReportMetric(float64(membership.trips())/count, "member_trips/req")
	b.ReportMetric(generation.meanHoldMicros(), "gen_hold_us")
	b.ReportMetric(membership.meanHoldMicros(), "member_hold_us")
	b.ReportMetric(float64(route.statements)/count, "map_stmts/req")
	b.ReportMetric(micros(route.elapsed)/count, "map_stmt_us/req")
	b.ReportMetric(micros(route.held)/count, "map_hold_us/req")
	b.ReportMetric(100*float64(generation.held+membership.held)/float64(handling), "ident_hold_pct_of_srv")
	slices.Sort(latencies)
	slices.Sort(handled)
	for _, quantile := range []struct {
		q    float64
		name string
	}{{0.50, "p50"}, {0.95, "p95"}, {0.99, "p99"}} {
		b.ReportMetric(cookieMapPercentileMillis(latencies, quantile.q), quantile.name+"_ms")
		b.ReportMetric(cookieMapPercentileMillis(handled, quantile.q), "srv_"+quantile.name+"_ms")
	}
}

// cookieMapPercentileMillis is the nearest-rank q-quantile of sorted, in milliseconds.
func cookieMapPercentileMillis(sorted []time.Duration, q float64) float64 {
	rank := max(int(math.Ceil(q*float64(len(sorted)))), 1)
	return float64(sorted[rank-1]) / float64(time.Millisecond)
}

func micros(d time.Duration) float64 { return float64(d) / float64(time.Microsecond) }

// cookieMapOp is the operation a traced request's statement is labelled by, from its SQL alone,
// never its arguments or the rows it answers.
type cookieMapOp int

const (
	// cookieMapGeneration is store.PgSessionStore.CurrentSessionGeneration, which
	// identity.CookieIdentity.Login reads for the cookie's login.
	cookieMapGeneration cookieMapOp = iota
	// cookieMapMembership is store.PgPeopleStore.Membership, which identity.Membership.Confirm reads
	// for the cookie's person.
	cookieMapMembership
	// cookieMapRecord is store.PgPeopleStore.Record, which identity.HeaderIdentity runs for every
	// person it resolves.
	cookieMapRecord
	// cookieMapRoute is every other statement a request runs: the route's own.
	cookieMapRoute
	cookieMapOps
)

func (op cookieMapOp) String() string {
	return [...]string{"session-generation read", "membership read", "people Record insert", "route statement"}[op]
}

// cookieMapOpOf labels sql by the statement each store method sends.
func cookieMapOpOf(sql string) cookieMapOp {
	switch {
	case strings.Contains(sql, "select generation from user_sessions where login"):
		return cookieMapGeneration
	case strings.Contains(sql, "now() - confirmed_at") && strings.Contains(sql, "from people where email"):
		return cookieMapMembership
	case strings.Contains(sql, "insert into people (email) values"):
		return cookieMapRecord
	}
	return cookieMapRoute
}

// cookieMapTrips is what one operation cost a request: its statements, and the prepares pgx sent
// on the wire before them (a statement its connection's cache did not hold yet), each a round trip
// to Postgres; the statements' time from pgx's start to their end; and the pooled connections held
// for it, with the time each was held from the end of its acquire to its release.
type cookieMapTrips struct {
	statements, prepares, holds int
	elapsed, held               time.Duration
}

func (t cookieMapTrips) plus(other cookieMapTrips) cookieMapTrips {
	return cookieMapTrips{
		statements: t.statements + other.statements, prepares: t.prepares + other.prepares, holds: t.holds + other.holds,
		elapsed: t.elapsed + other.elapsed, held: t.held + other.held,
	}
}

func (t cookieMapTrips) trips() int { return t.statements + t.prepares }

func (t cookieMapTrips) meanHoldMicros() float64 {
	if t.holds == 0 {
		return 0
	}
	return micros(t.held) / float64(t.holds)
}

// cookieMapRequest is what one marked request ran on the database, by operation. The tracer adds to
// it from the goroutines that run the request's statements and release its connections.
type cookieMapRequest struct {
	mu      sync.Mutex
	spent   [cookieMapOps]cookieMapTrips
	handled time.Duration
}

type cookieMapRequestKey struct{}

func cookieMapRequestOf(ctx context.Context) *cookieMapRequest {
	request, _ := ctx.Value(cookieMapRequestKey{}).(*cookieMapRequest)
	return request
}

func (r *cookieMapRequest) add(op cookieMapOp, spent cookieMapTrips) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spent[op] = r.spent[op].plus(spent)
}

func (r *cookieMapRequest) of(op cookieMapOp) cookieMapTrips {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.spent[op]
}

// String names what the request ran, by operation, for a failure or a log line.
func (r *cookieMapRequest) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ran []string
	for op, spent := range r.spent {
		if spent != (cookieMapTrips{}) {
			ran = append(ran, fmt.Sprintf("%s: %d statements, %d prepares, %d connections held %s", cookieMapOp(op), spent.statements, spent.prepares, spent.holds, spent.held))
		}
	}
	if len(ran) == 0 {
		return "no statement"
	}
	return strings.Join(ran, "; ")
}

// cookieMapTracer is a pgx tracer of a pool's statements, batches, prepares, acquires and releases
// that adds each one a marked request makes to that request's cookieMapRequest. pgx hands a
// statement's, a prepare's and an acquire's tracer the context its caller passed, which a handler
// derives from its request's; a release comes with no context, so the tracer keeps each
// connection a marked request acquired until it is released. A connection holds the operation of
// the statements run on it, or cookieMapRoute where they differ or none ran.
type cookieMapTracer struct {
	mu    sync.Mutex
	holds map[*pgx.Conn]*cookieMapHold
}

type cookieMapHold struct {
	request  *cookieMapRequest
	op       cookieMapOp
	ran      bool
	acquired time.Time
}

// cookieMapSpan is the operation and the start of a statement or batch in flight, on the context
// pgx hands its end; cookieMapPrepare is the operation of a prepare in flight.
type (
	cookieMapSpanKey    struct{}
	cookieMapPrepareKey struct{}
	cookieMapSpan       struct {
		op      cookieMapOp
		started time.Time
	}
)

func (c *cookieMapTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (c *cookieMapTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn == nil {
		return
	}
	request := cookieMapRequestOf(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if request == nil {
		delete(c.holds, data.Conn)
		return
	}
	c.holds[data.Conn] = &cookieMapHold{request: request, acquired: time.Now()}
}

func (c *cookieMapTracer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	released := time.Now()
	c.mu.Lock()
	hold, held := c.holds[data.Conn]
	delete(c.holds, data.Conn)
	c.mu.Unlock()
	if !held {
		return
	}
	op := hold.op
	if !hold.ran {
		op = cookieMapRoute
	}
	hold.request.add(op, cookieMapTrips{holds: 1, held: released.Sub(hold.acquired)})
}

func (c *cookieMapTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return c.start(ctx, conn, cookieMapOpOf(data.SQL))
}

func (c *cookieMapTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}

// TraceBatchStart counts a batch as one round trip, of the operation its queries share.
func (c *cookieMapTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	op := cookieMapRoute
	if data.Batch != nil {
		for index, queued := range data.Batch.QueuedQueries {
			if each := cookieMapOpOf(queued.SQL); index == 0 {
				op = each
			} else if each != op {
				op = cookieMapRoute
			}
		}
	}
	return c.start(ctx, conn, op)
}

func (c *cookieMapTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *cookieMapTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

func (c *cookieMapTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if cookieMapRequestOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, cookieMapPrepareKey{}, cookieMapOpOf(data.SQL))
}

// TracePrepareEnd counts a prepare that went to Postgres: one the connection had already prepared
// sent nothing.
func (c *cookieMapTracer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	request := cookieMapRequestOf(ctx)
	op, preparing := ctx.Value(cookieMapPrepareKey{}).(cookieMapOp)
	if request == nil || !preparing || data.AlreadyPrepared {
		return
	}
	request.add(op, cookieMapTrips{prepares: 1})
}

// start notes op on the connection conn's hold, where a marked request holds it, and answers the
// context pgx hands the statement's end.
func (c *cookieMapTracer) start(ctx context.Context, conn *pgx.Conn, op cookieMapOp) context.Context {
	request := cookieMapRequestOf(ctx)
	if request == nil {
		return ctx
	}
	c.mu.Lock()
	if hold := c.holds[conn]; hold != nil && hold.request == request {
		switch {
		case !hold.ran:
			hold.op, hold.ran = op, true
		case hold.op != op:
			hold.op = cookieMapRoute
		}
	}
	c.mu.Unlock()
	return context.WithValue(ctx, cookieMapSpanKey{}, cookieMapSpan{op: op, started: time.Now()})
}

func (c *cookieMapTracer) end(ctx context.Context) {
	request := cookieMapRequestOf(ctx)
	span, started := ctx.Value(cookieMapSpanKey{}).(cookieMapSpan)
	if request == nil || !started {
		return
	}
	request.add(span.op, cookieMapTrips{statements: 1, elapsed: time.Since(span.started)})
}
