//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	brokerfixture "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// presentedToken is one call of the processor's Cipher clients that presents a broker token: the
// call, the token it presented and the broker's status, 0 where no answer came.
type presentedToken struct {
	call, token string
	status      int
}

// answered reports whether the broker took the call.
func (p presentedToken) answered() bool { return p.status >= 200 && p.status < 300 }

// tokenWire records, in the order the broker answered them, the calls of the processor's Cipher
// clients that present a broker token: a pod's token login (POST /v1/launcher-credentials/token,
// its token), its enrollment (POST /v1/enrollments, its pod_token), each renewal (POST
// /v1/enrollments/<id>/renew, its pod_token) and a trade (POST /v1/oauth/token, its
// subject_token).
type tokenWire struct {
	base  http.RoundTripper
	calls testwait.Stream[presentedToken]
}

func (w *tokenWire) RoundTrip(request *http.Request) (*http.Response, error) {
	call := tokenCall(request)
	if call == "" || request.Body == nil {
		return w.base.RoundTrip(request)
	}
	body, err := io.ReadAll(request.Body)
	_ = request.Body.Close()
	if err != nil {
		return nil, err
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	presented := presentedToken{call: call}
	if call == "trade" {
		form, _ := url.ParseQuery(string(body))
		presented.token = form.Get("subject_token")
	} else {
		var fields struct {
			Token    string `json:"token"`
			PodToken string `json:"pod_token"`
		}
		_ = json.Unmarshal(body, &fields)
		presented.token = fields.PodToken
		if call == "login" {
			presented.token = fields.Token
		}
	}
	response, err := w.base.RoundTrip(request)
	if err == nil {
		presented.status = response.StatusCode
	}
	w.calls.Add(presented)
	return response, err
}

// tokenCall names the call of request that presents a broker token, and "" for any other.
func tokenCall(request *http.Request) string {
	path := request.URL.Path
	switch {
	case request.Method != http.MethodPost:
		return ""
	case path == "/v1/launcher-credentials/token":
		return "login"
	case path == "/v1/enrollments":
		return "enroll"
	case strings.HasPrefix(path, "/v1/enrollments/") && strings.HasSuffix(path, "/renew"):
		return "renew"
	case path == "/v1/oauth/token":
		return "trade"
	}
	return ""
}

// The processor enrolls and renews its enrollment at Cipher with the token of
// AGENT_SECRETS_POD_TOKEN_FILE, for the broker's pod audience, read again before each, and trades
// the token of AGENT_SECRETS_MACHINE_TOKEN_FILE, for the broker's exchange audience, for its
// Dispatch credential (R13, dispatch://INFRA-8421/comment/bed2f756-3306-4b29-84ff-e6cecba2d371).
// It runs the processor's own enrollment (processorCipher) and Dispatch credential
// (processorDispatchCredential), made from its settings, against Cipher's test rig, whose pod
// audience and exchange audience are two. The trade presents the exchange token and gets a live
// token of the processor's session. The token login, the enrollment and its first renewals present
// the pod token, and the broker takes each. Once the file is rewritten, as the kubelet rewrites it,
// a renewal presents the new token and the broker takes it, and so does the renewal after it. A
// processor that enrolls with the exchange token, one that trades the pod token, and one that keeps
// the first pod token across a renewal each fail it.
func TestTheProcessorEnrollsWithItsPodTokenAndTradesItsExchangeToken(t *testing.T) {
	// Not parallel: it sets the transport of every Cipher client the process makes (cipherclient.SetTransport).
	const podUID = "intake-two-tokens-pod"
	// The rig's exchange lists ExchangeRolesAccount for the rig's person with no session of its
	// own, and BROKER_POD_OPERATORS maps the account to that person, so the processor's pod
	// enrolls as its service and trades under a session the rig's daemon registers for the pod. A
	// lease of 4 seconds has the processor renew every 2.
	account := ciphertest.ExchangeRolesAccount
	cipher := ciphertest.NewRig(t, brokerfixture.WithPersonPod(account, name, brokerfixture.ExchangePerson), brokerfixture.WithLease(4*time.Second))
	directory := t.TempDir()
	podTokenFile, exchangeTokenFile := filepath.Join(directory, "pod-token"), filepath.Join(directory, "exchange-token")
	first := cipher.MintAccountPodToken(t, account, podUID, time.Hour)
	exchange := cipher.MintSubjectToken(t, account, podUID)
	require.NoError(t, os.WriteFile(podTokenFile, []byte(first), 0o600))
	require.NoError(t, os.WriteFile(exchangeTokenFile, []byte(exchange), 0o600))
	status, body := cipher.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + cipher.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
		map[string]string{"pod_token": first, "session": github.DispatchSession})
	require.Equal(t, http.StatusOK, status, "the rig's daemon registers the processor's pod for %s: %s", github.DispatchSession, body)

	settings := proctest.ProgramSettings(t, "nats://127.0.0.1:4222")
	settings[cipherclient.BrokerURLVar] = cipher.URL
	settings[processor.PodTokenFileSetting] = podTokenFile
	settings[cipherclient.MachineTokenFileVar] = exchangeTokenFile
	values, err := processor.ReadSettings(proctest.Environ(settings))
	require.NoError(t, err)
	var lines cmdtest.LockedBuffer
	logger := slog.New(slog.NewJSONHandler(&lines, nil))
	wire := &tokenWire{base: http.DefaultTransport}

	// The Dispatch credential's client takes the Cipher client's transport as it is made, so the
	// process's transport is the wire's only while it is made.
	cipherclient.SetTransport(wire)
	credential, err := processorDispatchCredential(values, logger)
	cipherclient.SetTransport(nil)
	require.NoError(t, err)
	traded, tradeErr := credential.Token(testwait.Context(t))
	trade := testwait.Next(t, "the processor's trade for its Dispatch credential", &wire.calls, func(p presentedToken) bool { return p.call == "trade" })
	require.Equal(t, exchange, trade.token, "the processor's trade presents the token of %s", cipherclient.MachineTokenFileVar)
	require.NoError(t, tradeErr, "the broker refused the processor's trade")
	introspected := cipher.Introspect(t, traded.AccessToken)
	require.True(t, introspected.Active, "the processor's Dispatch credential is a live broker token")
	require.Equal(t, github.DispatchSession, introspected.Session, "the processor's Dispatch credential is of its own session")

	// The pod's enrollment, over the wire.
	_, enrollment, err := processorCipher(values)
	require.NoError(t, err)
	enrollment.session = cipherclient.NewSessionClient(cipheraddr.New(cipher.URL), &http.Client{Timeout: time.Minute, Transport: wire})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		enrollment.run(ctx, logger)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the processor's enrollment loop to stop", stopped)
	})
	isCall := func(call string) func(presentedToken) bool {
		return func(p presentedToken) bool { return p.call == call }
	}
	// EnrollPod's token login, enrollment and renewal, then the loop's own first renewal.
	for _, call := range []string{"login", "enroll", "renew", "renew"} {
		presented := testwait.Next(t, "the processor's pod "+call, &wire.calls, isCall(call))
		require.Equal(t, first, presented.token, "the processor's pod %s presents the token of %s", call, processor.PodTokenFileSetting)
		require.True(t, presented.answered(), "the broker answered the processor's pod %s %d: %s", call, presented.status, lines.String())
	}
	require.NotEmpty(t, enrollment.EnrollmentID(), "the processor holds its enrollment")

	// The kubelet rewrites the file in place, in one rename. A renewal that read the file before
	// it changed may still present the first token; within five renewals one presents the new one,
	// and the one after it presents it too.
	second := cipher.MintAccountPodToken(t, account, podUID, 50*time.Minute)
	require.NotEqual(t, first, second)
	rewritten := filepath.Join(directory, "pod-token.rewritten")
	require.NoError(t, os.WriteFile(rewritten, []byte(second), 0o600))
	require.NoError(t, os.Rename(rewritten, podTokenFile))
	var renewal presentedToken
	for range 5 {
		renewal = testwait.Next(t, "a renewal once the pod token is rewritten", &wire.calls, isCall("renew"))
		if renewal.token != first {
			break
		}
	}
	require.Equal(t, second, renewal.token, "no renewal of five after %s was rewritten presents its new token", processor.PodTokenFileSetting)
	require.True(t, renewal.answered(), "the broker answered the renewal with the new pod token %d: %s", renewal.status, lines.String())
	next := testwait.Next(t, "the renewal after it", &wire.calls, isCall("renew"))
	require.Equal(t, second, next.token, "a renewal after the first with the new pod token presents the old one")
	require.True(t, next.answered(), "the broker answered the renewal after it %d: %s", next.status, lines.String())
}
