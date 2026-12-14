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
	for _, captured := range rig.captured {
		read := rig.production.read(t, rig, captured.target, false)
		read.requireMap(t, captured)
		if err := productionCookieAdmission(read.request, read.refreshes); err != nil {
			t.Fatalf("the cookie read of %s's question map was not admitted as production admits a signed-in person: %v (it ran %s)", captured.name, err, read.request)
		}
		t.Logf("the cookie read of %s's question map ran %s", captured.name, read.request)
	}

	spec := rig.captured[0]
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
			read := rig.serve(t, substitute.identityOn).read(t, rig, spec.target, substitute.header)
			read.requireMap(t, spec)
			err := productionCookieAdmission(read.request, read.refreshes)
			if err == nil {
				t.Fatalf("the check admitted a read served by %s as production's cookie admission (it ran %s)", substitute.name, read.request)
			}
			t.Logf("the check refuses the read served by %s: %v", substitute.name, err)
		})
	}

	replica := cookieMapIdentity(t, storetest.Reopened(t, rig.database, func(*pgxpool.Config) {}).Pool, rig.codeFlow(t))
	asked := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, spec.target, nil)
	asked.AddCookie(rig.cookie)
	if login, err := replica.Login(asked); err != nil || login != cookieMapPerson {
		t.Fatalf("the second replica reads the cookie as %q, %v; want %s", login, err, cookieMapPerson)
	}
	ending := replica.Membership
	if err := ending.Rule.End(testwait.Context(t), ending.People, ending.Sessions, cookieMapPerson, "", "the second replica ends the sign-in"); !errors.Is(err, identity.ErrNoIdentity) {
		t.Fatalf("the second replica's end of the sign-in answered %v, want %v", err, identity.ErrNoIdentity)
	}
	refused := rig.production.read(t, rig, spec.target, false)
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

// One operation is a burst of ten readers, split between the captured page's two documents, whose
// maps hold no copy. Run with -benchtime=100x -count=3; reportCookieMapBurst says what each metric
// counts, per request rather than per burst.
func BenchmarkCookieQuestionMapBurst(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))
	rig := newCookieMapRig(b, oidctest.NewKey(b, "signing-key"))
	rig.production.bench(b, rig, rig.captured)
}

