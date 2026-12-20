package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const introspectionBatchPath = "/v1/oauth/introspect/batch"

// batchStatementTracer traces the real primary connection. Arming excludes fixture writes.
// No background service on this fixture reads token state. Gate standing reads are counted
// separately, so they cannot disguise a per-token lookup loop as one statement.
type batchStatementTracer struct {
	armed atomic.Bool
	mu    sync.Mutex
	sql   []string
}

func (tr *batchStatementTracer) record(sql string) {
	if !tr.armed.Load() {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.sql = append(tr.sql, sql)
}

func (tr *batchStatementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.record(data.SQL)
	return ctx
}

func (*batchStatementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*batchStatementTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (tr *batchStatementTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	tr.record(data.SQL)
}

func (*batchStatementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (tr *batchStatementTracer) take() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := tr.sql
	tr.sql = nil
	return out
}

type batchBroker struct {
	*holdBroker
	traced *store.Store
	trace  *batchStatementTracer
}

// newBatchBroker uses the production gate and its primary-backed keeper, not a bulk hold fake.
// Its provider has the same secret and library strategy that the scalar route uses.
func newBatchBroker(t *testing.T, requireDeadline bool) *batchBroker {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{
		heldAda: projectaccess.MemberFull, servedBob: projectaccess.MemberFull,
		"carol@example.com": projectaccess.MemberFull, "dave@example.com": projectaccess.MemberFull,
	})
	dispatch.SetHeld(heldAda, true)
	dispatch.SetNotHeldUntil(servedBob, time.Now().Add(time.Hour))
	dispatch.SetNotHeldUntil("carol@example.com", time.Now().Add(-time.Hour))
	account := &brokerAccount{bearer: dispatch.Token}
	clock := &gateClock{}
	access := projectaccess.New(dispatch.URL, account, nil)
	access.UseClock(clock.now)
	tr := &batchStatementTracer{}
	var traced *store.Store
	var gate *hold.Gate
	ts := newTestServerWith(t, func(d *api.Deps) {
		var err error
		traced, err = store.Open(testwait.Context(t), d.MachineLogin.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) {
			c.ConnConfig.Tracer = tr
		})
		if err != nil {
			t.Fatalf("open traced primary: %v", err)
		}
		t.Cleanup(traced.Close)
		d.MachineLogin.Store = traced
		access.Keep(traced, nil, nil)
		gate = hold.New(hold.Config{Access: access, Now: clock.now, RequireDeadline: requireDeadline})
		d.Hold = gate
		withProvider(t, func(c *oauth.Config) { c.Exchange.Hold = gate })(d)
		d.MachineLogin.OAuth = d.OAuth
		d.APIAccounts[inCluster("system:serviceaccount:example-ns:batch-listener")] = ciphertest.Caller(t, "listener")
		d.APIAccounts[inCluster("system:serviceaccount:example-ns:batch-review")] = ciphertest.Caller(t, "access-review")
	})
	client := ciphertest.NewClient(t, ts.URL, strings.TrimPrefix(ts.URL, "http://"))
	client.UIToken, client.DPoP = ts.uiToken, cipherclient.NewDPoPTransport
	return &batchBroker{
		holdBroker: &holdBroker{testServer: ts, dispatch: dispatch, account: account, clock: clock, gate: gate, client: client},
		traced:     traced, trace: tr,
	}
}

func (b *batchBroker) mint(t *testing.T, session, person string, change func(*oauthstore.MintedGrant)) string {
	t.Helper()
	grant := oauthstore.MintedGrant{
		ID: session, Session: session, Principal: person, Subject: person,
		ExpiresAt: time.Now().Add(time.Hour),
		Claims: oauthwire.Claims{Session: session, Person: person,
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"}},
	}
	if change != nil {
		change(&grant)
	}
	token, err := b.deps.OAuth.MintGrantToken(testwait.Context(t), grant, "batch-test-key")
	if err != nil {
		t.Fatalf("mint fixture token: %v", err)
	}
	return token
}

func batchSignature(token string) string {
	_, signature, _ := strings.Cut(token, ".")
	return signature
}

func (b *batchBroker) rewrite(t *testing.T, token, set string) {
	t.Helper()
	tag, err := b.Store.Pool.Exec(testwait.Context(t), `update oauth_access_tokens set `+set+` where signature = $1`, batchSignature(token))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite fixture row: %v, rows=%d", err, tag.RowsAffected())
	}
}

