//go:build credentiallive

package cipherclient_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestLiveSend trades this environment's broker identity once and sends one message through the
// listener that ENVOY_URL names. CIPHERCLIENT_LIVE_EXPECT=refused instead passes when the trade is
// refused for good, as after the identity's login is revoked.
func TestLiveSend(t *testing.T) {
	target := strings.TrimSpace(os.Getenv("CIPHERCLIENT_LIVE_TARGET"))
	kind := strings.TrimSpace(os.Getenv("CIPHERCLIENT_LIVE_IDENTITY"))
	listener := strings.TrimRight(strings.TrimSpace(os.Getenv("ENVOY_URL")), "/")
	expect := strings.TrimSpace(os.Getenv("CIPHERCLIENT_LIVE_EXPECT"))
	if target == "" || kind == "" || listener == "" {
		t.Fatal("set CIPHERCLIENT_LIVE_TARGET, CIPHERCLIENT_LIVE_IDENTITY and ENVOY_URL")
	}
	if expect != "" && expect != "sent" && expect != "refused" {
		t.Fatalf("CIPHERCLIENT_LIVE_EXPECT is %q; want sent or refused", expect)
	}
	if got := strings.TrimSpace(os.Getenv(cipherclient.IdentityVar)); got != kind {
		t.Fatalf("%s is %q, and this run tests the identity %q", cipherclient.IdentityVar, got, kind)
	}
	parsed, err := url.Parse(listener)
	if err != nil || parsed.Host == "" {
		t.Fatalf("ENVOY_URL is not an http URL: %q", listener)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	t.Logf("identity %s, broker %s, listener %s, session %q", kind, os.Getenv(cipherclient.BrokerURLVar), origin, os.Getenv("CIPHERCLIENT_LIVE_SESSION"))
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
		Getenv:    os.Getenv,
		Origin:    origin,
		Session:   os.Getenv("CIPHERCLIENT_LIVE_SESSION"),
		UserAgent: "cipherclient-live-test",
		Log:       slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	if err != nil {
		t.Fatalf("NewSessionCredential: %v", err)
	}
	sent := time.Now().UTC().Format(time.RFC3339)
	body, err := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source:         "agent",
			Message:        fmt.Sprintf("INFRA-3469 go-credentials %s test: the Go cipherclient traded the %s identity once and sent this message at %s. No reply is needed.", kind, kind, sent),
			IdempotencyKey: uuid.NewString(),
		},
		TargetSession: target,
	})
	if err != nil {
		t.Fatalf("encode the send: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, listener+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("make the send: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: credential.Transport(nil), Timeout: 2 * time.Minute}
	response, err := client.Do(request)
	if expect == "refused" {
		switch {
		case err == nil:
			response.Body.Close()
			t.Fatalf("the trade was not refused: the listener answered HTTP %d", response.StatusCode)
		case cipherclient.IsFinalRefusal(err):
			t.Logf("the trade was refused for good: %v", err)
			return
		default:
			t.Fatalf("the send failed, but not with a final refusal of the trade: %v", err)
		}
	}
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if err != nil {
		t.Fatalf("read the listener's answer: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the listener answered HTTP %d: %s", response.StatusCode, answer)
	}
	var accepted listenerwire.SendResponse
	if err := json.Unmarshal(answer, &accepted); err != nil {
		t.Fatalf("the listener's answer is not a send response: %v", err)
	}
	t.Logf("the listener answered HTTP 200: event_id %s, recipient %s, state %s, source_session %s", accepted.EventID, accepted.Recipient, accepted.State, accepted.SourceSession)
}

//nolint:paralleltest // the rig's requests send on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestLiveRevocationRejectsAnUnrelatedFinalRefusal(t *testing.T) {
	rig := ciphertest.NewRig(t)
	pane := registerPane(t, rig)
	o := newOrigin(t)
	env := pane.environment(t, rig).
		with("CIPHERCLIENT_LIVE_TARGET", "fixture-target").
		with("CIPHERCLIENT_LIVE_IDENTITY", "pane").
		with("ENVOY_URL", o.server.URL).
		with("CIPHERCLIENT_LIVE_EXPECT", "refused")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the live test executable")
	}
	cmd := exec.CommandContext(testwait.Context(t), binary, "-test.run=^TestLiveSend$")
	cmd.Env = env.list()
	if err := cmd.Run(); err == nil {
		t.Fatal("the live revocation test passed when the broker required a pane session")
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatal("the live test did not start and exit with a test failure")
	}
	if got := len(o.taken()); got != 0 {
		t.Errorf("the origin received %d requests after the broker refused, want none", got)
	}
}