// The captured pair's reads are of documents holding no copy, which one statement answers outside
// any snapshot, so the sources whose reads the snapshot's batching changes are read on a synthetic
// graph instead (seedSources), one source to each sub-benchmark, whose bursts send all ten readers
// to it. The graph is built here and stands for no captured request. Run with -benchtime=100x
// -count=3, as BenchmarkCookieQuestionMapBurst.
func BenchmarkCookieQuestionMapSourceBurst(b *testing.B) {
	logtest.SetDefault(b, slog.NewTextHandler(io.Discard, nil))
	rig := newCookieMapRig(b, oidctest.NewKey(b, "signing-key"))
	for _, source := range rig.seedSources(b) {
		b.Run(source.name, func(b *testing.B) {
			rig.production.bench(b, rig, []cookieMapSource{source})
		})
	}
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

type cookieMapRig struct {
	database   *store.Store
	issuer     *oidctest.Issuer
	cookie     *http.Cookie
	captured   []cookieMapSource
	production *cookieMapServer
}

// cookieMapSource is one question-map read a reader sends, and the answer it must get.
type cookieMapSource struct {
	name, target string
	want         questionMapAnswer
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

// The captured page's graph: the issue's spec and a second document, each read as a document.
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

// seedSources builds two issues of the captured page's project, one whose spec holds no copy and
// one whose spec holds a copy of an ask on another of its documents, each with an ask on its spec,
// a thread whose root names no document and an issue message, the text of each belonging to the
// spec. Settlement makes a block a copy only of an earlier ask of the same issue (docs'
// copiedAskSources), and an issue message's text belongs to its spec alone, so the copy is written
// into the spec by an edit after its source document has settled. It answers the copy-holding
// spec's own read and the read of each other source, by kind, reply depth and copy.
func (rig *cookieMapRig) seedSources(tb testing.TB) []cookieMapSource {
	tb.Helper()
	plainKey, plainSpec := rig.issue(tb, map[string]any{
		"project": "CORE", "title": "Synthetic sources whose spec holds no copy", "force": true,
		"spec": "# No copy\n\n" + questionBlockText("p1", "Which way does p1 settle?"),
	})
	plain := rig.settled(tb, "the spec holding no copy", plainSpec, "p1")

	copyKey, copySpec := rig.issue(tb, map[string]any{
		"project": "CORE", "title": "Synthetic sources whose spec holds a copy", "force": true,
		"spec": "# A copy\n\n" + questionBlockText("k1", "Which way does k1 settle?"),
	})
	own := rig.settled(tb, "the spec before its copy", copySpec, "k1")
	block := questionBlockText("c1", "Which way does c1 settle?")
	source := rig.upload(tb, copyKey, "copy-source.md", "# Copy source\n\n"+block)
	copied := rig.settled(tb, "the copy's source", source, "c1")
	if edited := sessionRequest(tb, rig.production.handler, http.MethodPost, "/api/v1/artifacts/"+copySpec+"/edits", map[string]any{
		"actor": sessionActor(), "ops": []map[string]any{{"op": "insert", "markdown": block, "after": "end"}},
	}); edited.Code != http.StatusOK {
		tb.Fatalf("write the copy into the spec: status=%d body=%s", edited.Code, edited.Body.String())
	}
	holding := questionMapAnswer{Document: copySpec, Questions: append(slices.Clone(copied.Questions), own.Questions...)}
	slices.SortFunc(holding.Questions, func(left, right questionMapEntry) int { return strings.Compare(left.BlockID, right.BlockID) })
	// The spec held its own ask before the edit, so its count of asks cannot show that the edit's
	// settlement ran; until that settlement claims the copy, the map leaves the copied block out.
	testwait.Until(tb, "the spec's map to answer its own ask and the copy's", func() (string, bool) {
		read := rig.signedIn(tb, http.MethodGet, questionMapTarget("artifact", copySpec), nil)
		var answer questionMapAnswer
		decoded := read.Code == http.StatusOK && json.Unmarshal(read.Body.Bytes(), &answer) == nil
		return fmt.Sprintf("%d %s", read.Code, read.Body.String()), decoded && answer.Document == holding.Document && slices.Equal(answer.Questions, holding.Questions)
	})
	rig.settled(tb, "the spec holding a copy", copySpec, "k1")

	sources := []cookieMapSource{{name: "artifact-copy", target: questionMapTarget("artifact", copySpec), want: holding}}
	for _, issue := range []struct {
		holding, key, ask string
		want              questionMapAnswer
	}{
		{"no-copy", plainKey, plain.Questions[0].Ask, plain},
		{"copy", copyKey, own.Questions[0].Ask, holding},
	} {
		chain := replyChain(tb, rig.database, issue.key, "", 50)
		messaged := sessionRequest(tb, rig.production.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/messages", map[string]any{
			"actor": sessionActor(), "body": "A message whose text belongs to the spec.",
		})
		if messaged.Code != http.StatusCreated {
			tb.Fatalf("post the message of %s: status=%d body=%s", issue.key, messaged.Code, messaged.Body.String())
		}
		message := decodeBody[struct {
			ID string `json:"id"`
		}](tb, messaged).ID
		sources = append(sources, cookieMapSource{name: "ask-" + issue.holding, target: questionMapTarget("ask", issue.ask), want: issue.want})
		for _, depth := range []int{1, 5, 50} {
			sources = append(sources, cookieMapSource{
				name: fmt.Sprintf("comment-depth-%d-%s", depth, issue.holding), target: questionMapTarget("comment", chain[depth]), want: issue.want,
			})
		}
		sources = append(sources, cookieMapSource{name: "message-" + issue.holding, target: questionMapTarget("message", message), want: issue.want})
	}
	return sources
}

// Seed writes go straight to the handler, past cookieMapServer.marking, so none enters the
// measured requests.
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

// settled answers the map a reader of document gets once it owes no settlement: the asks of its
// blocks, exactly blocks, as the asks table names them.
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
	conns   int32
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
		dialQuestionMapWires(config)
	})
	handler, _, _ := newTestServer(tb, testServerOptions{store: traced, identity: identityOn(traced.Pool)})
	served := &cookieMapServer{handler: handler, conns: traced.Pool.Config().MaxConns}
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
		request := &cookieMapRequest{target: r.URL.RequestURI()}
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

