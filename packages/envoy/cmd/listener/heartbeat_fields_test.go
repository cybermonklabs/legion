package main

// The fields of a registration's body that change nothing the full path keeps, and those only
// the session's entry holds.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
// no stream, so a point of the stream the kept answer names, at a sequence the listener's held
// first sequence does not pass (this rig runs no presence observer, so it holds none), and a
// point left out are no change: each such heartbeat takes the unchanged path by registerBody's
// two oracles, writes the session bucket once, the entry holding a new admission token, and the
// interest and known-session buckets not at all, as the publishes on their $KV subjects show
// (observeTermBucketWrites), and is answered what the heartbeat that found the session kept was.
// A point that names another stream is answered a gap by the full path whatever consumer it finds
// (sessionDelivery.resumeGap), and the kept answer holds the stream to compare it with
// (keptRegistration.resumesAnotherStream): that heartbeat takes the full path and is answered gap
// true, and the one after it, whose point is left out again, takes the unchanged path once more
// and is answered gap false.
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

	refused := causeWant{path: causeFull, status: http.StatusConflict, reason: string(refusedNotRequested)}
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

// readPresenceOnce runs one presence cycle on rig's relays with the listener's own reads of the
// stream (streamPresenceReads), as the listener's observer does every presenceInterval: one read of
// the stream's state, made by no registration, which leaves the listener holding the stream's
// identity and first sequence (sessionRelays.holdStreamFront). It answers what the listener holds.
func readPresenceOnce(t *testing.T, rig *causeRig) heldStreamFront {
	t.Helper()
	observer := &presenceObserver{
		relays:  rig.relays,
		reads:   streamPresenceReads{consumers: rig.deps.consumers.consumers, client: rig.harness.client},
		logger:  logging.NewWithWriter("test", io.Discard),
		present: map[uint64]struct{}{},
	}
	observer.cycle(testwait.Context(t))
	held := rig.deps.consumers.heldStream.Load()
	if held == nil {
		t.Fatal("the presence cycle left the listener holding no stream identity and first sequence")
	}
	return *held
}

