//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

var heartbeatCounterNames = map[string]string{
	"Registrations":                 "envoy_listener_registrations_total",
	"FullRegistrationWrites":        "envoy_listener_full_registration_writes_total",
	"RecordWrites":                  "envoy_listener_record_writes_total",
	"EdgeSessionWrites":             "envoy_edge_session_writes_total",
	"KnownSessionReapWrites":        "envoy_known_session_reap_writes_total",
	"SessionConsumerRepairRewrites": "envoy_session_consumer_repair_rewrites_total",
}

// A counter window counts distinct attempts through the bucket wrappers and checks their
// outcomes against the streams separately. In particular, a committed write with a lost answer
// is one attempt, not a stored message plus a second count for the lost answer.
type counterWindow struct {
	r         *termWeightRig
	counts    map[string]int64
	sequences [3]uint64
	outside   [3]int64
}

func heartbeatCounterSamples(t *testing.T, met *metrics.Registry) map[string]int64 {
	t.Helper()
	values, err := readHeartbeatCounterSamples(met)
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func readHeartbeatCounterSamples(met *metrics.Registry) (map[string]int64, error) {
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		return nil, fmt.Errorf("GET /metrics answered %d: %s", recorder.Code, recorder.Body.String())
	}
	text := recorder.Body.String()
	values := map[string]int64{}
	for field, name := range heartbeatCounterNames {
		labels := []string{""}
		switch field {
		case "Registrations":
			labels = []string{`{path="full"}`, `{path="unchanged"}`}
		case "FullRegistrationWrites":
			labels = []string{`{bucket="sessions"}`, `{bucket="interests"}`, `{bucket="known_sessions"}`}
		case "RecordWrites":
			labels = []string{`{term="clean_stop"}`, `{term="unsubscribe"}`, `{term="interest_admin_delete"}`, `{term="role_claim"}`, `{term="edge_prune"}`}
		case "EdgeSessionWrites":
			labels = []string{`{kind="renewal"}`, `{kind="gap_mark_set"}`, `{kind="gap_mark_clear"}`}
		}
		for _, label := range labels {
			value, err := readTermCounter(text, name, label)
			if err != nil {
				return nil, err
			}
			values[field+label] = value
		}
	}
	return values, nil
}

func counterSequences(t *testing.T, r *productionCounterRig) [3]uint64 {
	t.Helper()
	sequences, err := readCounterSequences(r)
	if err != nil {
		t.Fatal(err)
	}
	return sequences
}

// readCounterSequences is the last sequence of the session, interest and known-session streams,
// in that order, or the stream read that failed.
func readCounterSequences(r *productionCounterRig) ([3]uint64, error) {
	var sequences [3]uint64
	for index, bucket := range []string{bus.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		info, err := r.client.JS().StreamInfo("KV_" + bucket)
		if err != nil {
			return sequences, fmt.Errorf("read the stream of %s: %w", bucket, err)
		}
		sequences[index] = info.State.LastSeq
	}
	return sequences, nil
}

func startCounterWindow(t *testing.T, r *termWeightRig) *counterWindow {
	t.Helper()
	r.resetWrites()
	return &counterWindow{r: r, counts: heartbeatCounterSamples(t, r.met), sequences: counterSequences(t, r.productionCounterRig)}
}

// startCounterWindowInHook is startCounterWindow for a seam hook, which may run off the test
// goroutine: a stream it cannot read is reported, and the window starts from what it read, so the
// hook returns and the delete it runs inside goes on.
func startCounterWindowInHook(t *testing.T, r *termWeightRig) *counterWindow {
	r.resetWrites()
	sequences, err := readCounterSequences(r.productionCounterRig)
	if err != nil {
		t.Errorf("start the counter window in a hook: %v", err)
	}
	counts, err := readHeartbeatCounterSamples(r.met)
	if err != nil {
		t.Errorf("read counters in a hook: %v", err)
	}
	return &counterWindow{r: r, counts: counts, sequences: sequences}
}

func (w *counterWindow) probes() [3]*bucketWriteProbe {
	return [3]*bucketWriteProbe{w.r.sessionWrites, w.r.interestWrites, w.r.knownWrites}
}

func (w *counterWindow) sent(buckets ...int) int64 {
	var sent int64
	probes := w.probes()
	for _, bucket := range buckets {
		sent += probes[bucket].writes.Load()
	}
	return sent
}

func (w *counterWindow) outcomes(t *testing.T) [3]map[string]int64 {
	t.Helper()
	sequences := counterSequences(t, w.r.productionCounterRig)
	var outcomes [3]map[string]int64
	for index, probe := range w.probes() {
		outcomes[index] = map[string]int64{}
		probe.mu.Lock()
		for _, attempt := range probe.attempts {
			outcomes[index][attempt.outcome]++
		}
		probe.mu.Unlock()
		answered, lost := outcomes[index]["answered"], outcomes[index]["lost"]
		refused, failed := outcomes[index]["refused"], outcomes[index]["failed"]
		if sent := probe.writes.Load(); sent != answered+lost+refused+failed {
			t.Errorf("bucket %d seam recorded %d sends but outcomes sum to %d", index, sent, answered+lost+refused+failed)
		}
		if stored := int64(sequences[index]-w.sequences[index]) - w.outside[index]; stored != answered+lost {
			t.Errorf("bucket %d stored %d messages, want %d answered plus %d committed with lost answers; %d refused and %d failed attempts store nothing",
				index, stored, answered, lost, refused, failed)
		}
		t.Logf("bucket %d: distinct sends=%d answered=%d lost=%d refused=%d failed=%d outside=%d", index, probe.writes.Load(), answered, lost, refused, failed, w.outside[index])
	}
	return outcomes
}

func (w *counterWindow) require(t *testing.T, want map[string]int64) {
	t.Helper()
	after := heartbeatCounterSamples(t, w.r.met)
	for series, before := range w.counts {
		if got := after[series] - before; got != want[series] {
			t.Errorf("%s moved by %d, want %d distinct attempts of its own term", series, got, want[series])
		}
	}
	w.outcomes(t)
}

func fullCounterWants(w *counterWindow, full, unchanged int64) map[string]int64 {
	return map[string]int64{
		`Registrations{path="full"}`:                      full,
		`Registrations{path="unchanged"}`:                 unchanged,
		`FullRegistrationWrites{bucket="sessions"}`:       w.sent(0) - unchanged,
		`FullRegistrationWrites{bucket="interests"}`:      w.sent(1),
		`FullRegistrationWrites{bucket="known_sessions"}`: w.sent(2),
	}
}
