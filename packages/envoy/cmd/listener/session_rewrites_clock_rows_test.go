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

type rewritesRig struct {
	harness  listenerDeliveryHarness
	clock    *clocktest.Fake
	sends    *bucketWriteProbe
	met      *metrics.Registry
	raw      natsgo.KeyValue
	rewrites *sessionRewrites
}

func (r *rewritesRig) session(name string) string { return "ses_rewrites_" + name + "_" + id.New() }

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
