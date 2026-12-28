//go:build e2e

package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
)

func (p *deliveryRankProof) scopedRankBoard(binary string, env []string) (*rankBoardRig, *rankCredentials) {
	return p.stampedBoard(binary, env...), &rankCredentials{t: p.t}
}

type rankCredentials struct {
	t *testing.T
}

func (c *rankCredentials) scoped(project string) (string, func(*http.Request)) {
	return c.mint(ciphertest.Introspection{Session: "legion-daemon:" + project, Person: "smoke@example.test", ProjectScope: "named", Projects: []string{project}, Scope: "legion-status"})
}

func (c *rankCredentials) mint(answer ciphertest.Introspection) (string, func(*http.Request)) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		c.t.Fatal(err)
	}
	answer.Active, answer.ClientID = true, "dispatch-token-exchange"
	answer.Thumbprint, answer.ExpiresAt = keyThumbprint(c.t, key), time.Now().Add(time.Hour).Unix()
	token := sharedScratchBroker().store(answer)
	signer := cipherclient.NewDPoPTransport(key, rankCaptureRequest{})
	present := func(req *http.Request) {
		toSign := req.Clone(req.Context())
		toSign.Header.Set("Authorization", "DPoP "+token)
		signed, err := signer.RoundTrip(toSign)
		if err != nil {
			c.t.Errorf("sign rank fixture request: %v", err)
			return
		}
		req.Header.Set("Authorization", signed.Request.Header.Get("Authorization"))
		req.Header.Set("DPoP", signed.Request.Header.Get("DPoP"))
	}
	return token, present
}

type rankCaptureRequest struct{}

func (rankCaptureRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Request: r}, nil
}

func legionPlanted102() {
	x := 102
	x = x // planted 102
	_ = x
}