// insertMalformed inserts a genuine library-signed token row copied from seed with one stored
// claim written malformed on insert, rather than updating a row whose recorded account or
// creation time is immutable after creation.
func (b *batchBroker) insertMalformed(t *testing.T, seed, session string, path []string, valueJSON string) string {
	t.Helper()
	ctx := testwait.Context(t)
	secret, err := oauthstore.New(b.Store.Pool).Secret(ctx)
	if err != nil {
		t.Fatal(err)
	}
	token, signature, err := compose.NewOAuth2HMACStrategy(&oauth2.Config{GlobalSecret: secret}).GenerateAccessToken(ctx, nil)
	if err != nil {
		t.Fatal("generate malformed fixture token")
	}
	tag, err := b.Store.Pool.Exec(ctx, `insert into oauth_access_tokens
		(signature, request_id, request, active, expires_at, signer_key_id)
		select $1, $2,
			jsonb_set(jsonb_set(seed.request, '{session,extra,session}', to_jsonb($2::text)), $3::text[], $4::jsonb),
			true, seed.expires_at, seed.signer_key_id
		from oauth_access_tokens seed where seed.signature = $5`,
		signature, session, path, valueJSON, batchSignature(seed))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("insert malformed fixture row: %v, rows=%d", err, tag.RowsAffected())
	}
	return token
}

// narrow moves a genuine library-minted token to the narrowed namespace with the same stored
// request. Only storage placement and its backing links change, which isolates NarrowedLive.
func (b *batchBroker) narrow(t *testing.T, token, credential, subject string) {
	t.Helper()
	tag, err := b.Store.Pool.Exec(testwait.Context(t), `with moved as (
		delete from oauth_access_tokens where signature = $1 returning signature, request_id, request, expires_at
	) insert into oauth_narrowed_access_tokens
		(signature, request_id, request, expires_at, credential_id, subject_signature, jwk_thumbprint)
		select signature, request_id, request, expires_at, nullif($2, '')::uuid, nullif($3, ''), 'batch-test-key' from moved`,
		batchSignature(token), credential, subject)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move fixture token to narrowed storage: %v, rows=%d", err, tag.RowsAffected())
	}
}

