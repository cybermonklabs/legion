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

// Header identity can serve the same map, so a successful response alone does not prove that
// the request exercised production's live cookie admission: each fresh cookie read sends exactly
// one authentication statement, the read of its session with its person's membership.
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
	if got := refused.request.of(cookieMapSessionMembership).statements; got != 1 || refused.refreshes != 0 {
		t.Fatalf("the refused read ran %d %ss and %d refreshes at the sign-in issuer, want 1 and 0 (it ran %s)", got, cookieMapSessionMembership, refused.refreshes, refused.request)
	}
	if _, err := replica.Login(asked); !errors.Is(err, identity.ErrNoIdentity) {
		t.Fatalf("the second replica reads the cookie of the sign-in it ended with %v, want %v", err, identity.ErrNoIdentity)
	}
}

// One operation is a burst of ten readers, split between the page graph's two documents.
// The untimed burst opens connections and prepares statements before attribution begins.
// Run with -benchtime=100x -count=3; reported timings are per request, not per burst.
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

const cookieMapReaders = 10

const (
	cookieMapClientID = "dispatch-client"
	cookieMapSecret   = "dispatch-secret"
	cookieMapRedirect = "https://dispatch.example/auth/callback"
	cookieMapPerson   = "alice@d.example"
)

const cookieMapPageSecond = "# Review notes\n\nThe second document keeps its own ledger.\n\n:::ask{#n1 urgency=\"med\" multiple=\"false\"}\nWhich way does n1 settle?\n\n- Yes\n- No\n:::\n"

// The loadtest package is a command and cannot be imported here. Keep the document shape of
// loadtest/testdata/map-page-seed.json so the benchmark exercises the captured page's map.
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

func cookieMapTarget(document string) string {
	return "/api/v1/references/questions?kind=artifact&id=" + url.QueryEscape(document)
}

type cookieMapRig struct {
	database   *store.Store
	issuer     *oidctest.Issuer
	cookie     *http.Cookie
	issueKey   string
	documents  []cookieMapDocument
	production *cookieMapServer
}

type cookieMapDocument struct {
	name string
	id   string
	want questionMapAnswer
}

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

// Replicas need independent OIDC clients rather than shared refresh state.
func (rig *cookieMapRig) codeFlow(tb testing.TB) *oidc.CodeFlow {
	return oidc.NewCodeFlow(rig.issuer.URL(), cookieMapClientID, cookieMapSecret, "", oidc.WithWaitArm(testwait.BoundArm(tb)))
}

func cookieMapIdentity(tb testing.TB, pool *store.Pool, flow identity.Refresher) identity.CookieIdentity {
	people, sessions := store.NewPgPeopleStore(pool, testSigningKey, nil), store.NewPgSessionStore(pool)
	return identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Reader: people, Membership: &identity.Membership{
		People: people, Sessions: sessions, SignIn: flow,
		Rule: identity.GroupRule{Group: "dispatch-members"}, Clock: clocktest.TimeoutsAtGiveUp(tb, clock.Real()),
	}}
}

// Seed writes bypass request tracing so they cannot enter the measured read samples.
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

type cookieMapServer struct {
	handler http.Handler
	url     string
	client  *http.Client
	mu      sync.Mutex
	served  []*cookieMapRequest
}

// Identity and route reads must share the traced pool; otherwise attribution misses admission.
func (rig *cookieMapRig) serve(tb testing.TB, identityOn func(*store.Pool) identity.Identity) *cookieMapServer {
	tb.Helper()
	tracer := &cookieMapTracer{holds: map[*pgx.Conn]*cookieMapHold{}}
	traced := storetest.Reopened(tb, rig.database, func(config *pgxpool.Config) {
		// Preserve production's request accounting and argument-release tracers.
		config.ConnConfig.Tracer = multitracer.New(tracer, config.ConnConfig.Tracer)
	})
	handler, _, _ := newTestServer(tb, testServerOptions{store: traced, identity: identityOn(traced.Pool)})
	served := &cookieMapServer{handler: handler}
	server := httptest.NewServer(served.marking(handler))
	testcleanup.Add(tb, server.Close)
	// Other tests close idle connections on http.DefaultTransport.
	transport := &http.Transport{MaxIdleConnsPerHost: cookieMapReaders}
	testcleanup.Add(tb, transport.CloseIdleConnections)
	served.url, served.client = server.URL, &http.Client{Transport: transport}
	return served
}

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