// TestAnUnchangedHeartbeatTellsAResumePointGapFromTheHeldFirstSequence registers a session whose
// resume point names the stream, so that its full registration judges the point and finds no gap,
// and then purges the stream's start until its first sequence is above the point plus 1. Every
// heartbeat after the full registration takes the unchanged path by registerBody's two oracles.
// The heartbeat before the listener's next read of the stream is answered no gap: the listener
// still holds the first sequence it read before the purge. A presence cycle then reads the stream,
// with no registration; the heartbeat after it is answered gap true, records the point as told on
// the session's entry and counts one gap notice, and the heartbeat after that, with the same point,
// is answered no gap, counts none and keeps the told point. Last, the listener holds a remade
// stream's identity, whose first sequence lies above the resume point a second session sends on
// the older stream, a point no answer has told: that heartbeat is answered no gap, since the held
// first sequence judges only a point of its own stream.
func TestAnUnchangedHeartbeatTellsAResumePointGapFromTheHeldFirstSequence(t *testing.T) {
	t.Parallel()
	c := newCauseCase(t, causeRigConfig{})
	met := metrics.New()
	c.a.deps.consumers.outcomes = newDeliveryOutcomes(met)
	const other = "notifications.team.held-gap-other"
	gapOf := func(answer subscribeAnswer) bool {
		return answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
	}
	gaps := func() float64 { return seriesValue(t, met, gapSeries) }
	stream := c.a.streamID(t)
	resume := c.a.store(t, other)
	s := newCauseSession(t, "held_gap", "notifications.team.held-gap")
	s.body = s.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": stream, "seq": resume}})
	if first := c.register(t, s, "the first registration, naming a resume point the stream holds", wantFullPath); first.Delivery == nil || first.Delivery.StreamID != stream || gapOf(first) {
		t.Fatalf("the first registration of %s was answered %s, want stream %s and gap false", s.id, first.raw, stream)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	if held := readPresenceOnce(t, c.a); held.streamID != stream || held.firstSeq > resume+1 {
		t.Fatalf("the plant did not take: before the purge the listener holds %+v, want stream %s and a first sequence at or below %d", held, stream, resume+1)
	}

	c.a.store(t, other)
	kept := c.a.store(t, other)
	if err := c.a.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	before := gaps()
	if answer := c.register(t, s, "the heartbeat after the purge, before the listener reads the stream again", wantUnchangedPath); gapOf(answer) {
		t.Errorf("the heartbeat before the listener's next read of the stream was answered %s, want gap false: the listener still holds the first sequence it read before the purge", answer.raw)
	}
	if held := readPresenceOnce(t, c.a); held.streamID != stream || held.firstSeq != kept {
		t.Fatalf("after the purge a presence cycle left the listener holding %+v, want stream %s at first sequence %d", held, stream, kept)
	}
	want := session.ToldResumePoint{StreamID: stream, Seq: resume}
	requireTold := func(what string) {
		t.Helper()
		if told := c.a.entry(t, s.id).ToldResumeGap; told == nil || *told != want {
			t.Errorf("after %s the entry of %s records the told point %+v, want %+v", what, s.id, told, want)
		}
	}
	if answer := c.register(t, s, "the heartbeat after the listener read the purged stream", wantUnchangedPath); !gapOf(answer) {
		t.Errorf("the heartbeat whose resume point %d the held first sequence %d passed was answered %s, want gap true", resume, kept, answer.raw)
	}
	if got := gaps() - before; got != 1 {
		t.Errorf("the heartbeat that told the gap counted %g gap notices, want 1", got)
	}
	requireTold("the heartbeat that told the gap")
	if answer := c.register(t, s, "the heartbeat after it, naming the same resume point", wantUnchangedPath); gapOf(answer) {
		t.Errorf("the heartbeat naming the told point again was answered %s, want gap false: a resume point's gap is told once", answer.raw)
	}
	if got := gaps() - before; got != 1 {
		t.Errorf("the heartbeats after the purge counted %g gap notices, want 1", got)
	}
	requireTold("the heartbeat naming the told point again")

	// A remade stream, for a session of its own whose resume point no answer has told: a presence
	// read leaves the listener holding a new identity whose first sequence lies above that point
	// plus 1, while the session's heartbeat still sends its point on the older stream the kept
	// answer names. The held first sequence says nothing of the older stream, so the heartbeat
	// takes the unchanged path, answered no gap, counting none.
	second := newCauseSession(t, "held_gap_remade", "notifications.team.held-gap-remade")
	if registered := c.register(t, second, "the first registration of the second session", wantFullPath); registered.Delivery == nil || registered.Delivery.StreamID != stream {
		t.Fatalf("the first registration of %s answered %s, want stream %s", second.id, registered.raw, stream)
	}
	awaitPulled(t, c.a.consumers, []string{second.id})
	c.register(t, second, "the heartbeat that finds the second session kept", wantUnchangedPath)
	remade := &presenceObserver{
		relays:  c.a.relays,
		reads:   &fakePresence{state: bus.StreamPresence{StreamID: "a-stream-made-again", FirstSeq: kept + 100}, missing: map[uint64]bool{}, fail: map[uint64]error{}},
		logger:  logging.NewWithWriter("test", io.Discard),
		present: map[uint64]struct{}{},
	}
	remade.cycle(testwait.Context(t))
	if held := c.a.deps.consumers.heldStream.Load(); held == nil || held.streamID != "a-stream-made-again" {
		t.Fatalf("the plant did not take: the presence read of the remade stream left the listener holding %+v", held)
	}
	if told := c.a.entry(t, second.id).ToldResumeGap; told != nil {
		t.Fatalf("the plant did not take: the entry of %s records the told point %+v before its heartbeat, want none", second.id, told)
	}
	second.body = second.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": stream, "seq": kept}})
	remadeBefore := gaps()
	if answer := c.register(t, second, "the heartbeat on the older stream after the listener read a remade one", wantUnchangedPath); gapOf(answer) {
		t.Errorf("the heartbeat naming %d on the older stream %s, while the listener holds a remade stream's first sequence %d, was answered %s, want gap false: a held first sequence judges only a point of its own stream", kept, stream, kept+100, answer.raw)
	}
	if got := gaps() - remadeBefore; got != 0 {
		t.Errorf("the heartbeat on the older stream counted %g gap notices, want none", got)
	}
}

// TestAnUnchangedHeartbeatWhoseFenceFailsTellsItsGapOnTheFullPath holds a heartbeat whose unchanged
// path tells a resume point's gap from the held first sequence and records the point as told, and
// whose last leader read of the session's known-session record, the fence, then answers no
// confirmation, as one that did not answer within its bound does: the heartbeat runs the full path
// in the same request. The row requires the unchanged write to have recorded the point before the
// fence, as the hook after its unlock reads the entry, and both paths to have counted the
// heartbeat. The full path tells the gap the unchanged write recorded, which no answer has told
// yet (registrationGap.recordedHere): it is answered gap true, counts one gap notice in all, and
// leaves the point recorded as told.
func TestAnUnchangedHeartbeatWhoseFenceFailsTellsItsGapOnTheFullPath(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}})
	reads.open(t, url)
	met := metrics.New()
	c.a.deps.consumers.outcomes = newDeliveryOutcomes(met)
	var unlocked causeHook
	// Set before any request reads it; the row arms it through the hook.
	c.a.deps.afterRegistrationUnlock = unlocked.call
	const other = "notifications.team.fence-gap-other"
	stream := c.a.streamID(t)
	resume := c.a.store(t, other)
	s := newCauseSession(t, "fence_gap", "notifications.team.fence-gap")
	s.body = s.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": stream, "seq": resume}})
	c.register(t, s, "the first registration, naming a resume point the stream holds", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	c.a.store(t, other)
	kept := c.a.store(t, other)
	if err := c.a.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	if held := readPresenceOnce(t, c.a); held.streamID != stream || held.firstSeq != kept {
		t.Fatalf("the plant did not take: a presence cycle left the listener holding %+v, want stream %s at first sequence %d", held, stream, kept)
	}
	// The heartbeat's first leader read of the record is its admission's and its second the
	// unchanged path's fence, after the entry write.
	var fenced atomic.Bool
	errFenceUnanswered := errors.New("the fence's leader read did not answer")
	reads.arm(s.id, func(_ context.Context, n int) error {
		if n == 2 && fenced.CompareAndSwap(false, true) {
			return errFenceUnanswered
		}
		return nil
	}, nil)
	point := session.ToldResumePoint{StreamID: stream, Seq: resume}
	// The first unlock of the heartbeat is its unchanged pass's, after its entry write and before
	// its fence; the entry the registry's copy holds there is the one that write left.
	var (
		firstUnlock     sync.Once
		unlocks         atomic.Int32
		toldBeforeFence atomic.Pointer[session.ToldResumePoint]
	)
	unlocked.set(func(sessionID string) {
		unlocks.Add(1)
		firstUnlock.Do(func() {
			if entry, err := c.a.deps.sessions.Get(sessionID); err == nil && entry.ToldResumeGap != nil {
				told := *entry.ToldResumeGap
				toldBeforeFence.Store(&told)
			}
		})
	})
	gaps := func() float64 { return seriesValue(t, met, gapSeries) }
	before := gaps()
	fullBefore, unchangedBefore := c.a.registrations(t)
	what := "the heartbeat whose fence fails after its unchanged write recorded the gap as told"
	answer := c.register(t, s, what, wantFullPath)
	reads.disarm()
	unlocked.set(nil)
	if !fenced.Load() {
		t.Fatalf("the plant did not take: %s made no second leader read of its known-session record", what)
	}
	full, unchanged := c.a.registrations(t)
	if full-fullBefore != 1 || unchanged-unchangedBefore != 1 {
		t.Fatalf("the plant did not take: %s moved envoy_listener_registrations_total full by %d and unchanged by %d, want 1 each: the unchanged path's write and then the full path", what, full-fullBefore, unchanged-unchangedBefore)
	}
	// The unchanged path's unlock runs only after a write that landed, so two unlocks are that
	// path's and the full path's, and a lost write would leave the full path's alone.
	if got := unlocks.Load(); got != 2 {
		t.Fatalf("the plant did not take: %s unlocked its session %d times, want 2: the unchanged path's write landed, then the full path ran", what, got)
	}
	if told := toldBeforeFence.Load(); told == nil || *told != point {
		t.Fatalf("the plant did not take: before its fence %s left the entry of %s recording the told point %+v, want %+v", what, s.id, told, point)
	}
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Errorf("%s was answered %s, want gap true: no answer told the gap the unchanged write recorded", what, answer.raw)
	}
	if got := gaps() - before; got != 1 {
		t.Errorf("%s counted %g gap notices, want 1", what, got)
	}
	if told := c.a.entry(t, s.id).ToldResumeGap; told == nil || *told != point {
		t.Errorf("after %s the entry of %s records the told point %+v, want %+v", what, s.id, told, point)
	}
}

