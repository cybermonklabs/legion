//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const knownSweepPeriod = time.Hour

type clockedCase struct {
	*causeCase
	clock    *clocktest.Fake
	timers   *clocktest.Fake
	nextPass time.Time
	cfg      causeRigConfig
}

func newClockedCase(t *testing.T, url string, sessionOptions ...session.SessionRegistryOption) *clockedCase {
	t.Helper()
	start := time.Now().Add(10 * time.Minute).Truncate(time.Millisecond)
	fake, timers := clocktest.New(start), clocktest.New(start)
	var sessions atomic.Pointer[session.SessionRegistry]
	touches := session.KnownSessionTouches{Sessions: func() []session.ListEntry {
		if registry := sessions.Load(); registry != nil {
			return knownTouchSessions(registry, "test-machine").Sessions()
		}
		return nil
	}}
	cfg := causeRigConfig{
		storeOptions:   []store.OpenOption{store.WithClock(fake.Now)},
		sessionOptions: append([]session.SessionRegistryOption{session.WithSessionClock(fake.Now), session.WithSessionTTL(72 * time.Hour)}, sessionOptions...),
		knownOptions:   []session.KnownSessionsOption{session.WithKnownSessionClock(fake.Now)},
	}
	rigCfg := cfg
	rigCfg.knownOptions = append(append([]session.KnownSessionsOption(nil), cfg.knownOptions...), session.WithKnownSessionTimers(timers), session.WithKnownSessionTouches(touches))
	c := newCauseCaseOn(t, url, rigCfg, "$JS.API.CONSUMER.INFO.>")
	sessions.Store(c.a.harness.sessions)
	clocked := &clockedCase{causeCase: c, clock: fake, timers: timers, nextPass: start.Add(knownSweepPeriod), cfg: cfg}
	clocked.onClock(c.a)
	return clocked
}

func (c *clockedCase) onClock(rig *causeRig) {
	holdRouteBounds(rig.deps)
	rig.deps.clock = clocktest.WithNow(rig.deps.clock, c.clock.Now)
}

func (c *clockedCase) cold(t *testing.T) *causeRig {
	t.Helper()
	rig := newCauseRig(t, c.url, false, c.cfg)
	c.onClock(rig)
	return rig
}

func (c *clockedCase) knownPass(t *testing.T) {
	t.Helper()
	c.timers.AwaitArmedAt(t, "the known-session store's next pass", c.nextPass)
	c.timers.Set(c.nextPass)
	c.nextPass = c.nextPass.Add(knownSweepPeriod)
	c.timers.AwaitArmedAt(t, "the known-session store's pass to finish", c.nextPass)
}

func (c *clockedCase) reap(t *testing.T, s *causeSession) {
	t.Helper()
	delivery := c.a.deps.consumers
	c.a.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		Known:       c.a.known,
		KnownWrites: c.a.deps.checkCounters.KnownSessionReapWrites,
		DeleteConsumer: func(ctx context.Context, sessionID string) {
			delivery.deleteConsumer(ctx, c.a.deps, sessionID, nil, nil)
		},
	})
	if _, err := c.a.harness.sessions.Get(s.id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the session reaper left the entry of %s: %v", s.id, err)
	}
}

type pathWindow struct {
	from            int
	full, unchanged int64
}

func (c *clockedCase) pathWindow(t *testing.T) pathWindow {
	t.Helper()
	full, unchanged := c.a.registrations(t)
	return pathWindow{from: c.wire.syncRig(t, c.a.sessionConsumerRig), full: full, unchanged: unchanged}
}

func (w pathWindow) requireUnchanged(t *testing.T, c *clockedCase, s *causeSession, n int, what string) {
	t.Helper()
	full, unchanged := c.a.registrations(t)
	infos := c.wire.count(causeInfoSubject(s.consumer), w.from, c.wire.syncRig(t, c.a.sessionConsumerRig))
	t.Logf("%s: %d heartbeats; envoy_listener_registrations_total full +%d, unchanged +%d; %d CONSUMER.INFO of %s", what, n, full-w.full, unchanged-w.unchanged, infos, s.consumer)
	if full != w.full || unchanged-w.unchanged != int64(n) || infos != 0 {
		t.Errorf("%s: the %d heartbeats moved envoy_listener_registrations_total full by %d and unchanged by %d, and the wire carried %d CONSUMER.INFO of %s; want each on the unchanged path, with no consumer read",
			what, n, full-w.full, unchanged-w.unchanged, infos, s.consumer)
	}
}