// bench checks one read of each of reads against its answer, then counts bursts in which reader i
// sends reads[i%len(reads)] and must get the bytes of that checked read.
func (s *cookieMapServer) bench(b *testing.B, rig *cookieMapRig, reads []cookieMapSource) {
	b.Helper()
	want := make(map[string][]byte, len(reads))
	for _, source := range reads {
		read := s.read(b, rig, source.target, false)
		read.requireMap(b, source)
		want[source.target] = read.body
	}
	ctx := testwait.Context(b)
	// The checked reads leave each version's parsed blocks in the server's cache, but a connection
	// prepares a statement the first time it sends it: the count waits for a whole burst whose
	// connections prepared nothing.
	testwait.Until(b, "a burst before the count to prepare no statement", func() (int, bool) {
		if _, err := s.burst(ctx, rig.cookie, reads, want); err != nil {
			b.Fatalf("a burst before the count: %v", err)
		}
		prepared := 0
		for _, request := range s.take(b, cookieMapReaders) {
			prepared += request.prepared()
		}
		return prepared, prepared == 0
	})

	refreshes := rig.issuer.Refreshes()
	var latencies []time.Duration
	for b.Loop() {
		burst, err := s.burst(ctx, rig.cookie, reads, want)
		if err != nil {
			b.Fatalf("burst %d: %v", len(latencies)/cookieMapReaders, err)
		}
		latencies = append(latencies, burst...)
	}
	requests := s.take(b, len(latencies))
	if refreshed := rig.issuer.Refreshes() - refreshes; refreshed != 0 {
		b.Fatalf("the sign-in issuer answered %d refreshes during the bursts, want none", refreshed)
	}
	shapes := map[string]*cookieMapRequest{}
	for _, request := range requests {
		if err := productionCookieAdmission(request, 0); err != nil {
			b.Fatalf("a read of the bursts was not admitted as production admits a signed-in person: %v (it ran %s)", err, request)
		}
		if err := request.attributed(); err != nil {
			b.Fatalf("a read of %s was not counted whole: %v (it ran %s)", request.target, err, request)
		}
		// Every read of one source runs the same statements in the same round trips on whichever
		// connections, so two that differ show work counted to the wrong request.
		if first, seen := shapes[request.target]; !seen {
			shapes[request.target] = request
		} else if first.shape() != request.shape() {
			b.Fatalf("two reads of %s ran %s and %s", request.target, first, request)
		}
	}
	reportCookieMapBurst(b, s.conns, requests, latencies)
}

func (s *cookieMapServer) burst(ctx context.Context, cookie *http.Cookie, reads []cookieMapSource, want map[string][]byte) ([]time.Duration, error) {
	latencies := make([]time.Duration, cookieMapReaders)
	failures := make([]error, cookieMapReaders)
	var readers sync.WaitGroup
	for reader := range cookieMapReaders {
		target := reads[reader%len(reads)].target
		readers.Go(func() {
			latencies[reader], failures[reader] = s.timedRead(ctx, cookie, target, want[target])
		})
	}
	readers.Wait()
	return latencies, errors.Join(failures...)
}

func (s *cookieMapServer) timedRead(ctx context.Context, cookie *http.Cookie, target string, want []byte) (time.Duration, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+target, nil)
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
		return elapsed, fmt.Errorf("%s: status=%d body=%s, want 200 with %s", target, response.StatusCode, body, want)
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

