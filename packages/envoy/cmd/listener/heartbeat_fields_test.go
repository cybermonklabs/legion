package main

// The fields of a registration's body that change nothing the full path keeps, and those only
// the session's entry holds.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
)

// requireOneEntryWrite fails the row unless the bucket writes writes counted moved, since a
// snapshot taken before what, by one write of the session bucket and none of the interest or
// known-session bucket.
func requireOneEntryWrite(t *testing.T, writes *termBucketWrites, before [3]int64, what string) {
	t.Helper()
	if moved := termWriteDifference(writes.snapshot(t), before); moved != [3]int64{1, 0, 0} {
		t.Errorf("%s wrote the session, interest and known-session buckets %v times, want [1 0 0]: one write of the entry and nothing else", what, moved)
	}
}

// admissionToken is the admission token of sessionID's entry as the session bucket holds it.
func admissionToken(t *testing.T, entries sessionStore, sessionID string) string {
	t.Helper()
	entry, err := session.DecodeEntry(sessionID, entries.entry(t, sessionID).value)
	if err != nil {
		t.Fatalf("decode the entry of %s: %v", sessionID, err)
	}
	return entry.AdmissionToken
}

// requireNewAdmissionToken fails the row unless after, the admission token sessionID's entry holds
// after what, is one id.New writes, 128 random bits in lower hex, and is not before, the one it held
// before what. Every admitted registration writes a new token, an unchanged heartbeat
// (registerUnchanged) as well as a full registration, since the absence census reads a session
// whose token stops changing as absent (internal/census, population.reconcile).
func requireNewAdmissionToken(t *testing.T, sessionID, before, after, what string) {
	t.Helper()
	if len(after) != 32 || strings.Trim(after, "0123456789abcdef") != "" || after == before {
		t.Errorf("after %s the entry of %s holds admission token %q, and before it %q: want a new 128-bit lower-hex token, since the absence census reads a session whose token stops changing as absent", what, sessionID, after, before)
	}
}

// TestAHeartbeatWithAMovedResumePointIsUnchanged sends heartbeats of a kept session whose resume
// point (delivery.resume, the stream and sequence the plugin last received) moves at each: its
// sequence moves on, then it is left out, then it names another stream. The unchanged path reads
// no stream, so a point of the stream the kept answer names, at any sequence, and a point left
// out are no change: each such heartbeat takes the unchanged path by registerBody's two oracles,
// writes the session bucket once, the entry holding a new admission token, and the interest and
// known-session buckets not at all, as the publishes on their $KV subjects show
// (observeTermBucketWrites), and is answered what the heartbeat that found the session kept was.
// A point that names another stream is answered a gap by the full path whatever consumer it finds
// (sessionDelivery.resumeGap), and the kept answer holds the stream to compare it with
// (keptRegistration.resumesAnotherStream): that heartbeat takes the full path and is answered gap
// true, and the one after it, whose point is left out again, takes the unchanged path once more
// and is answered gap false.
// If this test fails because it is brittle, delete it.
func TestAHeartbeatWithAMovedResumePointIsUnchanged(t *testing.T) {
	t.Parallel()
	c := newCauseCase(t, causeRigConfig{})
	writes := observeTermBucketWrites(t, c.a.harness.client.Conn, c.url)
	entries := openSessionStore(t, c.url)
	s := newCauseSession(t, "resume", "notifications.team.resume")
	first := c.register(t, s, "the first registration", wantFullPath)
	if first.Delivery == nil || first.Delivery.StreamID == "" {
		t.Fatalf("the first registration of %s answered no stream id: %s", s.id, first.raw)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	kept := c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)

	delivery := func(resume map[string]any) map[string]any {
		moved := map[string]any{"consumer": true, "epoch": "epoch-1"}
		if resume != nil {
			moved["resume"] = resume
		}
		return moved
	}
	gapOf := func(answer subscribeAnswer) bool {
		return answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
	}
	for _, move := range []struct {
		what   string
		resume map[string]any
	}{
		{"a heartbeat naming a resume point", map[string]any{"stream_id": first.Delivery.StreamID, "seq": 1}},
		{"a heartbeat whose resume point's sequence moved on", map[string]any{"stream_id": first.Delivery.StreamID, "seq": 7}},
		{"a heartbeat whose resume point is left out again", nil},
	} {
		s.body = s.body.with("delivery", delivery(move.resume))
		before, token := writes.snapshot(t), admissionToken(t, entries, s.id)
		answer := c.register(t, s, move.what, wantUnchangedPath)
		requireOneEntryWrite(t, writes, before, move.what)
		requireNewAdmissionToken(t, s.id, token, admissionToken(t, entries, s.id), move.what)
		if answer.raw != kept.raw {
			t.Errorf("%s of %s was answered %s, want what the kept heartbeat was answered, %s", move.what, s.id, answer.raw, kept.raw)
		}
	}

	what := "a heartbeat whose resume point names another stream"
	s.body = s.body.with("delivery", delivery(map[string]any{"stream_id": "a-stream-before-this-one", "seq": 3}))
	if answer := c.register(t, s, what, wantFullPath); !gapOf(answer) {
		t.Errorf("%s of %s was answered %s, want gap true: the full path answers a resume point of another stream a gap", what, s.id, answer.raw)
	}
	what = "the heartbeat after it, whose resume point is left out again"
	s.body = s.body.with("delivery", delivery(nil))
	before, token := writes.snapshot(t), admissionToken(t, entries, s.id)
	answer := c.register(t, s, what, wantUnchangedPath)
	requireOneEntryWrite(t, writes, before, what)
	requireNewAdmissionToken(t, s.id, token, admissionToken(t, entries, s.id), what)
	if gapOf(answer) {
		t.Errorf("%s of %s was answered %s, want gap false", what, s.id, answer.raw)
	}
}