// The client can receive its body before ServeHTTP returns and finalizes the trace.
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

type cookieMapRead struct {
	status    int
	body      []byte
	request   *cookieMapRequest
	refreshes int
}

// The header-identity control intentionally receives both the header and the cookie.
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

func productionCookieAdmission(request *cookieMapRequest, refreshes int) error {
	var differs []string
	for _, read := range []struct {
		op   cookieMapOp
		want int
	}{{cookieMapSessionMembership, 1}, {cookieMapGeneration, 0}, {cookieMapMembership, 0}, {cookieMapRecord, 0}} {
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
	sessionMembership, generation, membership, route := spent[cookieMapSessionMembership], spent[cookieMapGeneration], spent[cookieMapMembership], spent[cookieMapRoute]
	b.ReportMetric(float64(sessionMembership.trips())/count, "auth_trips/req")
	b.ReportMetric(float64(generation.trips())/count, "gen_trips/req")
	b.ReportMetric(float64(membership.trips())/count, "member_trips/req")
	b.ReportMetric(sessionMembership.meanHoldMicros(), "auth_hold_us")
	b.ReportMetric(generation.meanHoldMicros(), "gen_hold_us")
	b.ReportMetric(membership.meanHoldMicros(), "member_hold_us")
	b.ReportMetric(float64(route.statements)/count, "map_stmts/req")
	b.ReportMetric(micros(route.elapsed)/count, "map_stmt_us/req")
	b.ReportMetric(micros(route.held)/count, "map_hold_us/req")
	b.ReportMetric(100*float64(sessionMembership.held+generation.held+membership.held)/float64(handling), "ident_hold_pct_of_srv")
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

func cookieMapPercentileMillis(sorted []time.Duration, q float64) float64 {
	rank := max(int(math.Ceil(q*float64(len(sorted)))), 1)
	return float64(sorted[rank-1]) / float64(time.Millisecond)
}

func micros(d time.Duration) float64 { return float64(d) / float64(time.Microsecond) }

// Classify SQL without retaining arguments, which could contain credentials.
type cookieMapOp int

const (
	cookieMapSessionMembership cookieMapOp = iota
	cookieMapGeneration
	cookieMapMembership
	cookieMapRecord
	cookieMapRoute
	cookieMapOps
)

func (op cookieMapOp) String() string {
	return [...]string{"session-and-membership read", "session-generation read", "membership read", "people Record insert", "route statement"}[op]
}

func cookieMapOpOf(sql string) cookieMapOp {
	switch {
	case strings.Contains(sql, "from user_sessions s left join people p"):
		return cookieMapSessionMembership
	case strings.Contains(sql, "select generation from user_sessions where login"):
		return cookieMapGeneration
	case strings.Contains(sql, "now() - confirmed_at") && strings.Contains(sql, "from people where email"):
		return cookieMapMembership
	case strings.Contains(sql, "insert into people (email) values"):
		return cookieMapRecord
	}
	return cookieMapRoute
}

// A wire prepare adds a round trip before execution; connection hold time includes both.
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

// Tracer callbacks can run on different goroutines while sharing a request's counters.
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

// pgx release callbacks carry no request context, so retain checkout ownership until release.
// A checkout spanning different operations is attributed to the route.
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

// Prepare callbacks also fire for cached statements that sent nothing to Postgres.
func (c *cookieMapTracer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	request := cookieMapRequestOf(ctx)
	op, preparing := ctx.Value(cookieMapPrepareKey{}).(cookieMapOp)
	if request == nil || !preparing || data.AlreadyPrepared {
		return
	}
	request.add(op, cookieMapTrips{prepares: 1})
}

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
