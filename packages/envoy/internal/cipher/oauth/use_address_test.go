package oauth_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestLiveMissingDispatchAddressPreservesStoredOnSeals(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Uses = nil })
	const sealed = "live-missing-address-sealed"
	batch, err := f.store.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	answer := oauthwire.UseConfirmation{Confirmed: batch.Request.After, EffectiveOn: &on, OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{}, SessionsToSeal: []string{sealed}, BrokerComplete: true, OwnComplete: true, SealsComplete: true, NotHeldOwn: []int64{}, ConfirmedOwn: []int64{}, MissingOwn: []int64{}}
	if err := f.store.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	f.registers(t, account, "missing-address-sealed-pod", sealed)
	status, _, body := f.post(t, "/token", exchangeForm(f.podToken(t, "missing-address-sealed-pod", nil), oauthwire.SubjectTokenTypeKubernetes, sealed), newKey(t))
	if status != http.StatusServiceUnavailable || body["access_token"] != nil || body["error"] != "temporarily_unavailable" {
		t.Fatalf("missing-address sealed use=%d %v", status, body)
	}
	const unsealed = "live-missing-address-unsealed"
	f.registers(t, account, "missing-address-unsealed-pod", unsealed)
	status, _, body = f.post(t, "/token", exchangeForm(f.podToken(t, "missing-address-unsealed-pod", nil), oauthwire.SubjectTokenTypeKubernetes, unsealed), newKey(t))
	if status != http.StatusOK {
		t.Fatalf("missing-address unsealed use=%d %v", status, body)
	}
	var fallbacks int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind='issued_without_yes' and session=$1`, unsealed).Scan(&fallbacks); err != nil || fallbacks != 1 {
		t.Fatalf("missing-address fallback=%d %v", fallbacks, err)
	}
}
