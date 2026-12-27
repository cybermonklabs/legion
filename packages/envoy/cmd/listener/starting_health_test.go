package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startingSentinelRig(t *testing.T, sentinel func(t *testing.T, conn *natsgo.Conn)) (*bus.Client, *natsgo.Conn) {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if sentinel == nil {
		return client, conn
	}
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(context.Background(), consumernames.SessionBucketConfig(1)); err != nil {
		t.Fatal(err)
	}
	sentinel(t, conn)
	return client, conn
}

func writeSentinel(family string) func(t *testing.T, conn *natsgo.Conn) {
	return writeSentinelState(family, consumernames.CutoverDone)
}

func writeSentinelState(family, cutover string) func(t *testing.T, conn *natsgo.Conn) {
	return func(t *testing.T, conn *natsgo.Conn) {
		t.Helper()
		data, err := json.Marshal(consumernames.StoreState{Key: consumernames.SentinelKey, Family: family, Cutover: cutover, Boundary: 1})
		if err != nil {
			t.Fatal(err)
		}
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish("$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, data, natsgo.ExpectLastSequencePerSubject(0), natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAFreshStartWhoseSelectionRefusesSaysSoOnHealthz(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		sentinel func(t *testing.T, conn *natsgo.Conn)
		reason   string
		key      string
	}{
		{name: "no bucket", reason: "missing"},
		{name: "before the cutover", sentinel: writeSentinelState(consumernames.SessionFamily, ""), reason: "cutover not done", key: consumernames.SentinelKey},
		{name: "rolled back", sentinel: writeSentinelState(consumernames.SessionFamily, consumernames.CutoverRolledBack), reason: "cutover not done", key: consumernames.SentinelKey},
		{name: "malformed", sentinel: storeStreamInfoOverTheSentinel, reason: "malformed", key: consumernames.SentinelKey},
		{name: "absent", sentinel: func(*testing.T, *natsgo.Conn) {}, reason: "absent", key: consumernames.SentinelKey},
		{name: "another family", sentinel: writeSentinel(consumernames.DispatchFamily), reason: "another family", key: consumernames.SentinelKey},
		{name: "control: a sound sentinel", sentinel: writeSentinel(consumernames.SessionFamily)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := startingSentinelRig(t, tc.sentinel)
			var deps atomic.Pointer[listenerDeps]
			var starting atomic.Pointer[bus.Client]
			starting.Store(client)
			recorder := httptest.NewRecorder()
			healthzHandler(&deps, nil, &starting, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			var body map[string]any
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if tc.reason == "" {
				if recorder.Code != http.StatusServiceUnavailable || body["status"] != "starting" {
					t.Fatalf("control: /healthz = %d %v; want 503 starting", recorder.Code, body)
				}
				return
			}
			key, _ := body["key"].(string)
			if recorder.Code != http.StatusServiceUnavailable || body["status"] != "not_ready" || key != tc.key ||
				body["bucket"] != consumernames.SessionBucket || body["reason"] != tc.reason {
				t.Fatalf("/healthz = %d %v; want 503 not_ready naming %q of %s, %s", recorder.Code, body, tc.key, consumernames.SessionBucket, tc.reason)
			}
		})
	}
}

func TestAStartWaitingForARequiredBucketSaysWaitingBeforeNotReady(t *testing.T) {
	t.Parallel()
	client, _ := startingSentinelRig(t, nil)
	var deps atomic.Pointer[listenerDeps]
	var starting atomic.Pointer[bus.Client]
	starting.Store(client)
	type answer struct {
		Status  string   `json:"status"`
		Bucket  string   `json:"bucket"`
		Reason  string   `json:"reason"`
		Missing []string `json:"missing_buckets"`
	}
	healthz := func(bucket string) (int, answer) {
		t.Helper()
		missing := &missingBuckets{}
		missing.observe(bucketReads{missing: []string{bucket}})
		recorder := httptest.NewRecorder()
		healthzHandler(&deps, missing, &starting, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body answer
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("read /healthz %q: %v", recorder.Body.String(), err)
		}
		return recorder.Code, body
	}
	if code, body := healthz(bus.InterestBucket); code != http.StatusServiceUnavailable || body.Status != "waiting" || !slices.Equal(body.Missing, []string{bus.InterestBucket}) {
		t.Fatalf("/healthz of a fresh start waiting for %s with no selection bucket = %d %+v; want 503 waiting naming %s in missing_buckets, before not_ready",
			bus.InterestBucket, code, body, bus.InterestBucket)
	}
	if code, body := healthz(optionalCopiedBucket); code != http.StatusServiceUnavailable || body.Status != "not_ready" ||
		body.Bucket != consumernames.SessionBucket || body.Reason != "missing" {
		t.Fatalf("control: /healthz of a fresh start with only %s missing and no selection bucket = %d %+v; want 503 not_ready naming %s missing",
			optionalCopiedBucket, code, body, consumernames.SessionBucket)
	}
}

// The lease holder's preparation of its durable logs the sentinel's refusal once per change, not
// once per attempt: one line, naming the reason, across every attempt over an absent sentinel, and
// one more once the operator writes the sentinel and the durable is created. The control is the
// preparation's own retry line, which names no key.
func TestTheHoldersPreparationLogsTheSentinelsRefusalOncePerChange(t *testing.T) {
	t.Parallel()
	client, conn := startingSentinelRig(t, func(*testing.T, *natsgo.Conn) {})
	var log logtest.Buffer
	receiver := &durableReceiver{durableReceiverOptions: durableReceiverOptions{
		client:   client,
		consumer: bus.ListenerDurable("starting-sentinel-" + id.New()),
		logger:   logging.NewWithWriter("test", &log),
		timing:   receiveConfig{durablePoll: 20 * time.Millisecond, alarmAfter: time.Hour, alarmEvery: time.Hour},
	}}
	done := make(chan error, 1)
	go func() {
		_, err := receiver.prepare(context.Background(), durableReceivable, nil)
		done <- err
	}()
	const waits, cleared = "the listener's durable waits on the selection bucket's sentinel", "no longer refuses the listener's durable"
	for deadline := time.Now().Add(10 * time.Second); strings.Count(log.String(), waits) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the preparation logged no sentinel refusal within 10 s: %s", log.String())
		}
	}
	time.Sleep(300 * time.Millisecond)
	if strings.Count(log.String(), "durable consumer preparation failed; retrying") == 0 {
		t.Fatal("control: the preparation's own retry line is missing")
	}
	writeSentinel(consumernames.SessionFamily)(t, conn)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the preparation once the sentinel was written: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the preparation did not end within 20 s of the sentinel's write")
	}
	if got := strings.Count(log.String(), waits); got != 1 || strings.Count(log.String(), `"reason":"absent"`) != 1 || strings.Count(log.String(), cleared) != 1 {
		t.Fatalf("the preparation logged the refusal %d times and its end %d times; want each once:\n%s", got, strings.Count(log.String(), cleared), log.String())
	}
}
