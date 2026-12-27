package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPageScenarioUsesProductionCookieMembership(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newCookieMapRig(t, documentSocketSigningKey(t), fake)
	spec := rig.captured[0]
	rig.production.cache.ForgetLogin(cookieMapPerson)
	cold := rig.production.read(t, rig, spec.target, false)
	cold.requireMap(t, spec)
	if err := cold.request.attributed(); err != nil {
		t.Fatalf("the cold cookie read was not counted whole: %v (it ran %s)", err, cold.request)
	}
	if err := productionCookieAdmission(cold.request, 1, cold.refreshes); err != nil {
		t.Fatalf("the cold cookie read: %v (it ran %s)", err, cold.request)
	}
	want := make(map[string][]byte, len(rig.captured))
	for _, captured := range rig.captured {
		warm := rig.production.read(t, rig, captured.target, false)
		warm.requireMap(t, captured)
		if err := warm.request.attributed(); err != nil {
			t.Fatalf("the warm cookie read was not counted whole: %v (it ran %s)", err, warm.request)
		}
		if err := productionCookieAdmission(warm.request, 0, warm.refreshes); err != nil {
			t.Fatalf("the warm cookie read of %s: %v (it ran %s)", captured.name, err, warm.request)
		}
		want[captured.target] = warm.body
	}

	fake.Advance(identity.IdentityCacheTTL)
	expired := rig.production.read(t, rig, spec.target, false)
	expired.requireMap(t, spec)
	if err := expired.request.attributed(); err != nil {
		t.Fatalf("the expired cookie entry was not counted whole: %v (it ran %s)", err, expired.request)
	}
	if err := productionCookieAdmission(expired.request, 1, expired.refreshes); err != nil {
		t.Fatalf("the expired cookie entry: %v (it ran %s)", err, expired.request)
	}
	rig.production.cache.ForgetLogin(cookieMapPerson)
	if err := rig.production.burst(testwait.Context(t), rig.cookie, rig.captured, want); err != nil {
		t.Fatalf("concurrent requests on the missing entry: %v", err)
	}
	shared := &cookieMapRequest{}
	for _, request := range rig.production.take(t, cookieMapReaders) {
		if err := request.attributed(); err != nil {
			t.Fatalf("a concurrent request was not counted whole: %v (it ran %s)", err, request)
		}
		for _, op := range []cookieMapOp{cookieMapGeneration, cookieMapMembership, cookieMapRecord} {
			shared.add(op, request.of(op))
		}
	}
	if err := productionCookieAdmission(shared, 1, 0); err != nil {
		t.Fatalf("the ten requests did not share one generation and membership read: %v (they ran %s)", err, shared)
	}

	for _, substitute := range []struct {
		name       string
		identityOn func(*store.Pool, *identity.Cache) identity.Identity
		header     bool
	}{
		{"a header identity", func(pool *store.Pool, cache *identity.Cache) identity.Identity {
			return identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(pool, testSigningKey, nil), Cache: cache}
		}, true},
		{"a cookie identity with no Membership", func(pool *store.Pool, cache *identity.Cache) identity.Identity {
			return identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(pool), Cache: cache}
		}, false},
	} {
		t.Run(substitute.name, func(t *testing.T) {
			read := rig.serve(t, clocktest.New(time.Now()), substitute.identityOn).read(t, rig, spec.target, substitute.header)
			read.requireMap(t, spec)
			if err := productionCookieAdmission(read.request, 1, read.refreshes); err == nil {
				t.Fatalf("the check admitted a read served by %s as production's cookie admission (it ran %s)", substitute.name, read.request)
			}
		})
	}

	var replicaIdentity identity.CookieIdentity
	replica := rig.serve(t, clocktest.New(time.Now()), func(pool *store.Pool, cache *identity.Cache) identity.Identity {
		replicaIdentity = cookieMapIdentity(t, pool, rig.codeFlow(t), cache)
		return replicaIdentity
	})
	if replica.cache == rig.production.cache {
		t.Fatal("the two processes share an identity cache")
	}
	read := replica.read(t, rig, spec.target, false)
	read.requireMap(t, spec)
	if err := read.request.attributed(); err != nil {
		t.Fatalf("the second process's cold cookie was not counted whole: %v (it ran %s)", err, read.request)
	}
	if err := productionCookieAdmission(read.request, 1, read.refreshes); err != nil {
		t.Fatalf("the second process's cold cookie: %v (it ran %s)", err, read.request)
	}
	if _, err := rig.database.Pool.Exec(testwait.Context(t), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, cookieMapPerson); err != nil {
		t.Fatalf("age the real membership confirmation: %v", err)
	}
	rig.issuer.FailToken(http.StatusBadRequest, "invalid_grant")
	if _, err := replicaIdentity.Membership.Confirm(testwait.Context(t), cookieMapPerson); !errors.Is(err, identity.ErrNoIdentity) {
		t.Fatalf("the second process's refused refresh: %v, want ErrNoIdentity", err)
	}
	requireRefused := func(read cookieMapRead) {
		t.Helper()
		var refusal refusedAnswer
		if err := json.Unmarshal(read.body, &refusal); err != nil || read.status != http.StatusUnauthorized || refusal.Code != "NO_IDENTITY" {
			t.Fatalf("the revoked cookie: status=%d body=%s, want 401 NO_IDENTITY", read.status, read.body)
		}
		if generation, membership, recorded := read.request.of(cookieMapGeneration).statements, read.request.of(cookieMapMembership).statements, read.request.of(cookieMapRecord).statements; generation != 1 || membership != 0 || recorded != 0 || read.refreshes != 0 {
			t.Fatalf("the revoked cookie ran %s and %d issuer refreshes, want one generation read alone", read.request, read.refreshes)
		}
	}
	requireRefused(replica.read(t, rig, spec.target, false))
	fake.Advance(identity.IdentityCacheTTL - time.Nanosecond)
	warm := rig.production.read(t, rig, spec.target, false)
	warm.requireMap(t, spec)
	if err := productionCookieAdmission(warm.request, 0, warm.refreshes); err != nil {
		t.Fatalf("the other process's entry before its five-second bound: %v (it ran %s)", err, warm.request)
	}
	fake.Advance(time.Nanosecond)
	requireRefused(rig.production.read(t, rig, spec.target, false))
}

