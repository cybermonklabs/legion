package oauth_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestConfirmedCredentialDoesNotWaitForAnotherSenderPage(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	h.on = true
	f := usesFixture(t, h)
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	const session = "own-confirmation"
	f.registers(t, account, "own-confirmation-pod", session)
	h.mu.Lock()
	before := len(h.batches)
	h.mu.Unlock()
	status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "own-confirmation-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
	if status != http.StatusOK {
		t.Fatalf("credential=%d %v", status, body)
	}
	h.mu.Lock()
	sent := len(h.batches) - before
	h.mu.Unlock()
	if sent != 1 {
		t.Fatalf("credential drained %d sender pages, want only its confirmation", sent)
	}
	var unsent int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts f where f.number>(select confirmed from oauth_token_facts_delivery)`).Scan(&unsent); err != nil || unsent == 0 {
		t.Fatalf("fixture has no post-confirmation work: %d %v", unsent, err)
	}
}

func TestFreshNoDispatchBrokerIssuesEveryNewCredential(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = nil })
	const session = "fresh-no-dispatch"
	f.registers(t, account, "fresh-no-dispatch-pod", session)
	status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "fresh-no-dispatch-pod", nil), oauthwire.SubjectTokenTypeKubernetes, session), newKey(t))
	if status != http.StatusOK {
		t.Fatalf("fresh no-Dispatch credential=%d %v", status, body)
	}
	f.provider.NumberSessionUses(t.Context())
	var fallbacks int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where session=$1 and kind='issued_without_yes'`, session).Scan(&fallbacks); err != nil || fallbacks != 1 {
		t.Fatalf("fresh fallback=%d %v", fallbacks, err)
	}
}

func TestFreshLastOffProcessIssuesWhileDispatchFails(t *testing.T) {
	t.Parallel()
	h := newUsesHTTP(t)
	settings := h.settings(t)
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = settings })
	if err := f.provider.SendSessionUses(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.status = http.StatusServiceUnavailable
	h.mu.Unlock()
	settings = h.settings(t)
	second := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = f.config; c.Uses = settings })
	f.registers(t, account, "off-start-pod", "off-start")
	status, _, body := second.post(t, "/token", exchangeForm(f.podToken(t, "off-start-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "off-start"), newKey(t))
	if status != http.StatusOK {
		t.Fatalf("last-OFF startup credential=%d %v", status, body)
	}
	second.provider.NumberSessionUses(t.Context())
	var uses int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind=$1`, oauthwire.UseRecord).Scan(&uses); err != nil || uses != 1 {
		t.Fatalf("OFF startup use=%d %v", uses, err)
	}
}
