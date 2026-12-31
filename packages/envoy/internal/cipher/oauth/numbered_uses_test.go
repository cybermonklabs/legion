package oauth_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type usesHTTP struct {
	mu      sync.Mutex
	blocked bool
	on      bool
	status  int
	answers []string
	resets  int
	gate    chan struct{}
	batches []oauthwire.NumberedUses
	arrived chan struct{}
	server  *httptest.Server
	account string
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
		blocked, on, status, gate, body := h.blocked, h.on, h.status, h.gate, ""
		if len(h.answers) != 0 {
			body = h.answers[len(h.batches)%len(h.answers)]
		}
		reset := h.resets > 0
		if reset {
			h.resets--
		}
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
		if gate != nil {
			<-gate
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
		complete := last == batch.BrokerNewest && !reset
		if reset {
			last = 0
		}
		confirmed := slices.Clone(batch.HeldOwn)
		if confirmed == nil {
			confirmed = []int64{}
		}
		_ = json.NewEncoder(w).Encode(oauthwire.UseConfirmation{
			Confirmed: last, Reset: reset, EffectiveOn: &on, OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{},
			SessionsToSeal: []string{}, OwnNewest: batch.OwnNewest, BrokerNewest: batch.BrokerNewest,
			BrokerComplete: complete, OwnComplete: true, SealsComplete: true,
			ConfirmedOwn: confirmed, MissingOwn: []int64{},
		})
	}))
	t.Cleanup(h.server.Close)
	return h
}

func (h *usesHTTP) settings(t *testing.T) *oauth.UseSettings {
	t.Helper()
	h.account = filepath.Join(t.TempDir(), "account")
	if err := os.WriteFile(h.account, []byte("test-account\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", h.account)
	account.TTL = 0
	return &oauth.UseSettings{URL: h.server.URL, Account: account, HTTP: h.server.Client(), Metrics: metrics.New()}
}

func usesFixture(t *testing.T, h *usesHTTP) *exchangeFixture {
	t.Helper()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = h.settings(t) })
	f.store.SetSessionPairs([][2]string{{f.config.Registry.PodPrincipal(account), f.config.Registry.PodPrincipal(otherAccount)}})
	return f
}

func (h *usesHTTP) answersWith(status int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = status
}

func (h *usesHTTP) messages() []oauthwire.NumberedUses {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.batches)
}

func (f *exchangeFixture) sendsUses(t *testing.T) {
	t.Helper()
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *exchangeFixture) sealsSession(t *testing.T, session string) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `insert into oauth_pending_seals(session_sha256,session) values(sha256(convert_to($1,'UTF8')),$1)`, session); err != nil {
		t.Fatal(err)
	}
	f.sendsUses(t)
}