const cookieMapReaders = 10

const (
	cookieMapClientID = "dispatch-client"
	cookieMapSecret   = "dispatch-secret"
	cookieMapRedirect = "https://dispatch.example/auth/callback"
	cookieMapPerson   = "alice@d.example"
)

const cookieMapPageSecond = "# Review notes\n\nThe second document keeps its own ledger.\n\n:::ask{#n1 urgency=\"med\" multiple=\"false\"}\nWhich way does n1 settle?\n\n- Yes\n- No\n:::\n"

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

type cookieMapRig struct {
	database   *store.Store
	issuer     *oidctest.Issuer
	cookie     *http.Cookie
	captured   []cookieMapSource
	production *cookieMapServer
}

type cookieMapSource struct {
	name, target string
	want         questionMapAnswer
}

func newCookieMapRig(tb testing.TB, signing *oidctest.Key, c clock.Clock) *cookieMapRig {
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
	people := peoplestore.NewPgPeopleStore(rig.database.Pool, testSigningKey, nil)
	if err := people.SignIn(ctx, cookieMapPerson, signIn.RefreshToken, signIn.Claims.Name); err != nil {
		tb.Fatalf("record the sign-in: %v", err)
	}
	membership, found, err := people.Membership(ctx, cookieMapPerson)
	if err != nil || !found || !membership.Confirmed || membership.ConfirmedAge >= identity.MembershipMaxAge {
		tb.Fatalf("the stored membership after the sign-in: %+v found=%t err=%v, want a confirmation younger than %s", membership, found, err, identity.MembershipMaxAge)
	}
	generation, err := peoplestore.NewPgSessionStore(rig.database.Pool).EnsureSession(ctx, cookieMapPerson)
	if err != nil {
		tb.Fatalf("establish the session: %v", err)
	}
	if rig.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(cookieMapPerson, generation, testSigningKey, false)); err != nil {
		tb.Fatalf("parse the session cookie: %v", err)
	}
	rig.production = rig.serve(tb, c, func(pool *store.Pool, cache *identity.Cache) identity.Identity {
		return cookieMapIdentity(tb, pool, flow, cache)
	})
	rig.seed(tb)
	return rig
}

func (rig *cookieMapRig) codeFlow(tb testing.TB) *oidc.CodeFlow {
	return oidc.NewCodeFlow(rig.issuer.URL(), cookieMapClientID, cookieMapSecret, "", oidc.WithWaitArm(testwait.BoundArm(tb)))
}