// TestAChangeOfAFieldOnlyTheEntryHoldsMakesOneWrite changes, one at a time, each field of the
// registration only the session's entry holds (subscribeFieldClasses: fieldRidesEntryWrite, and
// fieldRidesEntryWriteWhileConsumer while delivery.consumer is true). Each such heartbeat takes the
// unchanged path by registerBody's two oracles and writes the session bucket once, the entry
// holding the new value and a new admission token, and the interest and known-session buckets not
// at all, as the publishes on their $KV subjects show. While delivery.consumer is false a change
// of plugin or plugin_version runs the full path and is answered as the full path answers it: 200
// for a build that still reads a relay frame it did not ask for, 409 not_requested for another
// plugin and for a build below that reader's minimum (consumerFor, readsUnaskedRelay), after which
// nothing is kept.
func TestAChangeOfAFieldOnlyTheEntryHoldsMakesOneWrite(t *testing.T) {
	t.Parallel()
	t.Run("with delivery.consumer true", func(t *testing.T) {
		t.Parallel()
		fieldsRowConsumer(t)
	})
	t.Run("with delivery.consumer false", func(t *testing.T) {
		t.Parallel()
		fieldsRowNoConsumer(t)
	})
}

// fieldsRowConsumer is the row of each field only the entry holds, changed alone while
// delivery.consumer is true.
func fieldsRowConsumer(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	writes := observeTermBucketWrites(t, c.a.harness.client.Conn, c.url)
	entries := openSessionStore(t, c.url)
	place := func(pane string) map[string]any {
		return map[string]any{"socket": "/tmp/tmux-fields/default", "server_pid": "4242", "session_name": "fields", "window_id": "@1", "window_index": 1, "window_name": "fields", "pane_id": pane, "pane_index": 0}
	}
	s := newCauseSession(t, "fields", "notifications.team.fields")
	s.body = s.body.with("plugin", consumerPluginPackage).with("plugin_version", consumerPluginMinimumVersion).
		with("host", "fields-host-1").with("tmux_place", place("%1"))
	c.keep(t, s)

	changes := map[string]struct {
		value  any
		stored func(session.SessionEntry) bool
	}{
		"host":            {"fields-host-2", func(e session.SessionEntry) bool { return e.Host == "fields-host-2" }},
		"machine_label":   {"fields-machine-2", func(e session.SessionEntry) bool { return e.MachineLabel == "fields-machine-2" }},
		"tmux_place":      {place("%2"), func(e session.SessionEntry) bool { return e.TmuxPlace != nil && e.TmuxPlace.PaneID == "%2" }},
		"self_subscribed": {false, func(e session.SessionEntry) bool { return !e.SelfSubscribed }},
		"plugin":          {"@example/fields-plugin", func(e session.SessionEntry) bool { return e.Plugin == "@example/fields-plugin" }},
		"plugin_version":  {"99.1.0", func(e session.SessionEntry) bool { return e.PluginVersion == "99.1.0" }},
	}
	var fields []string
	for field, class := range subscribeFieldClasses {
		if class == fieldRidesEntryWrite || class == fieldRidesEntryWriteWhileConsumer {
			fields = append(fields, field)
		}
	}
	slices.Sort(fields)
	for _, field := range fields {
		change, ok := changes[field]
		if !ok {
			t.Errorf("subscribe field %s rides the entry's one write, and the row changes it nowhere", field)
			continue
		}
		what := "a heartbeat whose " + field + " alone changed"
		s.body = s.body.with(field, change.value)
		before, token := writes.snapshot(t), admissionToken(t, entries, s.id)
		c.register(t, s, what, wantUnchangedPath)
		requireOneEntryWrite(t, writes, before, what)
		stored := entries.entry(t, s.id)
		entry, err := session.DecodeEntry(s.id, stored.value)
		if err != nil {
			t.Fatalf("decode the entry of %s: %v", s.id, err)
		}
		requireNewAdmissionToken(t, s.id, token, entry.AdmissionToken, what)
		if !change.stored(entry) {
			t.Errorf("after %s the entry of %s is %s, want it to hold %s %v", what, s.id, stored.value, field, change.value)
		}
	}
}

// fieldsRowNoConsumer is the row of plugin and plugin_version changed while delivery.consumer is
// false, on a session whose plugin reads a relay frame it did not ask for and so is given a
// consumer all the same.
func fieldsRowNoConsumer(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "fields_no_consumer", "notifications.team.fields")
	s.body = s.body.with("delivery", map[string]any{"consumer": false}).
		with("plugin", consumerPluginPackage).with("plugin_version", consumerPluginMinimumVersion)
	c.keep(t, s)

	refused := causeWant{path: causeFull, status: http.StatusConflict, reason: deliveryReasonNotRequested}
	for _, change := range []struct {
		field, value string
		want         causeWant
	}{
		{"plugin_version", "99.0.0", wantFullPath},
		{"plugin", "@example/fields-plugin", refused},
		{"plugin_version", "13.0.0", refused},
	} {
		changed := s.body.with(change.field, change.value)
		what := fmt.Sprintf("a registration whose %s changed to %s while delivery.consumer is false", change.field, change.value)
		c.registerBody(t, s, changed, what, change.want)
		if change.want.status == http.StatusOK {
			s.body = changed
			c.register(t, s, "the heartbeat after "+what, wantUnchangedPath)
			continue
		}
		c.fullThenUnchanged(t, s, "the refusal of "+what+", which kept nothing")
	}
}
