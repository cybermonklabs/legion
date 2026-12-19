//go:build testhooks

package main

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// rewriteWindow is what a row reads of a listener's rewrites from a point on: the compare-and-swaps
// of keys its session handle sent, how each ended, and the rise of its
// envoy_session_consumer_repair_rewrites_total beside them.
type rewriteWindow struct {
	sends   *bucketWriteProbe
	met     *metrics.Registry
	keys    []string
	from    int
	counted int64
}

func newRewriteWindow(t *testing.T, sends *bucketWriteProbe, met *metrics.Registry, keys ...string) *rewriteWindow {
	t.Helper()
	sends.mu.Lock()
	from := len(sends.attempts)
	sends.mu.Unlock()
	return &rewriteWindow{sends: sends, met: met, keys: keys, from: from, counted: repairRewritesCounted(t, met)}
}

func repairRewritesCounted(t *testing.T, met *metrics.Registry) int64 {
	t.Helper()
	return termCounter(t, met, "envoy_session_consumer_repair_rewrites_total", "")
}

// sent is the compare-and-swaps of the window's keys sent since it opened, those of key alone where
// key is named, and the count of each way they ended: "answered", "refused", "lost" for one that
// landed and whose answer did not come back, and "failed" for one that failed before it reached
// the server (bucketWriteProbe).
func (w *rewriteWindow) sent(key ...string) (int, map[string]int) {
	keys := w.keys
	if len(key) > 0 {
		keys = key
	}
	w.sends.mu.Lock()
	defer w.sends.mu.Unlock()
	outcomes := map[string]int{}
	sent := 0
	for _, attempt := range w.sends.attempts[w.from:] {
		if attempt.write.kind == "Update" && slices.Contains(keys, attempt.write.key) {
			sent++
			outcomes[attempt.outcome]++
		}
	}
	return sent, outcomes
}

// requireCounted fails the row unless the counter rose by exactly the compare-and-swaps the window
// saw sent, and at least least of them were sent.
func (w *rewriteWindow) requireCounted(t *testing.T, what string, least int) {
	t.Helper()
	sent, outcomes := w.sent()
	rise := repairRewritesCounted(t, w.met) - w.counted
	t.Logf("%s: %d compare-and-swaps of %v sent (%v); envoy_session_consumer_repair_rewrites_total +%d", what, sent, w.keys, outcomes, rise)
	if rise != int64(sent) {
		t.Errorf("%s: envoy_session_consumer_repair_rewrites_total rose by %d, want %d, one for each compare-and-swap sent (%v)", what, rise, sent, outcomes)
	}
	if sent < least {
		t.Errorf("%s: %d compare-and-swaps of %v were sent, want at least %d", what, sent, w.keys, least)
	}
}

// storedEntry is a session entry as the bucket holds it: its revision and its bytes.
type storedEntry struct {
	revision uint64
	value    []byte
}

// sessionStore reads and writes the session bucket on a connection of the row's own, past every
// listener's proxy and bucket wrapper.
type sessionStore struct {
	js natsgo.JetStreamContext
	kv natsgo.KeyValue
}

func openSessionStore(t *testing.T, url string) sessionStore {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	return sessionStore{js: js, kv: kv}
}

func (s sessionStore) entry(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	entry, err := s.kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
}

// writes is the last sequence of the session bucket's stream, which each write of the bucket moves
// by one; a row's session is the one session of its account.
func (s sessionStore) writes(t *testing.T) uint64 {
	t.Helper()
	info, err := s.js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	return info.State.LastSeq
}

// requireRewritten fails the row unless the entry of sessionID stands at a revision past before's
// with before's bytes, as a rewrite that landed leaves it: its registration time and every key of
// it, those this build does not know among them, as they were.
func (s sessionStore) requireRewritten(t *testing.T, sessionID string, before storedEntry, what string) storedEntry {
	t.Helper()
	after := s.entry(t, sessionID)
	if after.revision <= before.revision {
		t.Errorf("%s: the entry of %s stands at revision %d, where it stood before: no rewrite landed", what, sessionID, after.revision)
	}
	if !bytes.Equal(after.value, before.value) {
		t.Errorf("%s: the entry of %s changed from %s to %s, want its bytes kept", what, sessionID, before.value, after.value)
	}
	return after
}

// openInterestBucket is a handle of the interest bucket on a connection of the row's own.
func openInterestBucket(t *testing.T, url string) natsgo.KeyValue {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return kv
}

// requireOutcomes fails the row unless sent and outcomes are want's: the writes of a window, and
// how many of them ended each way.
func requireOutcomes(t *testing.T, what string, sent int, outcomes map[string]int, want map[string]int) {
	t.Helper()
	total := 0
	for _, n := range want {
		total += n
	}
	clean := map[string]int{}
	for outcome, n := range outcomes {
		if n > 0 {
			clean[outcome] = n
		}
	}
	if sent != total || !maps.Equal(clean, want) {
		t.Errorf("%s: %d compare-and-swaps sent, ending %v; want %d, ending %v", what, sent, clean, total, want)
	}
}
