package oauth_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// arrivalProofSkew is the broker's proof skew in a held trade's fixture (slowIssuerFixture): a
// DPoP proof is taken from 3 s before its iat until 4 s after it, the library's 1 s lifespan added
// after the skew, so a trade is held past its proofs' window within about 4 s.
const arrivalProofSkew = 3 * time.Second

// TestAnExchangeJudgesItsProofsAsTheyWereWhenTheTradeArrived: a trade whose subject token's issuer
// holds the first read of its key set until every proof the trade sent is past its window is
// answered as its proofs were when it arrived. A pod's trade is answered its token, and a read
// entry's trade that sends a DPoP-Holder proof is answered a token bound to the holder's key. The
// issuer is one the test adds beside the fixture's cluster, so nothing reads its key set before
// the trade does.
//
// Control in exchange.go: each proof checked where the library's binding handler and holderKey
// ask for it, after the key-set read (400 invalid_dpop_proof; with the DPoP proof alone checked
// on arrival, the read trade's 400 invalid_request names the DPoP-Holder proof).
func TestAnExchangeJudgesItsProofsAsTheyWereWhenTheTradeArrived(t *testing.T) {
	t.Parallel()
	t.Run("a pod's trade", func(t *testing.T) {
		t.Parallel()
		f, slow, slowKey := slowIssuerFixture(t)
		f.registers(t, account, "pod-uid-slow", "implementer-g1")
		form := exchangeForm(podTokenOfIssuer(t, slow, slowKey, account, "pod-uid-slow"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
		issued := time.Now()
		answer := tradeHeldPastItsProofs(t, f, slow, form, http.Header{"DPoP": {dpopProofAt(t, newKey(t), f.url+"/token", issued)}}, issued)
		if answer.status != http.StatusOK || answer.body["access_token"] == nil {
			t.Fatalf("a pod's trade held at its key-set read until its DPoP proof was past its window = %d %v %v, want 200 and an access token: the proof was fresh when the trade arrived",
				answer.status, answer.body["error"], answer.body["error_description"])
		}
	})
	t.Run("a read entry's trade with a DPoP-Holder proof", func(t *testing.T) {
		t.Parallel()
		f, slow, slowKey := slowIssuerFixture(t)
		holder := newKey(t)
		form := exchangeForm(podTokenOfIssuer(t, slow, slowKey, readAccount, "pod-uid-read"), oauthwire.SubjectTokenTypeKubernetes, "")
		form.Set("scope", oauthwire.ScopeRead)
		issued := time.Now()
		headers := http.Header{
			"DPoP":                     {dpopProofAt(t, newKey(t), f.url+"/token", issued)},
			oauthwire.HeaderDPoPHolder: {dpopProofAt(t, holder, f.url+"/token", issued)},
		}
		answer := tradeHeldPastItsProofs(t, f, slow, form, headers, issued)
		token, _ := answer.body["access_token"].(string)
		if answer.status != http.StatusOK || token == "" {
			t.Fatalf("a read trade held at its key-set read until its DPoP and DPoP-Holder proofs were past their window = %d %v %v, want 200 and an access token: both proofs were fresh when the trade arrived",
				answer.status, answer.body["error"], answer.body["error_description"])
		}
		if got := f.introspected(t, token).Thumbprint; got != thumbprint(t, holder) {
			t.Errorf("the held read trade's token is bound to %q, want the DPoP-Holder proof's key %q", got, thumbprint(t, holder))
		}
	})
}

// TestAnExchangeRefusesADPoPProofOutsideItsWindowOrSpentBefore: a trade's DPoP proof is held to
// the window the broker's proof skew and the library's 1 s lifespan give it, at the moment the
// trade arrives, and to a single use. A proof whose window closed 2 to 3 s before the trade
// arrived, one issued 1 to 2 s further ahead than the skew (iat counts whole seconds), and one an
// earlier trade spent are each refused 400 invalid_dpop_proof with no access token; the earlier
// trade that spent it was answered its token.
// The skew is the serving fixtures' 10 s, so the two trades of the spent proof have 11 s.
func TestAnExchangeRefusesADPoPProofOutsideItsWindowOrSpentBefore(t *testing.T) {
	t.Parallel()
	const skew = 10 * time.Second
	f := newExchangeFixture(t, func(c *oauth.Config) { c.ProofSkew = skew })
	tokenURL := f.url + "/token"
	trade := func(t *testing.T, run, proof string) (int, map[string]any) {
		t.Helper()
		return f.postWithHeaders(t, exchangeForm(f.workflowToken(t, run, nil), oauthwire.SubjectTokenTypeGitHub, "release-"+run), http.Header{"DPoP": {proof}})
	}
	t.Run("a proof whose window closed before the trade arrived", func(t *testing.T) {
		status, body := trade(t, "stale-1", dpopProofAt(t, newKey(t), tokenURL, time.Now().Add(-time.Second-skew-2*time.Second)))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "outside of the acceptable time window")
	})
	t.Run("a proof issued further ahead than the skew", func(t *testing.T) {
		status, body := trade(t, "ahead-1", dpopProofAt(t, newKey(t), tokenURL, time.Now().Add(skew+2*time.Second)))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "outside of the acceptable time window")
	})
	t.Run("a proof an earlier trade spent", func(t *testing.T) {
		spent := dpopProof(t, newKey(t), tokenURL)
		status, body := trade(t, "spent-1", spent)
		accessTokenOf(t, status, body)
		status, body = trade(t, "spent-2", spent)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "already been used")
	})
}