func batchCall(t *testing.T, ts *testServer, tokens []string) answered {
	t.Helper()
	body, err := json.Marshal(oauthwire.IntrospectionBatchRequest{Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+introspectionBatchPath, bytes.NewReader(body),
		map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"}))
}

func batchResults(t *testing.T, got answered, count int) []oauthwire.IntrospectionBatchItem {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("batch = %d %.500s, want 200", got.status, got.body)
	}
	out := decode[oauthwire.IntrospectionBatch](t, got.body)
	if out.Results == nil || len(out.Results) != count {
		t.Fatalf("batch has %d results (nil=%t), want %d positional results", len(out.Results), out.Results == nil, count)
	}
	for i, item := range out.Results {
		if (item.Answer == nil) == (item.Error == nil) {
			t.Fatalf("result %d must contain exactly one of answer and error", i)
		}
	}
	return out.Results
}

// The library generates all token bytes. One array insert copies a normally minted session and
// gives each position a distinct session name. No per-token HTTP calls or database round trips
// make this population test expensive.
func (b *batchBroker) population(t *testing.T, count, revoked int) []string {
	t.Helper()
	ctx := testwait.Context(t)
	seed := b.mint(t, "population-seed", servedBob, nil)
	secret, err := oauthstore.New(b.Store.Pool).Secret(ctx)
	if err != nil {
		t.Fatal(err)
	}
	strategy := compose.NewOAuth2HMACStrategy(&oauth2.Config{GlobalSecret: secret})
	tokens, signatures := make([]string, count), make([]string, count)
	for i := range tokens {
		tokens[i], signatures[i], err = strategy.GenerateAccessToken(ctx, nil)
		if err != nil {
			t.Fatal("generate population token")
		}
	}
	tag, err := b.Store.Pool.Exec(ctx, `insert into oauth_access_tokens
		(signature, request_id, request, active, expires_at)
		select t.signature, 'batch-' || t.position,
			jsonb_set(seed.request, '{session,extra,session}', to_jsonb('batch-' || t.position)),
			t.position <> $3::bigint, seed.expires_at
		from unnest($1::text[]) with ordinality t(signature, position)
		cross join oauth_access_tokens seed where seed.signature = $2`, signatures, batchSignature(seed), revoked+1)
	if err != nil || tag.RowsAffected() != int64(count) {
		t.Fatalf("insert population: %v, rows=%d", err, tag.RowsAffected())
	}
	return tokens
}

func TestOneCallRenewsFiftyThousandTokensOneRevoked(t *testing.T) {
	t.Parallel()
	b := newBatchBroker(t, false)
	const revoked = 24_999
	tokens := b.population(t, oauthwire.MaxIntrospectionBatchTokens, revoked)
	// Escape every character, including the dot, to exercise the full-size escaped input.
	var body strings.Builder
	body.Grow(len(tokens)*(6*len(tokens[0])+3) + 12)
	body.WriteString(`{"tokens":[`)
	const hex = "0123456789abcdef"
	for i, token := range tokens {
		if i != 0 {
			body.WriteByte(',')
		}
		body.WriteByte('"')
		for j := range len(token) {
			body.WriteString(`\u00`)
			body.WriteByte(hex[token[j]>>4])
			body.WriteByte(hex[token[j]&15])
		}
		body.WriteByte('"')
	}
	body.WriteString(`]}`)
	if body.Len() > oauthwire.MaxIntrospectionBatchBytes {
		t.Fatalf("escaped population occupies %d bytes, exceeds documented body bound", body.Len())
	}
	b.trace.armed.Store(true)
	sent := time.Now()
	got := send(t, http.DefaultClient, request(t, http.MethodPost, b.URL+introspectionBatchPath, strings.NewReader(body.String()),
		map[string]string{"Authorization": "Bearer " + b.uiToken, "Content-Type": "application/json"}))
	answeredAt := time.Now()
	results := batchResults(t, got, len(tokens))
	for i, item := range results {
		if item.Error != nil {
			t.Fatalf("position %d failed with %s", i, item.Error.Code)
		}
		if i == revoked {
			if !reflect.DeepEqual(*item.Answer, oauthwire.Introspection{}) {
				t.Fatalf("revoked position %d = %+v, want inactive", i, item.Answer)
			}
			continue
		}
		if !item.Answer.Active || item.Answer.Session != fmt.Sprintf("batch-%d", i+1) || item.Answer.Person != servedBob {
			t.Fatalf("position %d lost its live ordered identity: %+v", i, item.Answer)
		}
		ciphertest.RequireValidFor(t, *item.Answer, sent, answeredAt)
	}
	if n := tokenStateStatements(b.trace.take()); len(n) != 1 {
		t.Fatalf("full population used %d token-state statements, want one", len(n))
	}
}

func TestFiftyThousandAndOneTokensGet400(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	for _, body := range []string{
		`{"tokens":[` + strings.Repeat(`"",`, oauthwire.MaxIntrospectionBatchTokens) + `""]}`,
		`{}`, `null`, `[]`, `{"tokens":null}`, `{"tokens":"x"}`, `{"tokens":[null]}`,
		`{"tokens":[7]}`, `{"tokens":[{}]}`, `{"tokens":[],"tokens":[]}`,
		`{"tokens":[],"other":[]}`, `{"tokens":[]}{}`, `{"tokens":["x"]`,
	} {
		got := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+introspectionBatchPath, strings.NewReader(body),
			map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"}))
		if got.status != http.StatusBadRequest || decode[wireError](t, got.body).Code != "INVALID_REQUEST" {
			t.Fatalf("invalid batch (length %d) = %d %.500s, want 400 INVALID_REQUEST", len(body), got.status, got.body)
		}
	}
	batchResults(t, batchCall(t, ts, []string{}), 0)
	// The exact byte boundary is admitted. Only the next byte is an invalid request.
	for _, extra := range []int64{0, 1} {
		const empty = `{"tokens":[]}`
		body := io.MultiReader(strings.NewReader(empty), io.LimitReader(batchSpaces{}, int64(oauthwire.MaxIntrospectionBatchBytes-len(empty))+extra))
		got := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+introspectionBatchPath, body,
			map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"}))
		if extra == 0 {
			batchResults(t, got, 0)
		} else if got.status != http.StatusBadRequest || decode[wireError](t, got.body).Code != "INVALID_REQUEST" {
			t.Fatalf("body one byte over bound = %d %.500s, want 400 INVALID_REQUEST", got.status, got.body)
		}
	}
}

type batchSpaces struct{}

func (batchSpaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestABatchSpendsTheBucketOnce(t *testing.T) {
	t.Parallel()
	var counting *countingAccountTokens
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.IntrospectionLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2}
		d.TrustedProxyHeader = "X-Forwarded-For"
		counting = countVerifications(d)
	})
	forged := ts.tokenSignedBy(t, oidctest.NewKey(t, "batch-caller-forger"), dispatchAccount, "", podAudience)
	call := func(bearer string) answered {
		return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+introspectionBatchPath,
			strings.NewReader(`{"tokens":["one","two","one","three","four"]}`),
			map[string]string{"Authorization": "Bearer " + bearer, "Content-Type": "application/json", "X-Forwarded-For": "198.51.100.99"}))
	}
	if got := call(forged); got.status != http.StatusUnauthorized || decode[wireError](t, got.body).Code != "ACCOUNT_TOKEN_INVALID" {
		t.Fatalf("forged caller inside bucket = %d %s, want 401 ACCOUNT_TOKEN_INVALID", got.status, got.body)
	}
	batchResults(t, call(ts.uiToken), 5)
	verified := counting.verified.Load()
	if verified != 2 {
		t.Fatalf("two requests reached %d caller verifications, want two", verified)
	}
	if got := call(ts.uiToken); got.status != http.StatusTooManyRequests || decode[wireError](t, got.body).Code != "RATE_LIMITED" {
		t.Fatalf("third call = %d %s, want 429 RATE_LIMITED", got.status, got.body)
	}
	if counting.verified.Load() != verified {
		t.Fatal("bucket refusal reached caller verification")
	}
}

