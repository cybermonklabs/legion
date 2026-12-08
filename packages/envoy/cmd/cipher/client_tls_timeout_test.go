package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

// A broker whose listener takes the connection and never answers TLS ends agent-secrets' call in
// net/http's own TLS handshake timeout, after its transport's 50 ms, and the client
// records it: one line naming agent-secrets, the broker's host and port alone,
// nothing of the call's path or query, and the handshake timeout as its event. The record leaves
// the call's error as it is, an unreachableError that a later call may cure: `the broker at <host>
// did not answer in time: GET <URL without its query> (AGENT_SECRETS_URL names <base>): net/http:
// TLS handshake timeout`.
func TestABrokerThatNeverAnswersTLSIsRecordedAndRefusedAsBefore(t *testing.T) {
	t.Parallel()
	quick := http.DefaultTransport.(*http.Transport).Clone()
	quick.TLSHandshakeTimeout = 50 * time.Millisecond
	t.Cleanup(quick.CloseIdleConnections)
	stderr := &logtest.Buffer{}
	dir := t.TempDir()
	rec := &tlstimeout.Recorder{
		Client: "agent-secrets", Stderr: stderr, Bound: 100 * time.Millisecond,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	host := tlstimeouttest.Silent(t)
	base := cipheraddr.New("https://" + host)
	_, err := newClientWith(base, quick, rec).do(context.Background(), http.MethodGet, "https://"+host+"/v1/requests/req-1?wait=30", nil, nil)
	want := "the broker at " + brokerHost(base) + " did not answer in time: GET https://" + host + "/v1/requests/req-1 (" +
		brokerURLVar + " names https://" + host + "): net/http: TLS handshake timeout"
	var unreached *unreachableError
	if err == nil || err.Error() != want || !errors.As(err, &unreached) || !retryable(err) {
		t.Errorf("the call answered %v, want the retryable unreachableError %q", err, want)
	}
	lines := stderr.Lines("tls handshake timeout recorded")
	if strings.Count(lines, "\n") != 1 || !strings.HasPrefix(lines, "agent-secrets: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the call wrote %q, want one record line naming agent-secrets, host=%s and event=handshake_timeout", stderr.String(), host)
	}
	for _, word := range []string{"/v1", "req-1", "wait"} {
		if strings.Contains(stderr.String(), word) {
			t.Errorf("the record holds %q of the call: %q", word, stderr.String())
		}
	}
}

// The other clients of agent-secrets: once main's setup has run (recordTLSTimeouts), the client
// internal/cipherclient makes for every trade, sign-in and machine identity exchange
// (cipherclient.HTTPClient) sends a call to a peer that takes the connection and never answers TLS
// into net/http's own TLS handshake timeout after its transport's 50 ms, the error the same
// client made before the setup gives the same call, and the record under it (tlsTimeouts) writes
// one line naming agent-secrets, the host and port alone and the handshake timeout as its event,
// with neither the token the call carried nor its path or query.
func TestTheTradeAndSignInClientRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets tlsTimeouts, http.DefaultTransport and the process-wide cipherclient.SetTransport.
	stderr := swapTLSTimeouts(t)
	original := http.DefaultTransport.(*http.Transport)
	quick := original.Clone()
	quick.TLSHandshakeTimeout = 50 * time.Millisecond
	http.DefaultTransport = quick
	t.Cleanup(func() {
		http.DefaultTransport = original
		quick.CloseIdleConnections()
	})
	host := tlstimeouttest.Silent(t)
	bare := cipherclient.HTTPClient()
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	recordTLSTimeouts()
	const token = "invented-subject-token-not-a-secret"
	call := func(client *http.Client) error {
		req, err := http.NewRequest(http.MethodGet, "https://"+host+"/v1/token?audience=example-audience", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		response, err := client.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	}
	// The same call through the client made before the setup, beside it, so both use the same
	// 50 ms handshake timeout.
	unrecorded := make(chan error, 1)
	go func() { unrecorded <- call(bare) }()
	recorded := call(cipherclient.HTTPClient())
	before := <-unrecorded
	if !tlstimeout.IsTimeout(recorded) || before == nil || recorded.Error() != before.Error() {
		t.Errorf("the call answered %v, want net/http's TLS handshake timeout, as the client made before the setup answered: %v", recorded, before)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "agent-secrets: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the client wrote %q, want one record line naming agent-secrets, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{token, "Authorization", "Bearer", "/v1", "audience"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the call: %q", word, written)
		}
	}
}

// swapTLSTimeouts gives the test a tlsTimeouts of its own, restored when it ends: its line goes to
// the buffer it answers, its stamps to a directory of the test's own, it runs no curl and each
// probe has 100 ms.
func swapTLSTimeouts(t *testing.T) *logtest.Buffer {
	t.Helper()
	stderr := &logtest.Buffer{}
	dir := t.TempDir()
	previous := tlsTimeouts
	tlsTimeouts = &tlstimeout.Recorder{
		Client: "agent-secrets", Stderr: stderr, Bound: 100 * time.Millisecond,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	t.Cleanup(func() { tlsTimeouts = previous })
	return stderr
}
