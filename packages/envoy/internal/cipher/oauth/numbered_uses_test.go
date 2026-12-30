package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type usesHTTP struct {
	mu      sync.Mutex
	blocked bool
	on      bool
	status  int
	raw     string
	batches []oauthwire.NumberedUses
	arrived chan struct{}
	server  *httptest.Server
}

func newUsesHTTP(t *testing.T) *usesHTTP {
	t.Helper()
	h := &usesHTTP{arrived: make(chan struct{}, 100)}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != oauthwire.NumberedUsesPath || r.Header.Get("Authorization") != "Bearer test-account" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		batch, err := oauthwire.DecodeNumberedUses(raw)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		h.mu.Lock()
		blocked, on, status, body := h.blocked, h.on, h.status, h.raw
		h.batches = append(h.batches, batch)
		h.mu.Unlock()
		select {
		case h.arrived <- struct{}{}:
		default:
		}
		if blocked {
			<-r.Context().Done()
			return
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		if body != "" {
			_, _ = w.Write([]byte(body))
			return
		}
		last := batch.After
		if n := len(batch.Uses); n > 0 {
			last = batch.Uses[n-1].Number
		}
		confirmed := slices.Clone(batch.HeldOwn)
		if confirmed == nil {
			confirmed = []int64{}
		}
		_ = json.NewEncoder(w).Encode(oauthwire.UseConfirmation{
			Confirmed: last, EffectiveOn: &on, OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{},
			SessionsToSeal: []string{}, OwnNewest: batch.OwnNewest, BrokerNewest: batch.BrokerNewest,
			BrokerComplete: true, OwnComplete: true, SealsComplete: true,
			NotHeldOwn: []int64{}, ConfirmedOwn: confirmed, MissingOwn: []int64{},
		})
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *usesHTTP) settings(t *testing.T) *oauth.UseSettings {
	t.Helper()
	file := filepath.Join(t.TempDir(), "account")
	if err := os.WriteFile(file, []byte("test-account\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &oauth.UseSettings{URL: h.server.URL, Account: ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", file), HTTP: h.server.Client(), Metrics: metrics.New()}
}

func usesFixture(t *testing.T, h *usesHTTP) *exchangeFixture {
	t.Helper()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = h.settings(t) })
	f.store.SetSessionPairs([][2]string{{f.config.Registry.PodPrincipal(account), f.config.Registry.PodPrincipal(otherAccount)}})
	return f
}