func cookieMapIdentity(tb testing.TB, pool *store.Pool, flow identity.Refresher, cache *identity.Cache) identity.CookieIdentity {
	people, sessions := peoplestore.NewPgPeopleStore(pool, testSigningKey, nil), peoplestore.NewPgSessionStore(pool)
	return identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache, Membership: &identity.Membership{
		People: people, Sessions: sessions, SignIn: flow, Cache: cache,
		Rule: identity.GroupRule{Group: "dispatch-members"}, Clock: clocktest.TimeoutsAtGiveUp(tb, clock.Real()),
	}}
}

func (rig *cookieMapRig) seed(tb testing.TB) {
	tb.Helper()
	if created := rig.signedIn(tb, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}); created.Code != http.StatusCreated {
		tb.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	key, spec := rig.issue(tb, map[string]any{"project": "CORE", "title": "Issue A", "spec": cookieMapPageSpec()})
	second := rig.upload(tb, key, "review-notes.md", cookieMapPageSecond)
	rig.captured = []cookieMapSource{
		{name: "A_spec", target: questionMapTarget("artifact", spec), want: rig.settled(tb, "A_spec", spec, "q1", "q2", "q3")},
		{name: "A_second", target: questionMapTarget("artifact", second), want: rig.settled(tb, "A_second", second, "n1")},
	}
}

func (rig *cookieMapRig) signedIn(tb testing.TB, method, target string, body any) *httptest.ResponseRecorder {
	tb.Helper()
	request := newDispatchRequest(tb, method, target, body, "")
	request.AddCookie(rig.cookie)
	response := httptest.NewRecorder()
	rig.production.handler.ServeHTTP(response, request)
	return response
}

func (rig *cookieMapRig) issue(tb testing.TB, input map[string]any) (key, spec string) {
	tb.Helper()
	created := rig.signedIn(tb, http.MethodPost, "/api/v1/issues", input)
	if created.Code != http.StatusCreated {
		tb.Fatalf("create the issue %q: status=%d body=%s", input["title"], created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](tb, created)
	return issue.Key, issue.PrimaryArtifactID
}

func (rig *cookieMapRig) upload(tb testing.TB, issueKey, name, content string) string {
	tb.Helper()
	uploaded := sessionRequest(tb, rig.production.handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": name, "content": content,
	})
	if uploaded.Code != http.StatusCreated {
		tb.Fatalf("upload %s: status=%d body=%s", name, uploaded.Code, uploaded.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](tb, uploaded).Artifact.ID
}

func (rig *cookieMapRig) settled(tb testing.TB, name, document string, blocks ...string) questionMapAnswer {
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
	rows, err := rig.database.Pool.Query(ctx, `select block_id, id::text, issue_key from asks where block_artifact_id = $1::uuid order by block_id`, document)
	if err != nil {
		tb.Fatalf("read the asks of %s: %v", name, err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (questionMapEntry, error) {
		var entry questionMapEntry
		var issue string
		err := row.Scan(&entry.BlockID, &entry.Ask, &issue)
		entry.Reference = "dispatch://" + issue + "/ask/" + entry.Ask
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
	return questionMapAnswer{Document: document, Questions: entries}
}

type cookieMapServer struct {
	handler http.Handler
	url     string
	client  *http.Client
	cache   *identity.Cache
	mu      sync.Mutex
	served  []*cookieMapRequest
}

func (rig *cookieMapRig) serve(tb testing.TB, c clock.Clock, identityOn func(*store.Pool, *identity.Cache) identity.Identity) *cookieMapServer {
	tb.Helper()
	tracer := &cookieMapTracer{holds: map[*pgx.Conn]*cookieMapHold{}}
	traced := storetest.Reopened(tb, rig.database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(tracer, config.ConnConfig.Tracer)
		dialQuestionMapWires(config)
	})
	cache := identity.NewCache(c)
	handler, _, _ := newTestServer(tb, testServerOptions{store: traced, identity: identityOn(traced.Pool, cache), identityCache: cache})
	served := &cookieMapServer{handler: handler, cache: cache}
	server := httptest.NewServer(served.marking(handler))
	testcleanup.Add(tb, server.Close)
	transport := &http.Transport{MaxIdleConnsPerHost: cookieMapReaders}
	testcleanup.Add(tb, transport.CloseIdleConnections)
	served.url, served.client = server.URL, &http.Client{Transport: transport}
	return served
}

func (s *cookieMapServer) marking(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := &cookieMapRequest{}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), cookieMapRequestKey{}, request)))
		s.mu.Lock()
		defer s.mu.Unlock()
		s.served = append(s.served, request)
	})
}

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

