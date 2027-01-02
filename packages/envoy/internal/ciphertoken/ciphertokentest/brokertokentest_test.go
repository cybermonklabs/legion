package ciphertokentest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The trade broker answers its introspection route as the broker answers a listener: a token it
// minted at a real client's trade is answered active, for the session that trade named and bound
// to the thumbprint of the client's key, which is the answer its Go Introspect gives; a token it
// never minted is answered inactive. It keeps each answer the route gave, in order (Presented),
// and a trade adds none.
func TestTheTradeBrokerAnswersItsIntrospectionRouteWithEachBinding(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	pod := filepath.Join(t.TempDir(), "pod-token")
	if err := os.WriteFile(pod, []byte("pod-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const session = "ses_introspected"
	brokerHTTP := cipherclient.HTTPClient()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	testcleanup.Add(t, transport.CloseIdleConnections)
	brokerHTTP.Transport = transport
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.Server.URL), Key: key, Subject: cipherclient.NewProjectedToken(pod), Session: session,
		NoLauncherCredential: true, HTTP: brokerHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("trade for %s: %v", session, err)
	}
	if presented := broker.Presented(); len(presented) != 0 {
		t.Fatalf("the trade is kept as %d introspections, want none", len(presented))
	}

	introspect := func(raw string) ciphertoken.Introspection {
		t.Helper()
		response, err := broker.Server.Client().PostForm(broker.Server.URL+ciphertoken.IntrospectPath, url.Values{"token": {raw}})
		if err != nil {
			t.Fatalf("introspect over HTTP: %v", err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("the introspection answered %d %q (%v), want 200", response.StatusCode, body, err)
		}
		var answer ciphertoken.Introspection
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("decode the introspection %q: %v", body, err)
		}
		return answer
	}
	minted := introspect(token.AccessToken)
	inProcess, err := broker.Introspect(t.Context(), token.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if !minted.Active || minted.Session != session || minted.Thumbprint != ciphertokentest.NewCallerWith(t, key).JKT() || !reflect.DeepEqual(minted, inProcess) {
		t.Fatalf("the route answered %+v for the minted token, want it active for %s, bound to the client's key, as Introspect answers %+v", minted, session, inProcess)
	}
	unknown := introspect("a token the broker never minted")
	if unknown.Active {
		t.Fatalf("the route answered %+v for a token the broker never minted, want it inactive", unknown)
	}
	if presented := broker.Presented(); len(presented) != 2 || !reflect.DeepEqual(presented, []ciphertoken.Introspection{minted, unknown}) {
		t.Fatalf("the broker kept %+v, want the two answers in order", presented)
	}
}
