package oauth_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestAnExchangeRefusesAProofAlreadyStaleAtArrival(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "freshness-pod", "freshness-session")
	form := exchangeForm(f.podToken(t, "freshness-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "freshness-session")
	key := newKey(t)
	proof := dpopProofAt(t, key, f.url+"/token", time.Now().Add(-time.Minute))
	status, body := exchangeWithProof(t, f, form, proof)
	description, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" || !strings.Contains(description, "outside of the acceptable time window") || body["access_token"] != nil {
		t.Fatalf("an exchange with a proof stale before arrival = %d %v, want 400 invalid_dpop_proof naming its time window and no access token", status, body)
	}
	status, body = exchangeWithProof(t, f, form, dpopProof(t, key, f.url+"/token"))
	accessTokenOf(t, status, body)
}

func TestAnExchangeRefusesAReplayedProof(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, "replay-pod", "replay-session")
	form := exchangeForm(f.podToken(t, "replay-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "replay-session")
	key := newKey(t)
	f.exchanged(t, form, key)
	proof := dpopProof(t, key, f.url+"/token")
	status, body := exchangeWithProof(t, f, form, proof)
	accessTokenOf(t, status, body)
	status, body = exchangeWithProof(t, f, form, proof)
	description, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_dpop_proof" || !strings.Contains(description, "already been used") || body["access_token"] != nil {
		t.Fatalf("an exchange with the same proof a second time = %d %v, want 400 invalid_dpop_proof naming the replay and no access token", status, body)
	}
}

func exchangeWithProof(t *testing.T, f *exchangeFixture, form url.Values, proof string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, f.url+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("DPoP", proof)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode the exchange answer: %v", err)
	}
	return response.StatusCode, body
}