func (s *cookieMapServer) read(tb testing.TB, rig *cookieMapRig, target string, header bool) cookieMapRead {
	tb.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(tb), http.MethodGet, s.url+target, nil)
	if err != nil {
		tb.Fatalf("build the question-map read %s: %v", target, err)
	}
	request.AddCookie(rig.cookie)
	if header {
		request.Header.Set(identity.UserHeader, cookieMapPerson)
	}
	refreshes := rig.issuer.Refreshes()
	response, err := s.client.Do(request)
	if err != nil {
		tb.Fatalf("read %s: %v", target, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		tb.Fatalf("read %s: %v", target, err)
	}
	return cookieMapRead{status: response.StatusCode, body: body, request: s.take(tb, 1)[0], refreshes: rig.issuer.Refreshes() - refreshes}
}

func (r cookieMapRead) requireMap(tb testing.TB, source cookieMapSource) {
	tb.Helper()
	if r.status != http.StatusOK {
		tb.Fatalf("the question map of %s: status=%d body=%s, want 200", source.name, r.status, r.body)
	}
	var answer questionMapAnswer
	if err := json.Unmarshal(r.body, &answer); err != nil {
		tb.Fatalf("decode the question map of %s %q: %v", source.name, r.body, err)
	}
	if answer.Document != source.want.Document || !slices.Equal(answer.Questions, source.want.Questions) {
		tb.Fatalf("the question map of %s is %+v, want %+v", source.name, answer, source.want)
	}
}

func (s *cookieMapServer) burst(ctx context.Context, cookie *http.Cookie, reads []cookieMapSource, want map[string][]byte) error {
	failures := make([]error, cookieMapReaders)
	var readers sync.WaitGroup
	for reader := range cookieMapReaders {
		target := reads[reader%len(reads)].target
		readers.Go(func() {
			failures[reader] = s.timedRead(ctx, cookie, target, want[target])
		})
	}
	readers.Wait()
	return errors.Join(failures...)
}

func (s *cookieMapServer) timedRead(ctx context.Context, cookie *http.Cookie, target string, want []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+target, nil)
	if err != nil {
		return err
	}
	request.AddCookie(cookie)
	response, err := s.client.Do(request)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, want) {
		return fmt.Errorf("%s: status=%d body=%s, want 200 with %s", target, response.StatusCode, body, want)
	}
	return nil
}