func (f *exchangeFixture) podAsks(t *testing.T, of, uid, session string) (int, map[string]any) {
	t.Helper()
	return f.exchange(t, exchangeForm(f.podTokenOf(t, of, uid), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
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

func TestWithTheRulesOffACredentialDoesNotWaitForDispatch(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.blocked = true
	settings := h.settings(t)
	settings.Clock = clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	const session = "22222222-2222-7222-8222-222222222222"
	f.registers(t, account, "public-pod", session)
	if status, body := f.podAsks(t, account, "public-pod", session); status != http.StatusOK {
		t.Fatalf("a credential while Dispatch hangs and no time passes = %d %v", status, body)
	}
	if sent := h.messages(); len(sent) != 0 {
		t.Fatalf("the credential's request sent %d messages", len(sent))
	}
	f.provider.NumberSessionUses(t.Context())
	var fallback, seals int
	if err := f.pool.QueryRow(t.Context(), `select count(*) filter(where kind='issued_without_yes'),count(*) filter(where kind='sealed') from oauth_token_facts`).Scan(&fallback, &seals); err != nil || fallback != 1 || seals != 0 {
		t.Fatalf("fallback=%d seals=%d err=%v", fallback, seals, err)
	}
}

func TestADispatchThatRefusesTheBrokersAccountIsAMissingYes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		breaks func(*testing.T, *usesHTTP)
	}{
		{"401", func(_ *testing.T, h *usesHTTP) { h.answersWith(http.StatusUnauthorized) }},
		{"403", func(_ *testing.T, h *usesHTTP) { h.answersWith(http.StatusForbidden) }},
		{"no token file", func(t *testing.T, h *usesHTTP) {
			if err := os.Remove(h.account); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newUsesHTTP(t)
			h.on = true
			f := usesFixture(t, h)
			f.sendsUses(t)
			f.sealsSession(t, "sealed-session")
			f.registers(t, account, "sealed-pod", "sealed-session")
			f.registers(t, account, "open-pod", "open-session")
			c.breaks(t, h)
			if status, body := f.podAsks(t, account, "open-pod", "open-session"); status != http.StatusOK || body["access_token"] == nil {
				t.Errorf("a session that is not sealed = %d %v, want its credential", status, body)
			}
			if status, body := f.podAsks(t, account, "sealed-pod", "sealed-session"); status != http.StatusServiceUnavailable || body["error"] != "temporarily_unavailable" || body["access_token"] != nil {
				t.Errorf("a new use of a sealed session = %d %v, want 503 temporarily_unavailable", status, body)
			}
		})
	}
}

func TestARefusedTradeLeavesNoUseOnTheSessionItAskedFor(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = h.settings(t) })
	const session = "victim-session"
	f.registers(t, account, "victim-pod", session)
	f.registers(t, account, "malformed-pod", "malformed-session")
	malformed := func(name, value string) func() (int, map[string]any) {
		return func() (int, map[string]any) {
			form := exchangeForm(f.podToken(t, "malformed-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "malformed-session")
			form.Set(name, value)
			return f.exchange(t, form, newKey(t))
		}
	}
	if status, body := f.podAsks(t, account, "victim-pod", session); status != http.StatusOK {
		t.Fatalf("the session's own pod = %d %v", status, body)
	}
	rows := func() (count int) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `select (select count(*) from oauth_token_facts)+(select count(*) from oauth_unnumbered_uses)`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := rows()
	for _, c := range []struct {
		name, refusal string
		asks          func() (int, map[string]any)
	}{
		{"a pod that no registration names", "invalid_grant", func() (int, map[string]any) { return f.podAsks(t, otherAccount, "stranger-pod", session) }},
		{"a workflow run, whose account does not hold the name", "invalid_grant", func() (int, map[string]any) {
			return f.exchange(t, exchangeForm(f.workflowToken(t, "7", nil), oauthwire.SubjectTokenTypeGitHub, session), newKey(t))
		}},
		{"a pod that asks for its launcher credential in another word", "invalid_request", malformed(oauthwire.FormLauncherCredential, "perhaps")},
		{"a pod that asks for the proxy placeholder", "invalid_request", malformed("requested_token_type", oauthwire.TokenTypeProxyPlaceholder)},
	} {
		if status, body := c.asks(); status != http.StatusBadRequest || body["error"] != c.refusal {
			t.Fatalf("%s = %d %v, want 400 %s", c.name, status, body, c.refusal)
		}
		if after := rows(); after != before {
			t.Errorf("%s left %d rows of the record, want %d", c.name, after, before)
		}
	}
	f.sendsUses(t)
	var told []string
	for _, message := range h.messages() {
		for _, use := range message.Uses {
			if use.Kind == oauthwire.UseRecord {
				told = append(told, use.Session+" by "+*use.Principal)
			}
		}
	}
	if want := []string{session + " by " + f.config.Registry.PodPrincipal(account)}; !slices.Equal(told, want) {
		t.Errorf("Dispatch was told of the uses %q, want %q", told, want)
	}
}

func TestAnotherSessionGetsItsCredentialAfterAHolderOfTheRecordsLockStops(t *testing.T) {
	t.Parallel()
	for _, serversOwn := range []string{"0", "1d"} {
		t.Run("the server ends an idle transaction after "+serversOwn, func(t *testing.T) {
			t.Parallel()
			f := newExchangeFixture(t, func(*oauth.Config) {})
			var database string
			if err := f.pool.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(t.Context(), `alter database `+pgx.Identifier{database}.Sanitize()+` set idle_in_transaction_session_timeout='`+serversOwn+`'`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(t.Context(), `update oauth_token_facts_delivery set effective_on=true`); err != nil {
				t.Fatal(err)
			}
			broker := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = f.config })
			stopped, err := broker.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer stopped.Rollback(context.Background())
			if _, err := stopped.Exec(t.Context(), `select append_oauth_use('{"kind":"sealed","session":"stopped"}')`); err != nil {
				t.Fatal(err)
			}
			f.registers(t, account, "waiting-pod", "waiting-session")
			impatient := newFixtureOn(t, withParameter(t, f.dsn, "lock_timeout", "100"), func(c *oauth.Config) { c.Exchange = f.config })
			form := exchangeForm(f.podToken(t, "waiting-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "waiting-session")
			status, _, body := impatient.post(t, "/token", form, newKey(t))
			if says, _ := body["error_description"].(string); status != http.StatusServiceUnavailable || !strings.Contains(says, "record of session uses did not answer in time") {
				t.Fatalf("a request whose own limit is shorter than the stop = %d %v, want 503 that names the record", status, body)
			}
			form = exchangeForm(f.podToken(t, "waiting-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "waiting-session")
			if status, _, body := broker.post(t, "/token", form, newKey(t)); status != http.StatusOK {
				t.Fatalf("another session beside a transaction that holds the lock and stopped = %d %v", status, body)
			}
			if err := stopped.Commit(t.Context()); err == nil {
				t.Fatal("the stopped transaction committed after another took its lock")
			}
		})
	}
}

func withParameter(t *testing.T, dsn, name, value string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set(name, value)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func TestACredentialThatAddsNoRowWakesNoSender(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		confirmed bool
		empty     int
	}{{"a renewal of a confirmed use", true, 1}, {"a renewal of an unconfirmed use with the rules off", false, 0}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newUsesHTTP(t)
			f := usesFixture(t, h)
			f.registers(t, account, "renewing-pod", "renewing-session")
			if status, body := f.podAsks(t, account, "renewing-pod", "renewing-session"); status != http.StatusOK {
				t.Fatalf("the first credential = %d %v", status, body)
			}
			if c.confirmed {
				f.sendsUses(t)
			}
			clk := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
			broker := newFixtureOn(t, f.dsn, func(config *oauth.Config) {
				config.Exchange, config.Uses = f.config, h.settings(t)
				config.Uses.Clock = clk
			})
			asks := func(uid, session string) {
				t.Helper()
				form := exchangeForm(f.podToken(t, uid, nil), oauthwire.SubjectTokenTypeKubernetes, session)
				if status, _, body := broker.post(t, "/token", form, newKey(t)); status != http.StatusOK {
					t.Fatalf("a credential of %s = %d %v", session, status, body)
				}
			}
			for range 3 {
				asks("renewing-pod", "renewing-session")
			}
			before := len(h.messages())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan struct{})
			go func() { defer close(ended); broker.provider.RunSessionUses(ctx) }()
			clk.AwaitArmedAt(t, "the sender's next interval", clk.Now().Add(5*time.Second))
			f.registers(t, account, "new-pod", "new-session")
			asks("new-pod", "new-session")
			clk.AwaitArmedAt(t, "the next numbering", clk.Now().Add(time.Second))
			clk.Advance(time.Second)
			empty := 0
			testwait.Until(t, "the message with the new use", func() (sent int, told bool) {
				messages := h.messages()[before:]
				empty = 0
				for _, message := range messages {
					if len(message.Uses) == 0 {
						empty++
					}
					told = told || slices.ContainsFunc(message.Uses, func(use oauthwire.NumberedUse) bool { return use.Session == "new-session" })
				}
				return len(messages), told
			})
			cancel()
			testwait.Receive(t, "the sender's end", ended)
			if empty != c.empty {
				t.Errorf("the sender sent %d messages without a row, want the %d of its start alone: a renewal has nothing to tell", empty, c.empty)
			}
		})
	}
}

func TestAWaitingUseThatAnotherMessageConfirmedSendsNone(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	f := usesFixture(t, h)
	f.sendsUses(t)
	before := len(h.messages())
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.mu.Unlock()
	const sessions = 6
	answered := make(chan int, sessions)
	asks := func(i int) {
		session := fmt.Sprintf("started-together-%d", i)
		f.registers(t, account, session+"-pod", session)
		form, key := exchangeForm(f.podToken(t, session+"-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t)
		go func() { status, _, _ := f.post(t, "/token", form, key); answered <- status }()
	}
	for len(h.arrived) != 0 {
		<-h.arrived
	}
	asks(0)
	testwait.Receive(t, "the first use's message", h.arrived)
	for i := 1; i < sessions; i++ {
		asks(i)
	}
	testwait.Until(t, "every use recorded", func() (recorded int, all bool) {
		if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind='use' and session like 'started-together-%'`).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded, recorded == sessions
	})
	close(gate)
	for range sessions {
		if status := testwait.Receive(t, "a credential", answered); status != http.StatusOK {
			t.Errorf("one of the sessions got %d", status)
		}
	}
	if sent := len(h.messages()) - before; sent != 2 {
		t.Errorf("%d uses at once took %d messages, want 2: the first one's, and one for the rest", sessions, sent)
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
	f.provider.NumberSessionUses(t.Context())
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
			h.answers = []string{body}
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

func TestAnExchangeThatMakesNoProgressEndsAndIsLogged(t *testing.T) {
	t.Parallel()
	asksFor := func(number string) string {
		return `{"confirmed":0,"reset":false,"effective_on":false,"row_rules_since":null,"own_uses":[],"own_newest":0,"broker_uses":[],"broker_newest":0,"sessions_to_seal":[],"seal_cursor":"","broker_complete":true,"own_complete":true,"seals_complete":true,"confirmed_own":[],"missing_own":[` + number + `]}`
	}
	for _, c := range []struct {
		name    string
		answers []string
		sent    int
	}{
		{"the same question again", []string{asksFor("77")}, 2},
		{"two questions in turn", []string{asksFor("77"), asksFor("78")}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newUsesHTTP(t)
			h.answers = c.answers
			recorder := &logtest.Recorder{}
			settings := h.settings(t)
			settings.Log = slog.New(recorder)
			f := newExchangeFixture(t, func(config *oauth.Config) { config.Uses = settings })
			if err := f.provider.SendSessionUses(t.Context()); err == nil {
				t.Fatal("an unresolved question counted as completion")
			}
			sent := h.messages()
			if len(sent) != c.sent || !slices.Equal(sent[1].NotHeldOwn, []int64{77}) {
				t.Errorf("the exchange sent %d messages, want %d with the proof for 77 in the second", len(sent), c.sent)
			}
			if got, want := messagesOf(recorder), []string{"broker: sending the session uses to Dispatch makes no progress"}; !slices.Equal(got, want) {
				t.Errorf("the exchange logged %q, want %q", got, want)
			}
		})
	}
}

func TestANewUseAfterAFailedMessageWaitsForTheNextInterval(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.status = http.StatusNotFound
	clk := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	settings := h.settings(t)
	settings.Clock = clk
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); f.provider.RunSessionUses(ctx) }()
	interval := clk.Now().Add(5 * time.Second)
	onlyTheTimersWait := func(what string) {
		t.Helper()
		due := []time.Time{clk.Now().Add(time.Second), interval}
		clk.AwaitArmedWhere(t, what, func(armed []time.Time) bool { return slices.EqualFunc(armed, due, time.Time.Equal) })
	}
	onlyTheTimersWait("the first message to fail")
	f.registers(t, account, "off-pod", "off-session")
	if status, body := f.podAsks(t, account, "off-pod", "off-session"); status != http.StatusOK {
		t.Fatalf("a credential with the rules off = %d %v", status, body)
	}
	for range 10 {
		clk.Advance(time.Second)
		if clk.Now().Equal(interval) {
			interval = interval.Add(5 * time.Second)
		}
		onlyTheTimersWait("each message to fail")
	}
	if sent := len(h.messages()); sent != 3 {
		t.Errorf("a start and two intervals sent %d messages, want 3", sent)
	}
	cancel()
	testwait.Receive(t, "the sender's end", done)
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