func (c *clockedCase) heartbeat(t *testing.T, s *causeSession, what string) time.Time {
	t.Helper()
	if recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body), s.caller); recorder.Code != http.StatusOK {
		t.Fatalf("%s of %s was answered %d %s, want 200", what, s.id, recorder.Code, recorder.Body.String())
	}
	return c.clock.Now()
}

func (c *clockedCase) heartbeats(t *testing.T, s *causeSession, n int, step time.Duration, what string) time.Time {
	t.Helper()
	window := c.pathWindow(t)
	var last time.Time
	for beat := range n {
		c.clock.Advance(step)
		last = c.heartbeat(t, s, fmt.Sprintf("heartbeat %d of %s", beat+1, what))
	}
	window.requireUnchanged(t, c, s, n, what)
	return last
}

func requireLastSeen(t *testing.T, rig *causeRig, s *causeSession, want time.Time, what string) {
	t.Helper()
	sent := sendThroughRoutes(t, rig.mux, s.id, nil)
	registry := readRegistryState(t, rig, s.id, "?include=stopped")
	t.Logf("%s: the send answered %d %s; the registry answered %d, state %q, last_seen %d", what, sent.status, sent.raw, registry.status, registry.State, registry.LastSeen)
	if sent.LastSeen != want.UnixMilli() {
		t.Errorf("%s: the send to %s answered last_seen %d, want the last heartbeat %d (%s off)", what, s.id, sent.LastSeen, want.UnixMilli(), time.UnixMilli(sent.LastSeen).Sub(want))
	}
	if registry.LastSeen != want.UnixMilli() {
		t.Errorf("%s: GET /v1/registry/%s?include=stopped answered last_seen %d, want the last heartbeat %d (%s off)", what, s.id, registry.LastSeen, want.UnixMilli(), time.UnixMilli(registry.LastSeen).Sub(want))
	}
}

func storedKnown(t *testing.T, kv natsgo.KeyValue, sessionID string) (uint64, session.KnownSession) {
	t.Helper()
	entry, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", sessionID, err)
	}
	var record session.KnownSession
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the known-session record of %s: %v: %s", sessionID, err, entry.Value())
	}
	return entry.Revision(), record
}

func openKnownBucket(t *testing.T, url string) natsgo.KeyValue {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	return kv
}

func TestAReapedSessionReportsItsLastHeartbeat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"EntryStandsThenIsReaped", lastSeenRowReaped},
		{"CleanStopAfterTheLastHeartbeat", lastSeenRowCleanStop},
		{"TouchedAfterADayOfUnchangedHeartbeats", lastSeenRowTouched},
		{"TouchKeepsALaterLastSeen", lastSeenRowLaterKept},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func lastSeenRowReaped(t *testing.T) {
	c := newClockedCase(t, testnats.URL(t))
	s := newCauseSession(t, "last_seen_reaped", "notifications.team.last-seen")
	c.keep(t, s)
	last := c.heartbeats(t, s, int(45*time.Minute/contracts.SessionHeartbeat), contracts.SessionHeartbeat, "45 fake minutes of heartbeats")
	if entry, err := c.a.harness.sessions.Get(s.id); err != nil || entry.UpdatedAt != last.UnixMilli() {
		t.Fatalf("the last heartbeat stored %+v (%v), want its moment %d", entry, err, last.UnixMilli())
	}
	live, horizon := c.a.harness.sessions.Windows()
	c.clock.Set(last.Add(live + time.Millisecond))
	requireLastSeen(t, c.a, s, last, "while the session is unresponsive")
	c.clock.Set(last.Add(live + horizon + time.Millisecond))
	requireLastSeen(t, c.a, s, last, "while the session is gone and its entry stands")
	c.reap(t, s)
	requireLastSeen(t, c.cold(t), s, last, "after the reap, on a listener opened after it")
	c.clock.Advance(max(session.LastSeenMemory, c.a.harness.sessions.TTL()) + time.Millisecond)
	if remembered := c.a.harness.sessions.LastSeen(t.Context(), s.id); remembered != 0 {
		t.Fatalf("the first listener still remembers the heartbeat of %s at %d past its memory of it; the row needs the memory lapsed", s.id, remembered)
	}
	requireLastSeen(t, c.a, s, last, "after the reap, on the first listener once its memory of the heartbeat lapsed")
}