// TestAnUnchangedHeartbeatWhoseWriteLostToTheTellerOfItsGapCountsNone holds a heartbeat whose
// unchanged path tells a resume point's gap from the held first sequence, and whose one entry
// write loses its compare-and-swap to another write that records the same point as told, as a
// registration of the session on another listener that told the gap would: the unchanged pass
// withdraws its gap (registrationGap.withdrawn) and the full path answers in the same request.
// That full path reads the point as told already, so it answers gap false, the heartbeat counts no
// gap notice, and the entry still records the point. A withdrawn gap the 200 does not carry
// counts nothing (gap_notice.go, "pending, a 200 with no gap after a pass withdrew its gap").
func TestAnUnchangedHeartbeatWhoseWriteLostToTheTellerOfItsGapCountsNone(t *testing.T) {
	t.Parallel()
	entries := &bucketWriteProbe{}
	c := newCauseCaseOn(t, testnats.URL(t), causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entries.wrap)}})
	met := metrics.New()
	c.a.deps.consumers.outcomes = newDeliveryOutcomes(met)
	raw, err := c.a.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	const other = "notifications.team.lost-gap-other"
	stream := c.a.streamID(t)
	resume := c.a.store(t, other)
	s := newCauseSession(t, "lost_gap", "notifications.team.lost-gap")
	s.body = s.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": stream, "seq": resume}})
	c.register(t, s, "the first registration, naming a resume point the stream holds", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	c.a.store(t, other)
	kept := c.a.store(t, other)
	if err := c.a.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	if held := readPresenceOnce(t, c.a); held.streamID != stream || held.firstSeq != kept {
		t.Fatalf("the plant did not take: a presence cycle left the listener holding %+v, want stream %s at first sequence %d", held, stream, kept)
	}
	point := session.ToldResumePoint{StreamID: stream, Seq: resume}
	// The write that wins records the point as told, and the registry's copy holds it before the
	// heartbeat's compare-and-swap goes out, so the full path that follows reads it.
	heard := make(chan struct{})
	var heardOnce sync.Once
	t.Cleanup(c.a.deps.sessions.OnChange(func(change session.Change) {
		if change.SessionID == s.id && change.Entry != nil && change.Entry.ToldResumeGap != nil && *change.Entry.ToldResumeGap == point {
			heardOnce.Do(func() { close(heard) })
		}
	}))
	var planted atomic.Uint64
	var once sync.Once
	entries.beforeUpdate = func(key string) {
		if key != s.id {
			return
		}
		once.Do(func() {
			c.a.relays.gaps.mu.Lock()
			mark := c.a.relays.gaps.marks[s.id].mark
			c.a.relays.gaps.mu.Unlock()
			if mark != gapPending {
				t.Errorf("the heartbeat's unchanged pass sent its write with the gap mark of %s at %d, want pending (%d): the pass did not find the gap", s.id, mark, gapPending)
			}
			stored, err := raw.Get(s.id)
			if err != nil {
				t.Errorf("read the entry of %s under the heartbeat's write: %v", s.id, err)
				return
			}
			var entry map[string]any
			if err := json.Unmarshal(stored.Value(), &entry); err != nil {
				t.Errorf("decode the entry of %s: %v", s.id, err)
				return
			}
			entry["told_resume_gap"] = map[string]any{"stream_id": stream, "seq": resume}
			value, err := json.Marshal(entry)
			if err != nil {
				t.Errorf("encode the entry of %s: %v", s.id, err)
				return
			}
			revision, err := raw.Put(s.id, value)
			if err != nil {
				t.Errorf("write the entry of %s under the heartbeat's write: %v", s.id, err)
				return
			}
			planted.Store(revision)
			if _, ok := testwait.Received(t, heard); !ok {
				t.Errorf("the registry's copy never held the entry of %s written at %d under the heartbeat", s.id, revision)
			}
		})
	}
	gaps := func() float64 { return seriesValue(t, met, gapSeries) }
	before := gaps()
	conflictsBefore := entries.conflicts.Load()
	fullBefore, unchangedBefore := c.a.registrations(t)
	what := "the heartbeat whose unchanged write lost to a write that recorded its gap as told"
	answer := c.register(t, s, what, wantFullPath)
	entries.beforeUpdate = nil
	if planted.Load() == 0 || entries.conflicts.Load() == conflictsBefore {
		t.Fatalf("the plant did not take: %s met no write under its compare-and-swap (planted at %d, %d conflicts)", what, planted.Load(), entries.conflicts.Load()-conflictsBefore)
	}
	full, unchanged := c.a.registrations(t)
	if full-fullBefore != 1 || unchanged-unchangedBefore != 1 {
		t.Fatalf("the plant did not take: %s moved envoy_listener_registrations_total full by %d and unchanged by %d, want 1 each: the unchanged path's lost write and then the full path", what, full-fullBefore, unchanged-unchangedBefore)
	}
	if answer.Delivery == nil || (answer.Delivery.Gap != nil && *answer.Delivery.Gap) {
		t.Errorf("%s was answered %s, want gap false: the write that won told the gap", what, answer.raw)
	}
	if got := gaps() - before; got != 0 {
		t.Errorf("%s counted %g gap notices, want none: the 200 carried no gap", what, got)
	}
	if told := c.a.entry(t, s.id).ToldResumeGap; told == nil || *told != point {
		t.Errorf("after %s the entry of %s records the told point %+v, want %+v", what, s.id, told, point)
	}
}