// reportCookieMapBurst reports the counted requests, each of which answered its read in full
// (cookieMapServer.bench). A /req metric is a mean over those requests, and auth_hold_us,
// gen_hold_us and member_hold_us are means over their operation's checkouts. A statement is one SQL
// statement, each of a batch's on its own, a transaction's begin and end among them (map_ctl_stmts); a
// trip is a round trip on the connection's wire, prep_trips those that only prepared statements. A
// hold runs from the end of a checkout's acquire to the start of its release, and acq_wait is the
// acquires' own time, failed ones included. map_stmt_us is the time inside the route's statement and
// batch calls, which its holds contain. pool_conns is the traced pool's size.
func reportCookieMapBurst(b *testing.B, conns int32, requests []*cookieMapRequest, latencies []time.Duration) {
	var spent [cookieMapOps]cookieMapTrips
	var all cookieMapTrips
	var acquires int
	var waited, handling time.Duration
	handled := make([]time.Duration, len(requests))
	for index, request := range requests {
		request.mu.Lock()
		for op, each := range request.spent {
			spent[op] = spent[op].plus(each)
			all = all.plus(each)
		}
		acquires += request.acquires
		waited += request.waited
		request.mu.Unlock()
		handled[index] = request.handled
		handling += request.handled
	}
	count := float64(len(requests))
	perRequest := func(value float64, unit string) { b.ReportMetric(value/count, unit) }
	sessionMembership, generation, membership, route := spent[cookieMapSessionMembership], spent[cookieMapGeneration], spent[cookieMapMembership], spent[cookieMapRoute]
	identified := sessionMembership.plus(generation).plus(membership).plus(spent[cookieMapRecord])
	perRequest(float64(all.statements), "stmts/req")
	perRequest(float64(all.roundTrips()), "trips/req")
	perRequest(float64(all.prepareTrips), "prep_trips/req")
	perRequest(float64(acquires), "acquires/req")
	perRequest(micros(waited), "acq_wait_us/req")
	perRequest(micros(all.held), "hold_us/req")
	perRequest(micros(identified.held), "ident_hold_us/req")
	perRequest(float64(sessionMembership.roundTrips()), "auth_trips/req")
	perRequest(float64(generation.roundTrips()), "gen_trips/req")
	perRequest(float64(membership.roundTrips()), "member_trips/req")
	b.ReportMetric(sessionMembership.meanHoldMicros(), "auth_hold_us")
	b.ReportMetric(generation.meanHoldMicros(), "gen_hold_us")
	b.ReportMetric(membership.meanHoldMicros(), "member_hold_us")
	perRequest(float64(route.statements), "map_stmts/req")
	perRequest(float64(route.control), "map_ctl_stmts/req")
	perRequest(float64(route.batches), "map_batches/req")
	perRequest(float64(route.roundTrips()), "map_trips/req")
	perRequest(micros(route.elapsed), "map_stmt_us/req")
	perRequest(micros(route.held), "map_hold_us/req")
	b.ReportMetric(100*float64(identified.held)/float64(handling), "ident_hold_pct_of_srv")
	b.ReportMetric(float64(conns), "pool_conns")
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

func cookieMapStatement(sql string) cookieMapTrips {
	if transactionControl(sql) {
		return cookieMapTrips{statements: 1, control: 1}
	}
	return cookieMapTrips{statements: 1}
}

// runTrips and prepareTrips come from the wire of the operation's checkouts (questionMapRead.sent),
// since pgx traces no prepare a batch sends; elapsed is the time inside its statement and batch calls.
type cookieMapTrips struct {
	statements, control, batches  int
	runTrips, prepareTrips, holds int
	elapsed, held                 time.Duration
}

func (t cookieMapTrips) plus(other cookieMapTrips) cookieMapTrips {
	return cookieMapTrips{
		statements: t.statements + other.statements, control: t.control + other.control, batches: t.batches + other.batches,
		runTrips: t.runTrips + other.runTrips, prepareTrips: t.prepareTrips + other.prepareTrips, holds: t.holds + other.holds,
		elapsed: t.elapsed + other.elapsed, held: t.held + other.held,
	}
}

func (t cookieMapTrips) roundTrips() int { return t.runTrips + t.prepareTrips }

// A connection prepares a statement once, so prepare trips and timings are left out.
func (t cookieMapTrips) shape() cookieMapTrips {
	return cookieMapTrips{statements: t.statements, control: t.control, batches: t.batches, runTrips: t.runTrips, holds: t.holds}
}

func (t cookieMapTrips) meanHoldMicros() float64 {
	if t.holds == 0 {
		return 0
	}
	return micros(t.held) / float64(t.holds)
}

// Tracer callbacks can run on different goroutines while sharing a request's counters.
type cookieMapRequest struct {
	target           string
	mu               sync.Mutex
	spent            [cookieMapOps]cookieMapTrips
	acquires, failed int
	waited           time.Duration
	handled          time.Duration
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

func (r *cookieMapRequest) prepared() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	prepared := 0
	for _, spent := range r.spent {
		prepared += spent.prepareTrips
	}
	return prepared
}

func (r *cookieMapRequest) shape() [cookieMapOps]cookieMapTrips {
	r.mu.Lock()
	defer r.mu.Unlock()
	var shape [cookieMapOps]cookieMapTrips
	for op, spent := range r.spent {
		shape[op] = spent.shape()
	}
	return shape
}

// attributed names what of the request's pool work its counters missed: a failed acquire, a
// checkout its handler returned without releasing, a route that ran no statement, or statements
// that crossed no wire the counter reads.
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
	wire     questionMapRead
}

type (
	cookieMapSpanKey    struct{}
	cookieMapAcquireKey struct{}
	cookieMapSpan       struct {
		op      cookieMapOp
		spent   cookieMapTrips
		started time.Time
	}
)

func (c *cookieMapTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if cookieMapRequestOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, cookieMapAcquireKey{}, time.Now())
}

// The wait spans the pool's queue, a new connection's connect and an idle one's ping, and an
// acquire that failed waited too.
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

// A batch's span is of the operation its queries share; its statements count as pgx reads their
// results (TraceBatchQuery).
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
	return context.WithValue(ctx, cookieMapSpanKey{}, cookieMapSpan{op: op, spent: spent, started: time.Now()})
}

func (c *cookieMapTracer) end(ctx context.Context) {
	request := cookieMapRequestOf(ctx)
	span, started := ctx.Value(cookieMapSpanKey{}).(cookieMapSpan)
	if request == nil || !started {
		return
	}
	spent := span.spent
	spent.elapsed = time.Since(span.started)
	request.add(span.op, spent)
}
