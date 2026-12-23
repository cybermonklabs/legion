package main

import (
	"bytes"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testport"
)

// broker is a stub token endpoint that mints tok-N for each trade, bound to the key the trade's
// DPoP proof embeds, for the session the trade names, expiring an hour past now's present. It
// records the error of each trade's form it could not read (formErr), which the test asserts on
// its own goroutine once the server has closed: a failure on the handler's goroutine cannot stop
// the test.
type broker struct {
	mu      sync.Mutex
	bound   map[string]oauthwire.Introspection
	formErr error
	server  *httptest.Server
	now     clock.Clock
}

// newBroker is a broker stamping on now.
func newBroker(t *testing.T, now clock.Clock) *broker {
	t.Helper()
	b := &broker{bound: map[string]oauthwire.Introspection{}, now: now}
	b.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header, _, _ := strings.Cut(r.Header.Get("DPoP"), ".")
		raw, err := base64.RawURLEncoding.DecodeString(header)
		if err != nil {
			http.Error(w, "no proof", http.StatusBadRequest)
			return
		}
		var fields struct {
			JWK jose.JSONWebKey `json:"jwk"`
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			http.Error(w, "no key", http.StatusBadRequest)
			return
		}
		sum, err := fields.JWK.Thumbprint(crypto.SHA256)
		if err != nil {
			http.Error(w, "no thumbprint", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			b.mu.Lock()
			b.formErr = errors.Join(b.formErr, err)
			b.mu.Unlock()
			http.Error(w, "no form", http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		token := fmt.Sprintf("tok-%d", len(b.bound)+1)
		b.bound[token] = oauthwire.Introspection{
			Active: true, Session: r.PostForm.Get(oauthwire.FormSession), Person: "person@example.com",
			ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
			Thumbprint: base64.RawURLEncoding.EncodeToString(sum), ExpiresAt: b.now.Now().Add(time.Hour).Unix(),
		}
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "DPoP", "expires_in": 3600})
	}))
	t.Cleanup(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		assert.NoError(t, b.formErr, "the stub broker could not read a trade's form")
	})
	t.Cleanup(b.server.Close)
	return b
}

// A hub that sends no nonce, as this plain one does, gives the probe nothing to sign a session's
// proof over: it says so, names the credentials such a hub does take, and exits 1, since the hub
// refused nothing. The control is the probe printing cipherclient's error without that hint.
func TestNatsprobeNamesTheCredentialsAHubWithNoAuthServiceTakes(t *testing.T) {
	_, url := testnats.Start(t)
	stub := newBroker(t, clock.Real())
	pod := filepath.Join(t.TempDir(), "pod-token")
	require.NoError(t, os.WriteFile(pod, []byte("pod-token"), 0o600))
	environment := map[string]string{
		cipherclient.BrokerURLVar:        stub.server.URL,
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: pod,
		cipherclient.SessionVar:          "ses_a",
	}
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), []string{"--servers", url, "--wait", "1s", "--subscribe", "notifications.envoy.deliver.ses_a"},
		func(name string) string { return environment[name] }, &stdout, &stderr)
	require.Equal(t, exitFailed, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Empty(t, stdout.String(), "the probe reported an answer of a hub it never sent a CONNECT")
	require.Contains(t, stderr.String(), "the NATS server sent no nonce to sign, so it runs no auth service and takes no session's broker token")
	require.Contains(t, stderr.String(), "name the credential it does take: --no-credential, --service-token-file or --service-google-audience")
	require.NotContains(t, stderr.String(), "tok-")
}

// A made-up password holding a comma and then nats://, split as --servers is split, leaves its
// head a URL whose port is the password's digits and its tail a URL that names a NATS scheme,
// which the rules let through (a later URL that names one is one a person writes). nats.go dials
// the head, and net's error quotes the port (`dial tcp: address <digits>: invalid port`); the
// probe prints the connection's failure by its class and how many servers it tried, never the
// error's text. nats.go shuffles the servers and returns the last one's error, a refused dial's
// as ErrNoServers, so the tail's port is one net cannot read either (`address 99999: invalid
// port`), and the probe runs ten times: the control, the probe printing nats.Connect's error
// whole, prints the digits in all but about one run in a thousand. The wording is checked without
// stopping the run, so the control reaches the run that prints them.
func TestAnUnreachableHubsErrorPrintsNoPieceOfASplitCredential(t *testing.T) {
	const digits = "8472915603918274"
	// The URL is built here, so no source line holds a URL with a password. Its user is an IP
	// address, so the head's host is one nats.go dials without a lookup.
	split := "nats://127.0.0.1:" + digits + ",nats://madeUpProbeTail@" + "127.0.0.1:99999"
	for range 10 {
		var stdout, stderr bytes.Buffer
		exit := run(clock.Real(), []string{"--servers", split, "--wait", "1s", "--no-credential",
			"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
		printed := stdout.String() + stderr.String()
		for i := 0; i+10 <= len(digits); i++ {
			require.NotContains(t, printed, digits[i:i+10], "the probe prints a run of the made-up password")
		}
		assert.Equal(t, exitFailed, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		assert.Contains(t, stderr.String(), "natsprobe: connect: the server's address is no host and port the system can dial (tried the 2 servers --servers names)")
	}
}

// A --servers URL nats.go would read other than as written is refused before any dial, naming the
// URL by its position and printing none of it: here a made-up password holding a "/", which
// nats.go's URL parse reads as a port and quotes. The control is the same probe without the check,
// whose `natsprobe: connect:` line quotes the password's head.
func TestTheProbeRefusesAServerURLItCannotReadPrintingNoneOfIt(t *testing.T) {
	const madeUp = "madeUpProbePassword"
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), []string{"--servers", "nats://" + testport.Refused(t) + ",nats://legion:" + madeUp + "/rest@127.0.0.1:1", "--wait", "1s", "--no-credential",
		"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
	require.Equal(t, exitUsage, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "natsprobe: --servers: NATS server URL 2 of 2 cannot be read")
	require.NotContains(t, stderr.String(), madeUp, "the refusal quotes the password")
}

// A --servers list that begins with an empty entry, then a ws:// URL, then a URL with no scheme
// whose path stops parsing once decoded and whose query holds a made-up token: nats.go drops the
// empty entry, makes the pool ws from the ws:// URL and dials the later URL as ws, whose handshake
// error quotes it, query and all. The probe refuses it by its position in --servers, the empty
// entry counted, before any dial. With the pool read from the first entry, empty or not, the probe
// dialled it and printed the token in most runs.
func TestTheProbeRefusesAWebsocketListsLaterURLAfterAnEmptyEntry(t *testing.T) {
	const madeUp = "madeUpProbeQueryToken0123"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	var stdout, stderr bytes.Buffer
	exit := run(clock.Real(), []string{"--servers", ",ws://127.0.0.1:1," + listener.Addr().String() + "/%25zz?token=" + madeUp, "--wait", "1s", "--no-credential",
		"--subscribe", "notifications.envoy.deliver.ses_a"}, func(string) string { return "" }, &stdout, &stderr)
	require.Equal(t, exitUsage, exit, "stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	require.Contains(t, stderr.String(), "natsprobe: --servers: NATS server URL 3 of 3 cannot be read: its path does not parse once decoded")
	require.NotContains(t, stderr.String(), madeUp, "the refusal quotes the token")
}