// TestAnUnchangedHeartbeatWhoseFenceFailsAndWhoseFullPathFindsNoGapCountsNone holds a heartbeat
// whose unchanged path tells a resume point's gap from a held first sequence that is ahead of the
// stream's own, as a held read can be once the stream is restored under the same identity, and
// whose fence then fails, so the full path answers in the same request from its own read of the
// stream, which holds the point: the unchanged pass's gap is withdrawn, the answer carries no gap,
// and the heartbeat counts no gap notice and leaves no mark for the session's next frame. No answer
// told the point the unchanged write recorded, so the full path's write sets the entry's told point
// back to the one before that write, none here (registrationGap.toldToRestore). Once the stream's
// first sequence then passes the point plus 1 and a presence read shows it, the heartbeat after
// that, with the same point, is answered gap true and counts one gap notice. Control: a full path
// whose write keeps the point the unchanged write recorded leaves the entry recording it, and the
// later heartbeat is answered no gap and counts none.
func TestAnUnchangedHeartbeatWhoseFenceFailsAndWhoseFullPathFindsNoGapCountsNone(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}})
	reads.open(t, url)
	met := metrics.New()
	c.a.deps.consumers.outcomes = newDeliveryOutcomes(met)
	var unlocked causeHook
	// Set before any request reads it; the row arms it through the hook.
	c.a.deps.afterRegistrationUnlock = unlocked.call
	const other = "notifications.team.fence-no-gap-other"
	stream := c.a.streamID(t)
	resume := c.a.store(t, other)
	s := newCauseSession(t, "fence_no_gap", "notifications.team.fence-no-gap")
	s.body = s.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": stream, "seq": resume}})
	c.register(t, s, "the first registration, naming a resume point the stream holds", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	c.a.store(t, other)
	c.a.deps.consumers.heldStream.Store(&heldStreamFront{streamID: stream, firstSeq: resume + 2})
	var fenced atomic.Bool
	reads.arm(s.id, func(_ context.Context, n int) error {
		if n == 2 && fenced.CompareAndSwap(false, true) {
			return errors.New("the fence's leader read did not answer")
		}
		return nil
	}, nil)
	// The unchanged path's unlock runs only after a write that landed, and before its fence: there
	// the pass has found the gap, marked it pending and recorded the point as told.
	point := session.ToldResumePoint{StreamID: stream, Seq: resume}
	var (
		firstUnlock sync.Once
		unlocks     atomic.Int32
		pending     atomic.Bool
		recorded    atomic.Bool
	)
	unlocked.set(func(sessionID string) {
		unlocks.Add(1)
		firstUnlock.Do(func() {
			c.a.relays.gaps.mu.Lock()
			pending.Store(c.a.relays.gaps.marks[sessionID].mark == gapPending)
			c.a.relays.gaps.mu.Unlock()
			if entry, err := c.a.deps.sessions.Get(sessionID); err == nil && entry.ToldResumeGap != nil {
				recorded.Store(*entry.ToldResumeGap == point)
			}
		})
	})
	gaps := func() float64 { return seriesValue(t, met, gapSeries) }
	before := gaps()
	fullBefore, unchangedBefore := c.a.registrations(t)
	what := "the heartbeat whose fence fails after its unchanged pass told a gap the stream does not have"
	answer := c.register(t, s, what, wantFullPath)
	reads.disarm()
	unlocked.set(nil)
	if !fenced.Load() {
		t.Fatalf("the plant did not take: %s made no second leader read of its known-session record", what)
	}
	if got := unlocks.Load(); got != 2 || !pending.Load() || !recorded.Load() {
		t.Fatalf("the plant did not take: %s unlocked its session %d times (want 2), with the gap pending %t and %+v recorded as told %t before its fence (want both)", what, got, pending.Load(), point, recorded.Load())
	}
	full, unchanged := c.a.registrations(t)
	if full-fullBefore != 1 || unchanged-unchangedBefore != 1 {
		t.Fatalf("the plant did not take: %s moved envoy_listener_registrations_total full by %d and unchanged by %d, want 1 each: the unchanged path's write and then the full path", what, full-fullBefore, unchanged-unchangedBefore)
	}
	if answer.Delivery == nil || (answer.Delivery.Gap != nil && *answer.Delivery.Gap) {
		t.Errorf("%s was answered %s, want gap false: the stream holds the point the full path read", what, answer.raw)
	}
	if got := gaps() - before; got != 0 {
		t.Errorf("%s counted %g gap notices, want none: the 200 carried no gap", what, got)
	}
	c.a.relays.gaps.mu.Lock()
	mark := c.a.relays.gaps.marks[s.id].mark
	c.a.relays.gaps.mu.Unlock()
	if mark != gapNone {
		t.Errorf("after %s the gap mark of %s is %d, want none (%d): an answer with no gap leaves no mark", what, s.id, mark, gapNone)
	}
	if told := c.a.entry(t, s.id).ToldResumeGap; told != nil {
		t.Errorf("after %s the entry of %s records the told point %+v, want none: no answer told the point the unchanged write recorded, so the full path's write sets back the none it replaced", what, s.id, told)
	}

	kept := c.a.store(t, other)
	if err := c.a.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	if held := readPresenceOnce(t, c.a); held.streamID != stream || held.firstSeq != kept || kept <= resume+1 {
		t.Fatalf("the plant did not take: after the purge a presence cycle left the listener holding %+v, want stream %s at first sequence %d, above %d", held, stream, kept, resume+1)
	}
	before = gaps()
	what = "the heartbeat with the same point after the stream's first sequence passed it"
	answer = c.register(t, s, what, wantUnchangedPath)
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Errorf("%s was answered %s, want gap true: the held first sequence %d passed the point %d, whose gap no answer told", what, answer.raw, kept, resume)
	}
	if got := gaps() - before; got != 1 {
		t.Errorf("%s counted %g gap notices, want 1", what, got)
	}
}
