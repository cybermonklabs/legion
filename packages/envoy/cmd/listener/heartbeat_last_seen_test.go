package main

// The last-seen time a session that ended reports, once its heartbeats took the unchanged path and
// so wrote no known-session record: while its entry stands, after the session reaper deleted it,
// after a clean stop, and across the known-session store's daily touch.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// knownSweepPeriod is the period of the known-session store's sweep, whose pass touches the records
// of this machine's sessions that are due (session.KnownSessions, an hourly pass).
const knownSweepPeriod = time.Hour

// clockedCase is a cause case on one fake clock (clock), by which the session registry stamps and
// judges every registration, the interest registry and the known-session store stamp each write,
// and the routes read their moments, while every bound the routes arm stays on a clock nothing
// moves (holdRouteBounds). The fake starts ten minutes past the machine's clock and only moves on,
// so no bound armed from its moment is in the past of the clock holding it. The session bucket is
// made with an age of three days (session.WithSessionTTL) unless the row names another: the copy
// ends an entry one age past the moment the server stored it, on the server's clock, which the
// fake runs ahead of by what the row moved it. The known-session store's sweep runs on timers, a
// fake of its own the row moves (knownPass), and touches the records of this machine's sessions
// that are not gone, as main's does (knownTouchSessions).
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
	touches := session.KnownSessionTouches{Sessions: func() []session.ListedSession {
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

// onClock puts rig's routes on the case's clock: their moments read it, and their bounds hold.
func (c *clockedCase) onClock(rig *causeRig) {
	holdRouteBounds(rig.deps)
	rig.deps.clock = clocktest.WithNow(rig.deps.clock, c.clock.Now)
}

// cold opens another listener on the case's server and clock, whose session copy has read only
// what the bucket holds now, and which holds no durable binding.
func (c *clockedCase) cold(t *testing.T) *causeRig {
	t.Helper()
	rig := newCauseRig(t, c.url, false, c.cfg)
	c.onClock(rig)
	return rig
}

// knownPass runs one pass of the known-session store's sweep, at the next moment its timers armed
// it for, and returns once the pass has armed the one after it.
func (c *clockedCase) knownPass(t *testing.T) {
	t.Helper()
	c.timers.AwaitArmedAt(t, "the known-session store's next pass", c.nextPass)
	c.timers.Set(c.nextPass)
	c.nextPass = c.nextPass.Add(knownSweepPeriod)
	c.timers.AwaitArmedAt(t, "the known-session store's pass to finish", c.nextPass)
}

// reap runs one pass of rig A's session reaper, as main runs it: a gone entry's last heartbeat is
// written into its known-session record and counted on the reap's own series, and its consumer is
// deleted. It fails the row unless s's entry is gone after it.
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

// pathWindow is what a row reads of the registrations it sends from a point on: the moves of
// envoy_listener_registrations_total by path, and the CONSUMER.INFO of the session's consumer on
// the wire.
type pathWindow struct {
	from            int
	full, unchanged int64
}

func (c *clockedCase) pathWindow(t *testing.T) pathWindow {
	t.Helper()
	full, unchanged := c.a.registrations(t)
	return pathWindow{from: c.wire.syncRig(t, c.a.sessionConsumerRig), full: full, unchanged: unchanged}
}

// requireUnchanged fails the row unless the n registrations of s sent since the window opened all
// took the unchanged path: n on that path, none on the full path, and no CONSUMER.INFO.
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

// heartbeat sends one registration of s on rig A, which must be answered 200, and answers the
// moment it was sent at.
func (c *clockedCase) heartbeat(t *testing.T, s *causeSession, what string) time.Time {
	t.Helper()
	if recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body), s.caller); recorder.Code != http.StatusOK {
		t.Fatalf("%s of %s was answered %d %s, want 200", what, s.id, recorder.Code, recorder.Body.String())
	}
	return c.clock.Now()
}

// heartbeats sends n heartbeats of s, one every step of the case's clock, each of which must take
// the unchanged path (pathWindow), and answers the moment of the last.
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

// requireLastSeen fails the row unless the send answer's last_seen and that of GET
// /v1/registry/<id>?include=stopped, each read on rig, name want for s.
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

// storedKnown is s's known-session record as the bucket holds it, on a connection of the row's
// own: its revision and its last_seen.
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

// TestAReapedSessionReportsItsLastHeartbeat holds the last-seen time a session reports once it
// ended, on a fake clock shared by the session registry, the interest registry, the known-session
// store and the routes, for sessions whose heartbeats took the unchanged path and wrote no
// known-session record.
//
// In the first row a session registers in full, sends unchanged heartbeats for 45 fake minutes and
// stops: while its entry stands, unresponsive and then gone, the send answer's last_seen and that
// of GET /v1/registry/<id>?include=stopped name its last heartbeat; and once the session reaper has
// deleted the entry they still name it, read on a listener opened after the reap, whose copy never
// held the entry, and on the first listener once its memory of the heartbeat
// (session.LastSeenMemory, or the bucket's age where that is longer) has lapsed, so both answers
// come from the known-session record. In the second a session stops cleanly at a later moment than
// its last heartbeat, while the listener still remembers that heartbeat, and both answers name the
// stop's moment. In the third a session sends unchanged heartbeats for more than a day, so its
// record is due the sweep's touch, and stops;
// while it is unresponsive the known-session store's pass touches its record
// (session.KnownSessions.touch, over knownTouchSessions): the record's revision moves and its
// last_seen names the last heartbeat; after the gone horizon and the reap both answers name it. In
// the fourth, at a moment T, a session whose last heartbeat was at T-26h and whose record's
// last_seen an interest change moved to T-25h is unresponsive under a 48-hour gone horizon and a
// 72-hour TTL; the pass touches its record, whose revision moves while its last_seen stays T-25h.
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
	// The copy remembers a departed session's heartbeat session.LastSeenMemory, or one bucket age
	// where that is longer (session.WithLastSeenRetention).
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
	// Three heartbeats a session may miss and still read live: each heartbeat is live, so each is
	// unchanged, and the session's heartbeats span more than a day.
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