func TestABatchAnswerEchoesNoToken(t *testing.T) {
	// Not parallel: this test captures the process-wide default logger.
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	b := newBatchBroker(t, true)
	live := b.mint(t, "no-echo-live", servedBob, nil)
	uncheckable := b.mint(t, "no-echo-uncheckable", "dave@example.com", nil)
	malformed := b.mint(t, "no-echo-malformed", servedBob, nil)
	b.rewrite(t, malformed, `request = jsonb_set(request, '{session,extra,projects}', '["ACME"]')`)
	tokens := []string{live, uncheckable, malformed, "a-random-secret-token-that-must-not-be-echoed"}
	got := batchCall(t, b.testServer, tokens)
	batchResults(t, got, len(tokens))
	bodies := []string{string(got.body)}
	for _, input := range []string{`{"` + live + `":[]}`, `{"tokens":"` + live + `"}`} {
		bad := send(t, http.DefaultClient, request(t, http.MethodPost, b.URL+introspectionBatchPath, strings.NewReader(input),
			map[string]string{"Authorization": "Bearer " + b.uiToken, "Content-Type": "application/json"}))
		if bad.status != http.StatusBadRequest {
			t.Fatalf("malformed input = %d, want 400", bad.status)
		}
		bodies = append(bodies, string(bad.body))
	}
	b.traced.Close()
	failed := batchCall(t, b.testServer, []string{live})
	if failed.status != http.StatusServiceUnavailable {
		t.Fatalf("closed primary = %d, want 503", failed.status)
	}
	bodies = append(bodies, string(failed.body), logs.String())
	for _, token := range tokens {
		for _, body := range bodies {
			if strings.Contains(body, token) {
				t.Fatal("a batch result, refusal or log echoed a token")
			}
		}
	}
}

func tokenStateStatements(statements []string) []string {
	return slices.DeleteFunc(statements, func(sql string) bool {
		return !strings.Contains(sql, "oauth_access_tokens") && !strings.Contains(sql, "oauth_narrowed_access_tokens") && !strings.Contains(sql, "oauth_refresh_tokens")
	})
}

