package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener started with ENVOY_WEBHOOK_REDELIVERY=on sweeps the App webhook's deliveries on
// GitHub (the githubtest stand-in, which takes only an App JWT of the configured client ID and
// key), and sends GitHub nothing until a Dispatch of this release opens the sweep's gate
// (redeliver.Sweeper.Gate): with no gate in the bucket its sweeps log the closed gate and list
// nothing. Once the gate is open it asks GitHub once to redeliver a delivery whose attempt failed,
// a later sweep reads GitHub's OK redelivery and closes the delivery's record in
// envoy_webhook_redelivery, a sweep that starts after that writes the cursor and asks nothing more,
// /metrics counts the one redelivery request and the listings, and its start line names the App's
// client ID, the interval and the hook, and its output no part of the key. The prompt build waits
// 250 ms between sweeps (webhookRedeliveryIntervalBuild); the row waits for the record and the
// cursor it reads, never for a span.
//
// Fails if main starts no sweep with the setting on, sends GitHub anything before the gate opens,
// signs with another client ID or key, reads the API base from anywhere but the setting, keeps
// state in another bucket or under a hook nobody set, asks GitHub for one delivery twice, counts the
// sweep's requests on no registry the listener serves, or logs the key.
func TestTheListenerSweepRedeliversAFailedWebhookDeliveryOnceAndWritesItsCursor(t *testing.T) {
	t.Parallel()
	const clientID = "Iv1.listener-sweep"
	key, pem := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	failed := github.Record(githubtest.Attempt{GUID: "guid-listener-sweep", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	encodedKey := base64.StdEncoding.EncodeToString([]byte(pem))

	uri := testnats.URL(t)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "webhook-redelivery-sweep",
		webhookRedeliveryEnv+"=on",
		webhookRedeliveryClientIDEnv+"="+clientID,
		webhookRedeliveryKeyEnv+"="+encodedKey,
		webhookRedeliveryAPIBaseEnv+"="+github.URL())
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)

	conn, err := natsgo.Connect(uri, natsgo.Name("listener-test-webhook-redelivery"))
	if err != nil {
		t.Fatalf("connect the test's client: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	// The bucket is read, never opened: a lookup creates nothing, so a listener that kept its state
	// anywhere else leaves this row waiting for a bucket that never appears.
	read := func(key string, into any) (string, bool) {
		state, err := js.KeyValue(bus.WebhookRedeliveryBucket)
		if err != nil {
			return fmt.Sprintf("bucket %s: %v", bus.WebhookRedeliveryBucket, err), false
		}
		entry, err := state.Get(key)
		if err != nil {
			return fmt.Sprintf("key %s: %v", key, err), false
		}
		if err := json.Unmarshal(entry.Value(), into); err != nil {
			t.Fatalf("decode %s of %s: %v: %s", key, bus.WebhookRedeliveryBucket, err, entry.Value())
		}
		return string(entry.Value()), true
	}
	// Until a Dispatch of this release opens the gate, each sweep logs the closed gate and sends
	// GitHub nothing. The gate is then opened for an hour in the bucket the listener's sweeps made,
	// as Dispatch writes it: the key gate, whose until the sweep reads.
	testwait.Until(t, "two sweeps to find the gate closed", func() (string, bool) {
		output := listener.Output.String()
		return output, strings.Count(output, sweepGateClosedLine) >= 2
	})
	if got := github.Requests(); len(got) != 0 || github.Listings() != 0 {
		t.Fatalf("with the gate closed the listener sent GitHub %d listings and the redelivery requests %v; want none", github.Listings(), got)
	}
	// At start the sweep warns which key it waits on, so a hook set on one program and not the other
	// shows in both programs' logs.
	const gateKeyWarning = `"level":"WARN","msg":"webhook redelivery gate: this sweep sends only while a Dispatch of this release keeps this key open, so that Dispatch's DISPATCH_REDELIVERY_HOOK must equal ENVOY_WEBHOOK_REDELIVERY_HOOK"`
	if output := listener.Output.String(); !strings.Contains(output, gateKeyWarning) || !strings.Contains(output, `"key":"gate"`) {
		t.Fatalf("the listener did not warn which key its sweep waits on, want %s with \"key\":\"gate\":\n%s", gateKeyWarning, output)
	}
	state, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	if err != nil {
		t.Fatalf("look up the redelivery bucket the listener made: %v", err)
	}
	gate := fmt.Sprintf(`{"until":%q,"holder":"listener-test","epoch":1}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if _, err := state.Put("gate", []byte(gate)); err != nil {
		t.Fatalf("open the gate: %v", err)
	}

	// With no hook set, the sweep keeps legion-envoy's state under the bucket's unprefixed keys.
	recordKey := "guid." + failed.GUID
	var record struct {
		Attempts  int  `json:"attempts"`
		Delivered bool `json:"delivered"`
	}
	testwait.Until(t, "a sweep to read GitHub's OK redelivery and close the delivery's record", func() (string, bool) {
		value, ok := read(recordKey, &record)
		return value, ok && record.Delivered
	})
	closedAt := time.Now()
	if record.Attempts != 1 {
		t.Errorf("the closed record counts %d redelivery requests, want 1", record.Attempts)
	}

	var cursor struct {
		At time.Time `json:"at"`
	}
	testwait.Until(t, "a sweep that started after the record closed to complete and write the cursor", func() (string, bool) {
		value, ok := read("cursor", &cursor)
		return value, ok && cursor.At.After(closedAt)
	})
	if got, want := github.Requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Errorf("GitHub got redelivery requests %v, want %v once", got, want)
	}
	// The listener's /metrics carries the sweep's counter of its GitHub requests, the one
	// redelivery request among them.
	status, page := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics answered %d:\n%s", status, page)
	}
	redeliveries, listings := -1, 0
	for line := range strings.SplitSeq(page, "\n") {
		if !strings.HasPrefix(line, redeliver.RequestsMetric+"{") {
			continue
		}
		count, err := strconv.Atoi(line[strings.LastIndexByte(line, ' ')+1:])
		if err != nil {
			t.Fatalf("a sample of %s holds no whole count: %s", redeliver.RequestsMetric, line)
		}
		switch {
		case strings.Contains(line, `call="redeliver"`):
			redeliveries = max(redeliveries, 0) + count
		case strings.Contains(line, `call="list"`):
			listings += count
		}
	}
	if redeliveries != 1 || listings < 2 {
		t.Errorf("/metrics counts %d redelivery requests and %d listings on %s, want 1 and at least the 2 sweeps read above:\n%s",
			redeliveries, listings, redeliver.RequestsMetric, page)
	}

	output := listener.Output.String()
	starts := sweepStarts(output)
	for _, start := range starts {
		if interval, err := time.ParseDuration(start.Interval); start.Level != "INFO" || start.AppClientID != clientID || err != nil || interval <= 0 ||
			start.Hook == nil || *start.Hook != "" || start.APIBase != github.URL() || start.KeyFrom != "env" || start.KeyFile != nil || start.PublicKey != publicKeySHA256(t, key) {
			t.Errorf("the start line does not name INFO, client ID %s, a positive interval, an empty hook, the API base %s, key_from env with no key_file and the key %s: %s",
				clientID, github.URL(), publicKeySHA256(t, key), start.line)
		}
	}
	if len(starts) != 1 {
		t.Errorf("the listener logged %d start lines for the sweep, want 1", len(starts))
	}
	// Each full line of the key's PEM body, and the base64 the setting carried, whole and in part. A
	// PEM's last line can be a few characters, which any output might hold, so it is left out.
	pemLines := strings.Split(strings.TrimSpace(pem), "\n")
	parts := []string{encodedKey, encodedKey[:40]}
	for _, line := range pemLines[1 : len(pemLines)-1] {
		if len(line) == 64 {
			parts = append(parts, line)
		}
	}
	for _, part := range parts {
		if strings.Contains(output, part) {
			t.Fatalf("the listener's output carries the App's key (%d bytes of it)", len(part))
		}
	}
}

// sweepGateClosedLine is what each sweep logs while no Dispatch of this release holds the gate open.
const sweepGateClosedLine = `"msg":"webhook redelivery gate closed: no Dispatch of the release that moved the sweep here holds the lease of the sweep Dispatch ran before, so this sweep sends GitHub nothing"`

// sweepStart is the sweep's start line, and line its text.
type sweepStart struct {
	Msg         string  `json:"msg"`
	Level       string  `json:"level"`
	AppClientID string  `json:"app_client_id"`
	Interval    string  `json:"interval"`
	Hook        *string `json:"hook"`
	APIBase     string  `json:"github_api_base"`
	KeyFrom     string  `json:"key_from"`
	KeyFile     *string `json:"key_file"`
	PublicKey   string  `json:"public_key_sha256"`
	line        string
}

// sweepStarts is each start line of the sweep in output, a listener's.
func sweepStarts(output string) []sweepStart {
	var starts []sweepStart
	for line := range strings.SplitSeq(output, "\n") {
		var start sweepStart
		if json.Unmarshal([]byte(line), &start) != nil || !strings.HasPrefix(start.Msg, webhookRedeliveryEnv+"=on:") {
			continue
		}
		start.line = line
		starts = append(starts, start)
	}
	return starts
}

// A listener whose App key is in the file ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE names says so on
// its start line (key_from=file, key_file, the key's public_key_sha256), signs its sweeps' requests
// with the key the file holds, and, once the file holds another key, signs the requests of the
// sweeps after with that one, with no restart, saying so in one INFO line. Its output carries no
// byte of either key. The prompt build sweeps every 250 ms (webhookRedeliveryIntervalBuild); the
// row waits for the requests it reads, never for a span.
//
// Fails if the listener does not start on a key file, names the wrong source on its start line,
// signs with a key the file no longer holds once a sweep has seen the change, needs a restart to
// take the new key, or logs a key.
func TestWebhookRedeliveryListenerSignsWithItsRotatedKeyFileWithoutARestart(t *testing.T) {
	t.Parallel()
	const clientID = "Iv1.listener-key-file"
	oldKey, oldPEM := githubtest.Key(t)
	newKey, newPEM := rotatedAppKey(t)
	github := newSigningGitHub(t)
	path := filepath.Join(t.TempDir(), "private-key.pem")
	writeAppKeyFile(t, path, oldPEM)

	uri := testnats.URL(t)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "webhook-redelivery-key-file",
		webhookRedeliveryEnv+"=on",
		webhookRedeliveryClientIDEnv+"="+clientID,
		appKeyFileSetting+"="+path,
		webhookRedeliveryAPIBaseEnv+"="+github.URL())
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	testwait.Until(t, "a sweep to find the gate closed", func() (string, bool) {
		output := listener.Output.String()
		return output, strings.Contains(output, sweepGateClosedLine)
	})
	starts := sweepStarts(listener.Output.String())
	if len(starts) != 1 {
		t.Fatalf("the listener logged %d start lines for the sweep, want 1", len(starts))
	}
	if start := starts[0]; start.KeyFrom != "file" || start.KeyFile == nil || *start.KeyFile != path || start.PublicKey != publicKeySHA256(t, oldKey) {
		t.Errorf("the start line does not name key_from file, key_file %s and the key %s: %s", path, publicKeySHA256(t, oldKey), start.line)
	}

	conn, err := natsgo.Connect(uri, natsgo.Name("listener-test-webhook-redelivery-key-file"))
	if err != nil {
		t.Fatalf("connect the test's client: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	if err != nil {
		t.Fatalf("look up the redelivery bucket the listener made: %v", err)
	}
	gate := fmt.Sprintf(`{"until":%q,"holder":"listener-test","epoch":1}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
	if _, err := state.Put("gate", []byte(gate)); err != nil {
		t.Fatalf("open the gate: %v", err)
	}

	signers := func() []int {
		var by []int
		for _, token := range github.Tokens() {
			by = append(by, signedBy(token, oldKey, newKey))
		}
		return by
	}
	testwait.Until(t, "a sweep's request to GitHub", func() (string, bool) {
		by := signers()
		return fmt.Sprintf("signers %v", by), len(by) > 0
	})
	if by := signers(); slices.ContainsFunc(by, func(signer int) bool { return signer != 0 }) {
		t.Fatalf("before the rotation the requests are signed by keys %v, want 0 alone, the key the file held at the start", by)
	}
	writeAppKeyFile(t, path, newPEM)
	var rotated int
	testwait.Until(t, "a request signed with the rotated key, and one after it", func() (string, bool) {
		by := signers()
		rotated = slices.Index(by, 1)
		return fmt.Sprintf("signers %v", by), rotated >= 0 && len(by) > rotated+1
	})
	if by := signers(); slices.ContainsFunc(by[rotated:], func(signer int) bool { return signer != 1 }) {
		t.Errorf("from the first request signed with the rotated key on, the requests are signed by keys %v, want 1 alone", by[rotated:])
	}
	output := listener.Output.String()
	if changed := strings.Count(output, `"msg":"webhook redelivery App key changed`); changed != 1 {
		t.Errorf("the listener logged %d lines that the App key changed, want 1", changed)
	}
	requireNoKeyText(t, output, oldPEM, newPEM)
}