func productionCookieAdmission(request *cookieMapRequest, reads, refreshes int) error {
	var differs []string
	for _, read := range []struct {
		op   cookieMapOp
		want int
	}{{cookieMapGeneration, reads}, {cookieMapMembership, reads}, {cookieMapRecord, 0}} {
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

type cookieMapOp int

const (
	cookieMapGeneration cookieMapOp = iota
	cookieMapMembership
	cookieMapRecord
	cookieMapRoute
	cookieMapOps
)

func (op cookieMapOp) String() string {
	return [...]string{"session-generation read", "membership read", "people Record insert", "route statement"}[op]
}

func cookieMapOpOf(sql string) cookieMapOp {
	switch {
	case strings.Contains(sql, "select generation from user_sessions where login"):
		return cookieMapGeneration
	case strings.Contains(sql, "now() - confirmed_at") && strings.Contains(sql, "from people where email"):
		return cookieMapMembership
	case strings.Contains(sql, "insert into people (email, last_request_at)"):
		return cookieMapRecord
	}
	return cookieMapRoute
}

func cookieMapStatement(sql string) cookieMapTrips {
	if transactionControl(sql) {
		return cookieMapTrips{statements: 1, control: 1}
	}
	return cookieMapTrips{statements: 1}
}

type cookieMapTrips struct {
	statements, control, batches  int
	runTrips, prepareTrips, holds int
	held                          time.Duration
}

func (t cookieMapTrips) plus(other cookieMapTrips) cookieMapTrips {
	return cookieMapTrips{
		statements: t.statements + other.statements, control: t.control + other.control, batches: t.batches + other.batches,
		runTrips: t.runTrips + other.runTrips, prepareTrips: t.prepareTrips + other.prepareTrips, holds: t.holds + other.holds,
		held: t.held + other.held,
	}
}

type cookieMapRequest struct {
	mu               sync.Mutex
	spent            [cookieMapOps]cookieMapTrips
	acquires, failed int
	waited           time.Duration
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

func (r *cookieMapRequest) acquired(waited time.Duration, failed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acquires++
	r.waited += waited
	if failed {
		r.failed++
	}
}

func (r *cookieMapRequest) of(op cookieMapOp) cookieMapTrips {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.spent[op]
}

func (r *cookieMapRequest) attributed() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var missed []string
	holds := 0
	for op, spent := range r.spent {
		holds += spent.holds
		if spent.statements > 0 && spent.runTrips == 0 {
			missed = append(missed, fmt.Sprintf("its %ss crossed no wire the counter reads", cookieMapOp(op)))
		}
	}
	if r.failed > 0 {
		missed = append(missed, fmt.Sprintf("%d of its acquires failed", r.failed))
	}
	if r.acquires != holds {
		missed = append(missed, fmt.Sprintf("it acquired %d connections and released %d", r.acquires, holds))
	}
	if r.spent[cookieMapRoute].statements == 0 {
		missed = append(missed, "its route ran no statement")
	}
	if len(missed) == 0 {
		return nil
	}
	return errors.New(strings.Join(missed, "; "))
}

func (r *cookieMapRequest) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ran []string
	for op, spent := range r.spent {
		if spent != (cookieMapTrips{}) {
			ran = append(ran, fmt.Sprintf("%s: %d statements (%d transaction control) in %d batches, %d round trips running them and %d preparing, %d connections held %s",
				cookieMapOp(op), spent.statements, spent.control, spent.batches, spent.runTrips, spent.prepareTrips, spent.holds, spent.held))
		}
	}
	return strings.Join(append(ran, fmt.Sprintf("%d acquires (%d failed) waited %s", r.acquires, r.failed, r.waited)), "; ")
}

type cookieMapTracer struct {
	mu    sync.Mutex
	holds map[*pgx.Conn]*cookieMapHold
}

type cookieMapHold struct {
	request  *cookieMapRequest
	op       cookieMapOp
	ran      bool
	acquired time.Time
	wire     questionMapRead
}

type (
	cookieMapSpanKey    struct{}
	cookieMapAcquireKey struct{}
	cookieMapSpan       struct {
		op    cookieMapOp
		spent cookieMapTrips
	}
)

func (c *cookieMapTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if cookieMapRequestOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, cookieMapAcquireKey{}, time.Now())
}

func (c *cookieMapTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	acquired := time.Now()
	request := cookieMapRequestOf(ctx)
	if started, timed := ctx.Value(cookieMapAcquireKey{}).(time.Time); timed {
		request.acquired(acquired.Sub(started), data.Err != nil)
	}
	if data.Conn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if request == nil {
		delete(c.holds, data.Conn)
		return
	}
	hold := &cookieMapHold{request: request, acquired: acquired}
	if wire, counted := data.Conn.PgConn().Conn().(*questionMapWire); counted {
		wire.read.Store(&hold.wire)
	}
	c.holds[data.Conn] = hold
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
	if wire, counted := data.Conn.PgConn().Conn().(*questionMapWire); counted {
		wire.read.Store(nil)
	}
	op := hold.op
	if !hold.ran {
		op = cookieMapRoute
	}
	hold.wire.mu.Lock()
	runTrips, prepareTrips := hold.wire.trips, hold.wire.prepares
	hold.wire.mu.Unlock()
	hold.request.add(op, cookieMapTrips{runTrips: runTrips, prepareTrips: prepareTrips, holds: 1, held: released.Sub(hold.acquired)})
}

func (c *cookieMapTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return c.start(ctx, conn, cookieMapOpOf(data.SQL), cookieMapStatement(data.SQL))
}

func (c *cookieMapTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.end(ctx)
}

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
	return c.start(ctx, conn, op, cookieMapTrips{batches: 1})
}

func (c *cookieMapTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if request := cookieMapRequestOf(ctx); request != nil {
		request.add(cookieMapOpOf(data.SQL), cookieMapStatement(data.SQL))
	}
}

func (c *cookieMapTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.end(ctx)
}

func (c *cookieMapTracer) start(ctx context.Context, conn *pgx.Conn, op cookieMapOp, spent cookieMapTrips) context.Context {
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
	return context.WithValue(ctx, cookieMapSpanKey{}, cookieMapSpan{op: op, spent: spent})
}

func (c *cookieMapTracer) end(ctx context.Context) {
	request := cookieMapRequestOf(ctx)
	span, started := ctx.Value(cookieMapSpanKey{}).(cookieMapSpan)
	if request == nil || !started {
		return
	}
	request.add(span.op, span.spent)
}