func TestABatchReadsTokensInOnePrimaryStatement(t *testing.T) {
	t.Parallel()
	b := newBatchBroker(t, false)
	plain := b.mint(t, "one-query-plain", servedBob, nil)
	canonical := b.mint(t, "one-query-canonical", "BOB@EXAMPLE.COM", nil)
	narrowed := b.mint(t, "one-query-narrowed", servedBob, nil)
	b.narrow(t, narrowed, "", "")
	// With Dispatch down and its cache aged out, each Decide reads person_standing once.
	// Unlike counting Dispatch HTTP calls, this detects repeated Decide calls hidden by caches.
	b.dispatch.SetDown(true)
	b.clock.pastCache()
	b.trace.armed.Store(true)
	results := batchResults(t, batchCall(t, b.testServer, []string{plain, canonical, narrowed, plain, canonical}), 5)
	for i, item := range results {
		if item.Answer == nil || !item.Answer.Active {
			t.Fatalf("position %d was not served from primary standing", i)
		}
	}
	statements := b.trace.take()
	standing := 0
	for _, sql := range statements {
		if strings.Contains(sql, "from person_standing") {
			standing++
		}
	}
	if standing != 1 {
		t.Fatalf("one canonical person caused %d standing reads, want one Gate.Decide", standing)
	}
	state := tokenStateStatements(statements)
	if len(state) != 1 || !strings.Contains(state[0], "unnest($1::text[])") || !strings.Contains(state[0], "with ordinality") ||
		!strings.Contains(state[0], "oauth_narrowed_access_tokens") || strings.Contains(state[0], "oauth_refresh_tokens") {
		t.Fatalf("token state used %d statements, want one array statement with ordinality for ordinary and narrowed tokens, never refresh storage", len(state))
	}
	batchResults(t, batchCall(t, b.testServer, []string{"unsigned", plain + "x"}), 2)
	if state := tokenStateStatements(b.trace.take()); len(state) != 0 {
		t.Fatalf("forged tokens used %d token-state statements, want none", len(state))
	}
	b.traced.Close()
	got := batchCall(t, b.testServer, []string{"forged", plain, narrowed})
	body := decode[map[string]json.RawMessage](t, got.body)
	if got.status != http.StatusServiceUnavailable || decode[wireError](t, got.body).Code != "DATABASE_UNAVAILABLE" || body["results"] != nil {
		t.Fatalf("shared query failure = %d %s, want whole 503 DATABASE_UNAVAILABLE without results", got.status, got.body)
	}
}

