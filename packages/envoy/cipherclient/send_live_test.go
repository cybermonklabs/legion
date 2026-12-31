//go:build credentiallive

package cipherclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
// refused because the device login ended.
func TestLiveSend(t *testing.T) {
	target := strings.TrimSpace(os.Getenv("CIPHERCLIENT_LIVE_TARGET"))
	kind := strings.TrimSpace(os.Getenv("CIPHERCLIENT_LIVE_IDENTITY"))
	listener := strings.TrimRight(strings.TrimSpace(os.Getenv("ENVOY_URL")), "/")
	expect := strings.TrimSpace(os.Getenv("CIPHERCLIENT_LIVE_EXPECT"))
	if target == "" || kind == "" || listener == "" {
		t.Fatal("set CIPHERCLIENT_LIVE_TARGET, CIPHERCLIENT_LIVE_IDENTITY and ENVOY_URL")
	}
	if expect != "" && expect != "sent" && expect != "refused" {
		t.Fatal("CIPHERCLIENT_LIVE_EXPECT must be sent or refused")
	}
	if got := strings.TrimSpace(os.Getenv(cipherclient.IdentityVar)); got != kind {
		t.Fatal("the configured broker identity does not match CIPHERCLIENT_LIVE_IDENTITY")
	}
	parsed, err := url.Parse(listener)
	if err != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		t.Fatal("ENVOY_URL is not an http or https URL")
	}
	origin := parsed.Scheme + "://" + parsed.Host
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
		Getenv:    os.Getenv,
		Origin:    origin,
		Session:   os.Getenv("CIPHERCLIENT_LIVE_SESSION"),
		UserAgent: "cipherclient-live-test",
	})
	if err != nil {
		t.Fatal("could not configure the live session credential")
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
		t.Fatal("could not encode the send")
	}
	request, err := http.NewRequest(http.MethodPost, listener+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		t.Fatal("could not make the send")
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: credential.Transport(nil), Timeout: 2 * time.Minute}
	response, err := client.Do(request)
	var refusal *cipherclient.RefusedError
	if errors.As(err, &refusal) {
		t.Log(refusal.PrintableText())
	}
	if expect == "refused" {
		switch {
		case err == nil:
			response.Body.Close()
			t.Fatalf("the trade was not refused: the listener answered HTTP %d", response.StatusCode)
		case errors.Is(err, cipherclient.ErrDeviceLoginEnded):
			t.Log("the broker refused the trade because the device login ended")
			return
		default:
			t.Fatal("the send failed without an ended device login")
		}
	}
	if err != nil {
		t.Fatal("the live send failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the listener answered HTTP %d, want 200", response.StatusCode)
	}
	var accepted listenerwire.SendResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&accepted); err != nil || accepted.EventID == "" {
		t.Fatal("the listener did not return a send response naming the event")
	}
	t.Logf("the listener accepted the send with HTTP 200 and event ID %q", accepted.EventID)
}

//nolint:paralleltest // the rig's requests send on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestLiveRevocationRejectsAnUnrelatedFinalRefusal(t *testing.T) {
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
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
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("the live test did not reject the unrelated final refusal")
	}
	if got := counter.trades.Load(); got != 1 {
		t.Errorf("the broker received %d trade requests, want one", got)
	}
	if got := len(o.taken()); got != 0 {
		t.Errorf("the origin received %d requests after the broker refused, want none", got)
	}
}

//nolint:paralleltest // the broker rig uses the shared HTTP client transport.
func TestLiveSendReportsTheEventIDAndTheBrokerRefusal(t *testing.T) {
	rig := ciphertest.NewRig(t)
	pane := registerPane(t, rig)
	eventID := uuid.NewString()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send" || r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(listenerwire.SendResponse{Envelope: listenerwire.Envelope{EventID: eventID}})
	}))
	t.Cleanup(origin.Close)
	env := pane.environment(t, rig).
		with("CIPHERCLIENT_LIVE_TARGET", "fixture-target").
		with("CIPHERCLIENT_LIVE_IDENTITY", "pane").
		with("ENVOY_URL", origin.URL)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the live test executable")
	}
	run := func(env environment) ([]byte, error) {
		cmd := exec.CommandContext(testwait.Context(t), binary, "-test.run=^TestLiveSend$", "-test.v")
		cmd.Env = env.list()
		return cmd.CombinedOutput()
	}
	output, err := run(env.with("CIPHERCLIENT_LIVE_SESSION", pane.session))
	if err != nil || !bytes.Contains(output, []byte(eventID)) {
		t.Error("successful probe did not report the listener's event ID")
	}
	credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{Getenv: env.getenv, Origin: origin.URL})
	if err != nil {
		t.Fatal("could not construct the unnamed control credential")
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, origin.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := credential.Transport(ownTransport(t)).RoundTrip(request)
	if response != nil {
		response.Body.Close()
	}
	var refused *cipherclient.RefusedError
	if !errors.As(err, &refused) || refused.PrintableText() == "" {
		t.Fatal("unnamed control did not receive a printable broker refusal")
	}
	output, err = run(env)
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 1 || !bytes.Contains(output, []byte(refused.PrintableText())) {
		t.Error("failed probe did not report the same printable broker refusal")
	}
}
