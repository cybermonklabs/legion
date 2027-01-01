//go:build multiprocess

package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
)

const (
	revokeHost   = "127.0.0.1"
	revokeOrigin = "http://" + revokeHost
)

// brokerAccountToken is Dispatch's own credential at the broker. The fake takes each bearer.
const brokerAccountToken = "the-account-token-of-dispatch"

type brokerRig struct {
	*cipherfake.Broker
	URL string
}

func newBrokerRig(t *testing.T) *brokerRig {
	t.Helper()
	broker := cipherfake.New()
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	return &brokerRig{Broker: broker, URL: server.URL}
}

func (r *brokerRig) introspect(t *testing.T, token string) ciphertoken.Introspection {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, r.URL+ciphertoken.IntrospectPath, strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+brokerAccountToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("introspect the token at the broker: %v", err)
	}
	defer response.Body.Close()
	var answer ciphertoken.Introspection
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("introspect the token at the broker: %d, %v; want 200 and an answer", response.StatusCode, err)
	}
	return answer
}

func brokerToken(t *testing.T, rig *brokerRig, key *ecdsa.PrivateKey) string {
	t.Helper()
	return rig.MintToken(cipherfake.Token{
		Session: cipheroauth.LegionDaemonSessionPrefix + "EXAMPLE", Person: "ada@example.com",
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"EXAMPLE"}, Scope: cipheroauth.ScopeLegionStatus,
		Thumbprint: ciphertokentest.NewCallerWith(t, key).JKT(),
	})
}

func brokerHeaders(t *testing.T, key *ecdsa.PrivateKey, token, method, path string) http.Header {
	t.Helper()
	signed := ciphertokentest.NewCallerWith(t, key).Signed(t, method, revokeOrigin+path, token)
	return http.Header{"Authorization": signed.Header["Authorization"], "Dpop": signed.Header["Dpop"]}
}