func TestABatchMatchesSingleIntrospectionForEveryTokenShape(t *testing.T) {
	t.Parallel()
	b := newBatchBroker(t, true)
	served := b.mint(t, "mixed-served", servedBob, func(g *oauthstore.MintedGrant) {
		g.Claims.AccountIssuer = "https://accounts.google.com"
		g.Claims.AccountSubject = "account-1"
		g.Claims.CredentialCreatedAt = 1_700_000_000
	})
	held := b.mint(t, "mixed-held", heldAda, nil)
	passed := b.mint(t, "mixed-deadline", "carol@example.com", nil)
	uncheckable := b.mint(t, "mixed-uncheckable", "dave@example.com", nil)
	// The typed writer stores no such claim, so a sound token's stored row is rewritten to hold
	// projects as a list, and as a string that is no list of projects.
	malformed := b.mint(t, "mixed-malformed", servedBob, nil)
	b.rewrite(t, malformed, `request = jsonb_set(request, '{session,extra,projects}', '["ACME"]')`)
	badProjects := b.mint(t, "mixed-invalid-projects", servedBob, nil)
	b.rewrite(t, badProjects, `request = jsonb_set(request, '{session,extra,projects}', '"bad/project"')`)
	revoked := b.mint(t, "mixed-revoked", servedBob, nil)
	b.rewrite(t, revoked, `active = false`)
	expired := b.mint(t, "mixed-expired", servedBob, func(g *oauthstore.MintedGrant) { g.ExpiresAt = time.Now().Add(-time.Hour) })
	missingExpiry := b.mint(t, "mixed-no-expiry", servedBob, nil)
	b.rewrite(t, missingExpiry, `request = request #- '{session,expires_at,access_token}'`)
	missingProjects := b.mint(t, "mixed-old-named", servedBob, func(g *oauthstore.MintedGrant) {
		g.Claims.ProjectScope = oauthwire.ProjectScopeNamed
		g.Claims.Projects = nil
	})
	badClient := b.mint(t, "mixed-client", servedBob, nil)
	b.rewrite(t, badClient, `request = jsonb_set(request, '{client_id}', '"unregistered-client"')`)
	badDecode := b.mint(t, "mixed-decode", servedBob, nil)
	b.rewrite(t, badDecode, `request = jsonb_set(request, '{session,public_key_jwk}', '"not base64!"')`)
	badRun := b.mint(t, "mixed-run", servedBob, nil)
	b.rewrite(t, badRun, `request = jsonb_set(request, '{session,extra,ci}', '"not a run"')`)
	badCredentialID := b.mint(t, "mixed-bad-credential-id", servedBob, nil)
	b.rewrite(t, badCredentialID, `request = jsonb_set(request, '{session,extra,credential_id}', '42')`)
	badOperator := b.mint(t, "mixed-bad-operator", servedBob, nil)
	b.rewrite(t, badOperator, `request = jsonb_set(request, '{session,extra,operator}', '42')`)
	badTime := b.insertMalformed(t, served, "mixed-bad-time", []string{"session", "extra", "credential_created_at"}, `"not-a-timestamp"`)
	personless := b.mint(t, "mixed-personless", "", func(g *oauthstore.MintedGrant) { g.Claims.Service = "example-service" })
	narrowed := b.mint(t, "mixed-narrowed", servedBob, func(g *oauthstore.MintedGrant) {
		g.Claims.ProjectScope = oauthwire.ProjectScopeReadPerson
		g.Claims.AsOf = "2026-11-01T00:00:00.000000Z"
		g.Scopes = []string{oauthwire.ScopeRead, oauthwire.ScopePerson}
	})
	machine := b.login(t, servedBob, "batch-machine")
	ended := b.mint(t, "mixed-ended-credential", servedBob, nil)
	b.narrow(t, ended, machine.credential, "")
	if _, err := b.Store.Pool.Exec(testwait.Context(t), `update launcher_credentials set revoked_at = now() where id = $1`, machine.credential); err != nil {
		t.Fatal(err)
	}
	endedSubject := b.mint(t, "mixed-ended-subject", servedBob, nil)
	b.narrow(t, endedSubject, "", batchSignature(revoked))
	unknownSecret, err := oauthstore.New(b.Store.Pool).Secret(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	unknown, _, err := compose.NewOAuth2HMACStrategy(&oauth2.Config{GlobalSecret: unknownSecret}).GenerateAccessToken(testwait.Context(t), nil)
	if err != nil {
		t.Fatal("generate unknown signed token")
	}
	operatorHeld := b.mint(t, "mixed-held-operator", "", func(g *oauthstore.MintedGrant) { g.Claims.Operator = heldAda })
	operatorUncheckable := b.mint(t, "mixed-uncheckable-operator", "", func(g *oauthstore.MintedGrant) { g.Claims.Operator = "dave@example.com" })
	rows := []struct {
		name, token string
		status      int
		code        string
		active      bool
	}{
		{"served", served, 200, "", true}, {"held", held, 200, "", true},
		{"deadline", passed, 200, "", true}, {"uncheckable", uncheckable, 503, "HOLD_UNCHECKABLE", false},
		{"malformed", malformed, 500, "STORED_CLAIM_MALFORMED", false}, {"revoked", revoked, 200, "", false},
		{"held duplicate", held, 200, "", true}, {"served duplicate", served, 200, "", true},
		{"uncheckable duplicate", uncheckable, 503, "HOLD_UNCHECKABLE", false},
		{"invalid projects", badProjects, 500, "STORED_CLAIM_MALFORMED", false},
		{"expired", expired, 200, "", false}, {"unknown expiry", missingExpiry, 200, "", true},
		{"old named token", missingProjects, 200, "", false},
		{"unregistered client", badClient, 503, "DATABASE_UNAVAILABLE", false},
		{"undecodable row", badDecode, 503, "DATABASE_UNAVAILABLE", false},
		{"bad CI run", badRun, 500, "STORED_CLAIM_MALFORMED", false},
		{"bad credential_id", badCredentialID, 500, "STORED_CLAIM_MALFORMED", false},
		{"bad operator", badOperator, 500, "STORED_CLAIM_MALFORMED", false},
		{"bad credential_created_at", badTime, 500, "STORED_CLAIM_MALFORMED", false},
		{"personless", personless, 200, "", true}, {"narrowed", narrowed, 200, "", true},
		{"machine operator", machine.token.AccessToken, 200, "", true},
		{"ended credential", ended, 200, "", false}, {"ended subject", endedSubject, 200, "", false},
		{"signed unknown", unknown, 200, "", false}, {"forged", served + "x", 200, "", false},
		{"unsigned", "not-issued", 200, "", false}, {"empty token", "", 200, "", false},
		{"refresh", machine.token.RefreshToken, 200, "", false},
		{"held operator", operatorHeld, 200, "", true},
		{"uncheckable operator", operatorUncheckable, 503, "HOLD_UNCHECKABLE", false},
	}
	tokens := make([]string, len(rows))
	for i, row := range rows {
		tokens[i] = row.token
	}
	sent := time.Now()
	results := batchResults(t, batchCall(t, b.testServer, tokens), len(tokens))
	answeredAt := time.Now()
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			// Scalar rejects an absent form token before provider validation. The batch accepts
			// empty strings as tokens the broker never issued, as the provider itself does.
			if row.token == "" {
				if results[i].Answer == nil || !reflect.DeepEqual(*results[i].Answer, oauthwire.Introspection{}) {
					t.Fatal("empty token did not produce the inactive answer")
				}
				return
			}
			status, single, refusal := b.introspectAs(t, row.token)
			if status != row.status || refusal.Code != row.code {
				t.Fatalf("scalar fixture = %d %s, want %d %s", status, refusal.Code, row.status, row.code)
			}
			item := results[i]
			if row.status != http.StatusOK {
				if item.Answer != nil || item.Error == nil || item.Error.Status != status || item.Error.Code != refusal.Code || item.Error.Message != refusal.Error {
					t.Fatalf("batch error = %+v, want scalar %d %s with the same safe message", item, status, refusal.Code)
				}
				return
			}
			if item.Answer == nil || item.Answer.Active != row.active {
				t.Fatalf("batch position lost its expected active=%t answer", row.active)
			}
			ciphertest.RequireValidFor(t, *item.Answer, sent, answeredAt)
			if !reflect.DeepEqual(*item.Answer, single) {
				t.Fatalf("batch answer = %+v, scalar = %+v", *item.Answer, single)
			}
		})
	}
	if !results[1].Answer.Held || results[2].Answer.NotHeldUntil != oauthwire.NotHeldUntilPassed ||
		results[2].Answer.ValidFor == nil || *results[2].Answer.ValidFor != 0 {
		t.Fatal("held or deadline-passed scalar fields were lost")
	}
	if *results[11].Answer.ValidFor != 0 {
		t.Fatal("unknown expiry granted positive validity")
	}
	// Caller refusals are whole-request and happen before body parsing.
	for _, row := range []struct {
		bearer string
		status int
	}{
		{"", http.StatusUnauthorized},
		{b.accountToken(t, "system:serviceaccount:example-ns:unlisted", "", time.Hour), http.StatusForbidden},
		{b.accountToken(t, "system:serviceaccount:example-ns:batch-review", "", time.Hour), http.StatusForbidden},
	} {
		got := send(t, http.DefaultClient, request(t, http.MethodPost, b.URL+introspectionBatchPath, strings.NewReader("not JSON"),
			map[string]string{"Authorization": "Bearer " + row.bearer}))
		if got.status != row.status || decode[map[string]json.RawMessage](t, got.body)["results"] != nil {
			t.Fatalf("caller refusal = %d %s, want whole-request %d", got.status, got.body, row.status)
		}
	}
	listener := b.accountToken(t, "system:serviceaccount:example-ns:batch-listener", "", time.Hour)
	listenerAnswer := send(t, http.DefaultClient, request(t, http.MethodPost, b.URL+introspectionBatchPath,
		strings.NewReader(`{"tokens":["unknown"]}`), map[string]string{"Authorization": "Bearer " + listener, "Content-Type": "application/json"}))
	batchResults(t, listenerAnswer, 1)
}