// slowIssuerFixture is an exchange fixture whose proof skew is arrivalProofSkew and whose pod
// entries, account's and the read entry, take tokens of slow, an issuer the test adds beside the
// fixture's cluster (namedClusters), with slowKey the key slow publishes. Nothing has read slow's
// key set yet.
func slowIssuerFixture(t *testing.T) (f *exchangeFixture, slow *oidctest.Issuer, slowKey *oidctest.Key) {
	t.Helper()
	slow = oidctest.New(t)
	slowKey = slow.PublishKey(t, "slow-key")
	f = newExchangeFixture(t, func(c *oauth.Config) { c.ProofSkew = arrivalProofSkew }, namedClusters(
		map[string]*oidctest.Issuer{"slow": slow}, []string{"slow"},
		[]kubernetes.AccountEntry{{Account: account, Project: project, Person: person, Issuers: []string{"cluster", "slow"}}},
		[]kubernetes.ReadEntry{{Account: readAccount, Service: readService, Session: readSession, Issuers: []string{"cluster", "slow"}}}))
	return f, slow, slowKey
}

// tradeHeldPastItsProofs posts form to f's token endpoint with headers, whose proofs were each
// issued at issued, while slow holds every read of its key set, lets the trade's read go once those
// proofs are past their window, and answers what the trade got. It fails the test where the trade
// reached that read only after the window had closed: the trade's proofs were then stale when it
// arrived, and its answer shows nothing of when they were judged.
func tradeHeldPastItsProofs(t *testing.T, f *exchangeFixture, slow *oidctest.Issuer, form url.Values, headers http.Header, issued time.Time) tokenAnswer {
	t.Helper()
	release := slow.HoldKeys(t)
	closed := time.Unix(issued.Unix(), 0).Add(time.Second + arrivalProofSkew)
	answered := make(chan tokenAnswer, 1)
	go func() { answered <- postTokenWith(f.url+"/token", form, headers) }()
	reached := testwait.Until(t, "the trade's read of the added issuer's key set", func() (time.Time, bool) {
		return time.Now(), slow.JWKSFetches() > 0
	})
	if !reached.Before(closed) {
		t.Fatalf("the trade reached its key-set read at %s, once its proofs' window had closed at %s", reached.Format(time.RFC3339Nano), closed.Format(time.RFC3339Nano))
	}
	testwait.Until(t, "the trade's proofs to be past their window", func() (time.Time, bool) {
		now := time.Now()
		return now, now.After(closed)
	})
	release()
	answer := testwait.Receive(t, "the held trade's answer", answered)
	if answer.err != nil {
		t.Fatalf("the held trade: %v", answer.err)
	}
	return answer
}
