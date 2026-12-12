//go:build multiprocess || failover

package main

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

// revokeHost is the Host every request of the multiprocess and failover rows names: the host of
// the dashboard origin each process serves (DISPATCH_SERVER_URL), the one Host a dev sign-in
// server answers whatever port it holds (routes.requireHost). revokeOrigin is that origin, which a
// cookie's write names as its Origin and a broker token's proof names in its htu.
const (
	revokeHost   = "127.0.0.1"
	revokeOrigin = "http://" + revokeHost
)

// brokerToken trades a subject token of a pod of the rig's DaemonExchangeAccount for an access
// token at the rig's token endpoint, proved with key, and answers the access token: a session's
// token, legion-daemon:EXAMPLE of project EXAMPLE acting for the rig's Operator, bound to key.
func brokerToken(t *testing.T, rig *ciphertest.Rig, key *ecdsa.PrivateKey) string {
	t.Helper()
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {rig.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, uuid.NewString())},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	request, err := http.NewRequest(http.MethodPost, rig.URL+cipherclient.TokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}).Do(request)
	if err != nil {
		t.Fatalf("trade at the broker: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	var traded struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &traded); err != nil || response.StatusCode != http.StatusOK || traded.AccessToken == "" {
		t.Fatalf("trade at the broker: %d %s, want 200 and an access token", response.StatusCode, body)
	}
	return traded.AccessToken
}

// brokerHeaders are the credential headers of a request presenting token with a fresh proof of
// key for method on path at revokeOrigin, the origin each process checks a proof's htu against.
func brokerHeaders(t *testing.T, key *ecdsa.PrivateKey, token, method, path string) http.Header {
	t.Helper()
	hash := sha256.Sum256([]byte(token))
	proof, err := dpopproof.Sign(key, method, revokeOrigin+path, "", base64.RawURLEncoding.EncodeToString(hash[:]))
	if err != nil {
		t.Fatalf("sign a proof: %v", err)
	}
	return http.Header{"Authorization": {"DPoP " + token}, "Dpop": {proof}}
}