func TestTheBrokerTellsAUseBeforeItIssuesTheCredential(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	f := usesFixture(t, h)
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	const session = "11111111-1111-7111-8111-111111111111"
	f.registers(t, account, "first-pod", session)
	key := newKey(t)
	status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "first-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), key)
	if status != 200 {
		t.Fatalf("issue=%d %v", status, body)
	}
	var yes, fallback int
	if err := f.pool.QueryRow(t.Context(), `select count(*) filter(where kind='issued_with_yes'),count(*) filter(where kind='issued_without_yes') from oauth_token_facts`).Scan(&yes, &fallback); err != nil || yes != 1 || fallback != 0 {
		t.Fatalf("yes=%d fallback=%d err=%v", yes, fallback, err)
	}
	h.mu.Lock()
	sent := len(h.batches)
	h.blocked = true
	h.mu.Unlock()
	status, _, body = f.post(t, "/token", exchangeForm(f.podToken(t, "first-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), key)
	if status != 200 {
		t.Fatalf("known renewal=%d %v", status, body)
	}
	h.mu.Lock()
	after := len(h.batches)
	h.mu.Unlock()
	if after != sent {
		t.Fatalf("known renewal made %d HTTP calls", after-sent)
	}
}

func TestKnownPublicIssuanceDoesNotWaitForDispatch(t *testing.T) {
	t.Parallel()
	baseline := newExchangeFixture(t, func(*oauth.Config) {})
	baseline.registers(t, account, "baseline-pod", "public-baseline")
	started := time.Now()
	status, _, body := baseline.post(t, "/token", exchangeForm(baseline.podToken(t, "baseline-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "public-baseline"), newKey(t))
	if status != 200 {
		t.Fatalf("baseline=%d %v", status, body)
	}
	base := time.Since(started)
	h := newUsesHTTP(t)
	h.blocked = true
	f := usesFixture(t, h)
	const session = "22222222-2222-7222-8222-222222222222"
	f.registers(t, account, "public-pod", session)
	started = time.Now()
	status, _, body = f.post(t, "/token", exchangeForm(f.podToken(t, "public-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
	if status != 200 || time.Since(started)-base >= time.Second {
		t.Fatalf("public issue=%d %v extra=%s", status, body, time.Since(started)-base)
	}
	var fallback, seals int
	if err := f.pool.QueryRow(t.Context(), `select count(*) filter(where kind='issued_without_yes'),count(*) filter(where kind='sealed') from oauth_token_facts`).Scan(&fallback, &seals); err != nil || fallback != 1 || seals != 0 {
		t.Fatalf("fallback=%d seals=%d err=%v", fallback, seals, err)
	}
}

func TestNewSealedUseRefusesAndUnsealedSessionGetsTwoCredentials(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	f := usesFixture(t, h)
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.status = http.StatusServiceUnavailable
	h.mu.Unlock()
	const session = "33333333-3333-7333-8333-333333333333"
	key := newKey(t)
	for i, of := range []string{account, otherAccount} {
		uid := []string{"new-pod-one", "new-pod-two"}[i]
		f.registers(t, of, uid, session)
		status, _, body := f.post(t, "/token", exchangeForm(f.podTokenOf(t, of, uid), oauthwire.SubjectTokenTypeKubernetes, session), key)
		if status != 200 {
			t.Fatalf("unsealed credential %d=%d %v", i, status, body)
		}
	}
	h.mu.Lock()
	h.status = 0
	h.mu.Unlock()
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `insert into oauth_pending_seals(session_sha256,session) values(sha256(convert_to('sealed-new','UTF8')),'sealed-new')`); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.status = http.StatusServiceUnavailable
	h.mu.Unlock()
	f.registers(t, account, "sealed-pod", "sealed-new")
	for range 2 {
		status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "sealed-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "sealed-new"), newKey(t))
		if status != http.StatusServiceUnavailable || body["error"] != "temporarily_unavailable" || body["access_token"] != nil {
			t.Fatalf("sealed new=%d %v", status, body)
		}
	}
}

func TestRulesOffCostClockDoesNotDelayCredentialAndConfirmsSameUse(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	h := newUsesHTTP(t)
	settings := h.settings(t)
	settings.Clock = clk
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	const session = "44444444-4444-7444-8444-444444444444"
	if _, err := f.pool.Exec(t.Context(), `insert into oauth_pending_seals(session_sha256,session) values(sha256(convert_to($1,'UTF8')),$1)`, session); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.blocked = true
	h.mu.Unlock()
	f.registers(t, account, "cost-pod", session)
	status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "cost-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
	if status != 200 {
		t.Fatalf("issue=%d %v", status, body)
	}
	clk.Advance(2 * time.Second)
	if err := f.provider.MeasureSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.blocked = false
	h.mu.Unlock()
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.MeasureSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	settings.Metrics.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	text := recorder.Body.String()
	for _, want := range []string{`broker_session_use_sealed_new_total{added="project",status="would_refuse"} 1`, `broker_session_use_confirmation_seconds_count 1`, `broker_session_use_confirmation_seconds_sum 2`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing metric %s\n%s", want, text)
		}
	}
}

func TestSessionUseSenderEveryProcessRunsAfterFiveSeconds(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	clk := clocktest.New(time.Now())
	f := newExchangeFixture(t, func(c *oauth.Config) { settings := h.settings(t); settings.Clock = clk; c.Uses = settings })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); f.provider.RunSessionUses(ctx) }()
	testwait.Receive(t, "startup sender", h.arrived)
	clk.AwaitArmedAt(t, "five second sender", clk.Now().Add(5*time.Second))
	clk.Advance(5 * time.Second)
	testwait.Receive(t, "periodic sender", h.arrived)
	cancel()
	testwait.Receive(t, "sender stop", done)
}

func TestSessionUseStrictHttpErrorsNeverConfirmOrSeal(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{}`, `{"confirmed":100}`, `null`, `{"reset":true}`, `{"confirmed":0} trailing`} {
		t.Run(body, func(t *testing.T) {
			h := newUsesHTTP(t)
			h.raw = body
			f := usesFixture(t, h)
			if err := f.provider.SendSessionUses(t.Context()); err == nil {
				t.Fatal("malformed answer accepted")
			}
			var confirmed int64
			if err := f.pool.QueryRow(t.Context(), `select confirmed from oauth_token_facts_delivery`).Scan(&confirmed); err != nil || confirmed != 0 {
				t.Fatalf("confirmed=%d %v", confirmed, err)
			}
		})
	}
	for _, status := range []int{401, 403, 500, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := newUsesHTTP(t)
			h.status = status
			f := usesFixture(t, h)
			if err := f.provider.SendSessionUses(t.Context()); err == nil {
				t.Fatal("non-200 answer accepted")
			}
		})
	}
}

func TestSenderStopsRepeatedMissingProofWithoutHotLoop(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.raw = `{"confirmed":0,"reset":false,"effective_on":false,"row_rules_since":null,"own_uses":[],"own_newest":0,"own_project_newest":0,"broker_uses":[],"broker_newest":0,"sessions_to_seal":[],"seal_cursor":"","broker_complete":true,"own_complete":true,"seals_complete":true,"not_held_own":[],"confirmed_own":[],"missing_own":[77]}`
	f := usesFixture(t, h)
	if err := f.provider.SendSessionUses(t.Context()); err == nil {
		t.Fatal("unresolved proof counted as completion")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.batches) != 2 || !slices.Equal(h.batches[1].NotHeldOwn, []int64{77}) {
		t.Fatalf("unchanged proof exchange sent %d requests", len(h.batches))
	}
}

func TestSealedNewUseWaitIsBoundedByMovableTwoSecondClock(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	h := newUsesHTTP(t)
	h.on = true
	settings := h.settings(t)
	settings.Clock = clk
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	const session = "sealed-wait"
	if _, err := f.pool.Exec(t.Context(), `insert into oauth_pending_seals(session_sha256,session) values(sha256(convert_to($1,'UTF8')),$1)`, session); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.blocked = true
	h.mu.Unlock()
	f.registers(t, account, "sealed-wait-pod", session)
	form := exchangeForm(f.podToken(t, "sealed-wait-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session)
	key := newKey(t)
	answered := make(chan int, 1)
	go func() { status, _, _ := f.post(t, "/token", form, key); answered <- status }()
	clk.AwaitArmedAt(t, "credential use deadline", clk.Now().Add(2*time.Second))
	clk.Advance(2 * time.Second)
	if status := testwait.Receive(t, "sealed use refusal", answered); status != http.StatusServiceUnavailable {
		t.Fatalf("sealed use=%d, want 503", status)
	}
}
