package main

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// rewritesRig is a sessionRewrites over a session registry of its own: its waits on a fake clock
// the row moves, each compare-and-swap of its session handle seen by sends and counted on its own
// envoy_session_consumer_repair_rewrites_total, and its lines in the harness's log. raw is the
// session bucket on the same connection, past the handle's wrapper.
type rewritesRig struct {
	harness  listenerDeliveryHarness
	clock    *clocktest.Fake
	sends    *bucketWriteProbe
	met      *metrics.Registry
	raw      natsgo.KeyValue
	rewrites *sessionRewrites
}

// session names a session of the row's.
func (r *rewritesRig) session(name string) string { return "ses_rewrites_" + name + "_" + id.New() }

// entry writes a writer's entry of sessionID through the raw handle - its registration time an hour
// before the fake's moment and a key this build does not know beside its own - and answers it as
// the bucket holds it.
func (r *rewritesRig) entry(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	value := fmt.Appendf(nil, `{"session_id":%q,"machine_id":"test-machine","updated_at":%d,"projects":null,"rewrite_row_unknown":{"kept":true}}`,
		sessionID, r.clock.Now().Add(-time.Hour).UnixMilli())
	revision, err := r.raw.Put(sessionID, value)
	if err != nil {
		t.Fatalf("write the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: revision, value: value}
}

func (r *rewritesRig) stored(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	entry, err := r.raw.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
}

func (r *rewritesRig) window(t *testing.T, keys ...string) *rewriteWindow {
	t.Helper()
	return newRewriteWindow(t, r.sends, r.met, keys...)
}

func (r *rewritesRig) warned(line, sessionID string) int {
	return len(edgeSessionLogLines(r.harness.logs.String(), "WARN", line, sessionID))
}

// requireLanded fails the row unless the entry of sessionID holds before's bytes at a revision
// written since.
func (r *rewritesRig) requireLanded(t *testing.T, sessionID string, before storedEntry, what string) {
	t.Helper()
	after := r.stored(t, sessionID)
	if after.revision <= before.revision {
		t.Errorf("%s: the entry of %s stands at revision %d, where it stood before: no rewrite landed", what, sessionID, after.revision)
	}
	if !bytes.Equal(after.value, before.value) {
		t.Errorf("%s: the entry of %s changed from %s to %s, want its bytes, its registration time and its unknown key kept", what, sessionID, before.value, after.value)
	}
}
