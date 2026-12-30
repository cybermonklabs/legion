package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBrokerStartupLastOnRequiresBothCompleteStreamsButKnownRenewalDoesNotWait(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	settings := h.settings(t)
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	const known = "startup-known"
	f.registers(t, account, "known-pod", known)
	key := newKey(t)
	status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "known-pod", nil), oauthwire.SubjectTokenTypeKubernetes, known), key)
	if status != 200 {
		t.Fatalf("known=%d %v", status, body)
	}
	var asked atomic.Bool
	var mode atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(true)
		if mode.Load() == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var batch oauthwire.NumberedUses
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
			return
		}
		last := batch.After
		if n := len(batch.Uses); n > 0 {
			last = batch.Uses[n-1].Number
		}
		on, complete, ownNewest := true, mode.Load() == 2, int64(100)
		if complete {
			ownNewest = batch.OwnNewest
		}
		_ = json.NewEncoder(w).Encode(oauthwire.UseConfirmation{Confirmed: last, EffectiveOn: &on, BrokerNewest: batch.BrokerNewest,
			OwnNewest: ownNewest, OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{}, SessionsToSeal: []string{},
			BrokerComplete: last == batch.BrokerNewest, OwnComplete: complete, SealsComplete: complete, ConfirmedOwn: []int64{}, MissingOwn: []int64{}})
	}))
	defer server.Close()
	second := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		copy := *settings
		copy.URL, copy.HTTP, copy.Metrics = server.URL, server.Client(), metrics.New()
		c.Uses = &copy
	})
	status, _, body = second.post(t, "/token", exchangeForm(f.podToken(t, "known-pod", nil), oauthwire.SubjectTokenTypeKubernetes, known), key)
	if status != 200 || asked.Load() {
		t.Fatalf("known startup renewal=%d %v asked=%t", status, body, asked.Load())
	}
	if err := second.provider.SendSessionUses(t.Context()); err == nil {
		t.Fatal("partial startup answer ended the exchange")
	}
	mode.Store(1)
	f.registers(t, account, "new-startup-pod", "startup-new")
	form := func() url.Values {
		return exchangeForm(f.podToken(t, "new-startup-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "startup-new")
	}
	freshKey := newKey(t)
	status, _, body = second.post(t, "/token", form(), freshKey)
	if status != 503 || body["error"] != "temporarily_unavailable" {
		t.Fatalf("new use after partial startup=%d %v", status, body)
	}
	mode.Store(2)
	if err := second.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, _, body = second.post(t, "/token", form(), freshKey)
	if status != 200 {
		t.Fatalf("new use after complete startup=%d %v", status, body)
	}
}

func TestKeptGrantRemintUsesNoDispatchAndKeepsItsRecordedAuthority(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	f := newResultsFixture(t, func(c *oauth.Config) { c.Uses = h.settings(t) })
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	held := f.exchanged(t, askingForThePlaceholder(f.resultRunForm(t, "7")), newKey(t))
	grant := f.grantOf(t, held)
	var beforeRows int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts`).Scan(&beforeRows); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	before := len(h.batches)
	h.blocked = true
	h.mu.Unlock()
	if token, err := f.provider.MintGrantToken(t.Context(), grant, "proxy-key"); err != nil || token == "" {
		t.Fatalf("remint token=%t err=%v", token != "", err)
	}
	h.mu.Lock()
	after := len(h.batches)
	h.mu.Unlock()
	if after != before {
		t.Fatalf("kept grant made %d Dispatch calls", after-before)
	}
	var afterRows int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts`).Scan(&afterRows); err != nil || afterRows != beforeRows {
		t.Fatalf("unchanged grant appended use: %d -> %d %v", beforeRows, afterRows, err)
	}
}

func TestTwoBrokersLaterPageCannotIssueBeforeEarlierCommittedUse(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	f := usesFixture(t, h)
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.Background())
	claims := oauthwire.Claims{Session: "ordered-brokers", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}
	use := oauthstore.CredentialUse("account:first", claims)
	if _, err := f.store.RecordUse(oauthstore.WithTx(t.Context(), first), use); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := oauthstore.New(f.pool).RecordUse(t.Context(), oauthstore.CredentialUse("account:second", claims))
		done <- err
	}()
	storetest.AwaitLockWaiters(t, f.pool, first, 1)
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "other broker append", done); err != nil {
		t.Fatal(err)
	}
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	found := false
	for _, batch := range h.batches {
		var uses []oauthwire.NumberedUse
		for _, use := range batch.Uses {
			if use.Kind == oauthwire.UseRecord && use.Session == claims.Session {
				uses = append(uses, use)
			}
		}
		if len(uses) == 2 {
			found = uses[0].Number < uses[1].Number && *uses[0].Principal == "account:first" && *uses[1].Principal == "account:second"
		}
	}
	if !found {
		t.Fatal("sender omitted earlier committed use")
	}
}