func lastSeenRowCleanStop(t *testing.T) {
	c := newClockedCase(t, testnats.URL(t))
	s := newCauseSession(t, "last_seen_stop", "notifications.team.last-seen")
	c.keep(t, s)
	last := c.heartbeats(t, s, 3, contracts.SessionHeartbeat, "the heartbeats before the stop")
	c.clock.Advance(2 * time.Minute)
	stopped := c.clock.Now()
	stopSession(t, c.a.mux, s.id, "")
	if !c.a.deps.consumers.deletes.wait(testwait.Context(t)) {
		t.Fatalf("the consumer delete after the clean stop of %s did not end", s.id)
	}
	if remembered := c.a.harness.sessions.LastSeen(t.Context(), s.id); remembered != last.UnixMilli() {
		t.Fatalf("after the stop the listener remembers the heartbeat of %s at %d, want its last heartbeat %d", s.id, remembered, last.UnixMilli())
	}
	requireLastSeen(t, c.a, s, stopped, "after a clean stop later than the last heartbeat")
}

func lastSeenRowTouched(t *testing.T) {
	c := newClockedCase(t, testnats.URL(t))
	known := openKnownBucket(t, c.url)
	s := newCauseSession(t, "last_seen_touched", "notifications.team.last-seen")
	c.keep(t, s)
	step := 3 * contracts.SessionHeartbeat
	last := c.heartbeats(t, s, int(24*time.Hour/step)+2, step, "more than a day of heartbeats")
	live, horizon := c.a.harness.sessions.Windows()
	c.clock.Set(last.Add(live + time.Millisecond))
	if _, state := c.a.harness.sessions.Lookup(s.id); state != session.Unresponsive {
		t.Fatalf("past the live window %s reads %s, want %s", s.id, state, session.Unresponsive)
	}
	before, _ := storedKnown(t, known, s.id)
	c.knownPass(t)
	after, record := storedKnown(t, known, s.id)
	if after <= before {
		t.Errorf("the sweep's pass left the known-session record of %s at revision %d, want it touched: no write has moved it for a day", s.id, after)
	}
	if record.LastSeen != last.UnixMilli() {
		t.Errorf("after the sweep's touch the known-session record of %s names last_seen %d, want its last heartbeat %d (%s off)", s.id, record.LastSeen, last.UnixMilli(), time.UnixMilli(record.LastSeen).Sub(last))
	}
	c.clock.Set(last.Add(live + horizon + time.Millisecond))
	c.reap(t, s)
	requireLastSeen(t, c.a, s, last, "after the touch and the reap")
	requireLastSeen(t, c.cold(t), s, last, "after the touch and the reap, on a listener opened after it")
}

func lastSeenRowLaterKept(t *testing.T) {
	const dropped = "notifications.team.last-seen-dropped"
	c := newClockedCase(t, testnats.URL(t), session.WithSessionGoneHorizon(48*time.Hour), session.WithSessionTTL(72*time.Hour))
	known := openKnownBucket(t, c.url)
	s := newCauseSession(t, "last_seen_later", "notifications.team.last-seen", dropped)
	heartbeat := c.clock.Now()
	c.register(t, s, "the session's one registration, its last heartbeat", wantFullPath)
	c.clock.Set(heartbeat.Add(time.Hour))
	changed := c.clock.Now()
	c.a.postOK(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, dropped))
	testwait.Eventually(t, "the known-session store's copy to hold the record the unsubscribe wrote", func() bool {
		record, ok := c.a.known.Get(s.id)
		return ok && record.LastSeen == changed.UnixMilli()
	})
	if _, record := storedKnown(t, known, s.id); record.LastSeen != changed.UnixMilli() {
		t.Fatalf("the plant did not take: the known-session record of %s names last_seen %d, want the interest change's moment %d", s.id, record.LastSeen, changed.UnixMilli())
	}
	at := heartbeat.Add(26 * time.Hour)
	c.clock.Set(at)
	if _, state := c.a.harness.sessions.Lookup(s.id); state != session.Unresponsive {
		t.Fatalf("26 hours after its heartbeat, under a 48-hour gone horizon, %s reads %s, want %s", s.id, state, session.Unresponsive)
	}
	before, _ := storedKnown(t, known, s.id)
	c.knownPass(t)
	after, record := storedKnown(t, known, s.id)
	if after <= before {
		t.Errorf("the sweep's pass left the known-session record of %s at revision %d, want it touched, its age restarted though its last_seen stays", s.id, after)
	}
	if record.LastSeen != changed.UnixMilli() {
		t.Errorf("after the sweep's touch the known-session record of %s names last_seen %d, want %d, the later of its own and the session's last heartbeat %d", s.id, record.LastSeen, changed.UnixMilli(), heartbeat.UnixMilli())
	}
}

