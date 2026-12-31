package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
			fresh, _ := startingSentinelRig(t, tc.sentinel)
			client, err := bus.Connect([]string{fresh.Connection().ConnectedUrl()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			var deps atomic.Pointer[listenerDeps]
			var starting atomic.Pointer[startingListener]
			starting.Store(&startingListener{client: client, consumerNames: consumernames.ModeFresh})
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
	var starting atomic.Pointer[startingListener]
	starting.Store(&startingListener{client: client, consumerNames: consumernames.ModeFresh})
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
