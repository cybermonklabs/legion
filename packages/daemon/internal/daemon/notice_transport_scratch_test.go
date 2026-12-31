package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
)

type signedNoticeTransport struct {
	token string
	next  http.RoundTripper
}

func signedScratchDaemonTransport(t *testing.T, project string, next http.RoundTripper) http.RoundTripper {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if next == nil {
		next = http.DefaultTransport
	}
	token := sharedScratchBroker().mint(dispatch.DaemonSession(project), project, true, keyThumbprint(t, key))
	return &signedNoticeTransport{token: token, next: cipherclient.NewDPoPTransport(key, next)}
}

func (transport *signedNoticeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	cloned := request.Clone(request.Context())
	cloned.Header.Set("Authorization", "DPoP "+transport.token)
	return transport.next.RoundTrip(cloned)
}