// Each heartbeat that the unchanged path writes (registerUnchanged, session.PutAt) records the
// session's last-seen time, as a full registration's write does: after three of them the record
// in the last-seen bucket holds the server time of the newest registration write, not the time of
// the registration that took the full path. A write that waited out its 2 s bound on a loaded box
// (the registry's WARN names the deadline) is UNKNOWN, not a missing write.
func TestUnchangedHeartbeatsRecordTheLastSeenTimeOfTheirWrite(t *testing.T) {
	t.Parallel()
	logs := &cmdtest.LockedBuffer{}
	c := newClockedCase(t, testnats.URL(t), session.WithSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	boundSpent := func() bool {
		got := logs.String()
		return strings.Contains(got, "session last-seen not recorded") && strings.Contains(got, context.DeadlineExceeded.Error())
	}
	seen, sessionRows := openLastSeenBucket(t)
	c.a.harness.sessions.SetLastSeenBucket(seen)
	s := newCauseSession(t, "last_seen_unchanged", "notifications.team.last-seen")
	written := func() int64 {
		t.Helper()
		entry, err := sessionRows.Get(s.id)
		if err != nil {
			t.Fatalf("read the registration of %s: %v", s.id, err)
		}
		return entry.Created().UnixMilli()
	}
	recorded := func() int64 {
		t.Helper()
		entry, err := seen.Get(bus.LastSeenKey(s.id))
		if err != nil {
			if boundSpent() {
				t.Fatalf("UNKNOWN: the last-seen record of %s is missing (%v) after a write that waited out its 2 s bound:\n%s", s.id, err, logs.String())
			}
			t.Fatalf("read the last-seen record of %s: %v", s.id, err)
		}
		var record struct {
			At int64 `json:"at"`
		}
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			t.Fatalf("decode the last-seen record of %s: %v: %s", s.id, err, entry.Value())
		}
		return record.At
	}
	c.keep(t, s)
	before := recorded()
	c.heartbeats(t, s, 3, contracts.SessionHeartbeat, "three unchanged heartbeats")
	last := written()
	if last <= before {
		t.Fatalf("UNKNOWN: the heartbeats' newest write at %d is not after the record %d they found, so a record that did not move reads as one that did", last, before)
	}
	if at := recorded(); at != last {
		if boundSpent() {
			t.Fatalf("UNKNOWN: the last-seen record of %s holds %d, not the newest registration write at %d, after a write that waited out its 2 s bound:\n%s", s.id, at, last, logs.String())
		}
		t.Fatalf("after three unchanged heartbeats the last-seen record of %s holds %d, %s behind the newest registration write at %d (the record before them held %d)",
			s.id, at, time.Duration(last-at)*time.Millisecond, last, before)
	}
}

func TestTheFirstRegistrationPastTheRefreshAgeWritesTheRow(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.refresh-age"
	c := newClockedCase(t, testnats.URL(t))
	s := newCauseSession(t, "refresh_age", topic)
	c.keep(t, s)
	before := c.requireRowHolds(t, s, topic, "after the first registration")
	c.clock.Advance(store.InterestRefreshAge + time.Millisecond)
	c.register(t, s, "the first registration past the row's InterestRefreshAge", wantFullPath)
	if after := c.requireRowHolds(t, s, topic, "after that registration"); after == before {
		t.Errorf("the first registration past InterestRefreshAge left the row of %s at revision %d, want it written: the registry forgets a removal that got no answer at that age", s.id, after)
	}
}