// excessBatchBody fails if the reader consumes anything after the opening quote of token 50,001.
// Its prefix is not EOF. A decoder that reads the array whole must ask for the missing remainder.
type excessBatchBody struct {
	prefix        *strings.Reader
	readRemainder bool
}

func (b *excessBatchBody) Read(p []byte) (int, error) {
	if b.prefix.Len() != 0 {
		return b.prefix.Read(p)
	}
	b.readRemainder = true
	return 0, errors.New("the unread remainder was consumed")
}

func TestTheBatchBodyStopsAtItsFirstExcessToken(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	body := &excessBatchBody{prefix: strings.NewReader(`{"tokens":[` + strings.Repeat(`"",`, oauthwire.MaxIntrospectionBatchTokens) + `"`)}
	r := httptest.NewRequestWithContext(testwait.Context(t), http.MethodPost, introspectionBatchPath, body)
	r.Header.Set("Authorization", "Bearer "+ts.uiToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	ts.handler.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || decode[wireError](t, w.Body.Bytes()).Code != "INVALID_REQUEST" || body.readRemainder {
		t.Fatalf("excess token = %d %s, read remainder=%t, want 400 before reading its remainder", w.Code, w.Body.String(), body.readRemainder)
	}
}

func TestABatchLogsTheHoldUncheckableCauseOnce(t *testing.T) {
	// Not parallel: captures the process-wide default logger.
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	b := newBatchBroker(t, true)
	b.account.refused.Store(true)
	first := b.mint(t, "uncheckable-log-1", servedBob, nil)
	second := b.mint(t, "uncheckable-log-2", heldAda, nil)
	results := batchResults(t, batchCall(t, b.testServer, []string{first, second}), 2)
	for i, item := range results {
		if item.Error == nil || item.Error.Status != http.StatusServiceUnavailable || item.Error.Code != hold.CodeUncheckable {
			t.Fatalf("result[%d] = %+v, want 503 %s", i, item, hold.CodeUncheckable)
		}
	}
	var holdLogs []slog.Record
	for _, rec := range capture.Records() {
		if rec.Level != slog.LevelError {
			continue
		}
		var code string
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "code" {
				code = a.Value.String()
			}
			return true
		})
		if code == hold.CodeUncheckable {
			holdLogs = append(holdLogs, rec)
		}
	}
	if len(holdLogs) != 1 {
		t.Fatalf("logged %d %s error records, want 1", len(holdLogs), hold.CodeUncheckable)
	}
	attrs := map[string]string{}
	holdLogs[0].Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	if attrs["person"] != servedBob {
		t.Errorf("logged person = %q, want %q", attrs["person"], servedBob)
	}
	if attrs["error"] == "" {
		t.Fatalf("logged error is empty, want the underlying Verdict.Err cause")
	}
	for i, item := range results {
		if strings.Contains(item.Error.Message, attrs["error"]) {
			t.Errorf("result[%d] public message %q contains the logged cause %q", i, item.Error.Message, attrs["error"])
		}
	}

	for i, token := range []string{first, second} {
		_, err := b.deps.OAuth.IntrospectAs(testwait.Context(t), token, inCluster(listenerAccount))
		var uncheckable *oauth.HoldUncheckableError
		if !errors.As(err, &uncheckable) || uncheckable.Verdict.Err == nil || uncheckable.Verdict.Err.Error() == "" {
			t.Fatalf("provider result[%d] = %v, want HoldUncheckableError with a nonempty underlying cause", i, err)
		}
		cause := uncheckable.Verdict.Err.Error()
		if strings.Contains(results[i].Error.Message, cause) {
			t.Errorf("result[%d] public message %q contains its underlying cause %q", i, results[i].Error.Message, cause)
		}
	}
}
