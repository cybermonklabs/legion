package oauth_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestAnExchangeRefusesAProofAlreadyStaleAtArrival(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "freshness-pod", "freshness-session")
	form := exchangeForm(f.podToken(t, "freshness-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "freshness-session")
	key := newKey(t)
	status, body := f.postWithHeaders(t, form, http.Header{"DPoP": {dpopProofAt(t, key, f.url+"/token", time.Now().Add(-90*time.Second))}})
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "outside of the acceptable time window")
	f.exchanged(t, form, key)
}

func TestAnExchangeRefusesAReplayedProof(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "replay-pod", "replay-session")
	form := exchangeForm(f.podToken(t, "replay-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "replay-session")
	key := newKey(t)
	proved := http.Header{"DPoP": {dpopProof(t, key, f.url+"/token")}}
	status, body := f.postWithHeaders(t, form, proved)
	accessTokenOf(t, status, body)
	status, body = f.postWithHeaders(t, form, proved)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_dpop_proof", "already been used")
}

func TestAnExchangeRefusedForItsSubjectTokenWritesNoReplayRecord(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	before := f.count(t, "oauth_dpop_proofs")
	status, body := f.exchange(t, exchangeForm("not-a-broker-token", oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "Token is not valid or has expired")
	if after := f.count(t, "oauth_dpop_proofs"); after != before {
		t.Fatalf("the refused trade moved the replay table from %d to %d rows, want none written", before, after)
	}

	subject := f.devBoxToken(t, key, person)
	before = f.count(t, "oauth_dpop_proofs")
	f.exchanged(t, exchangeForm(subject, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	if after := f.count(t, "oauth_dpop_proofs"); after != before+1 {
		t.Fatalf("the accepted trade moved the replay table from %d to %d rows, want one written", before, after)
	}
}
