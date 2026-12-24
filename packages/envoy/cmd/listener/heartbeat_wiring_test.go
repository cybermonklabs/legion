package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func interestLastWrite(registry *store.Registry) func(string) int64 {
	return func(id string) int64 {
		row, _ := registry.Cached(id)
		return row.UpdatedAt
	}
}

func heartbeatWiringClient(t *testing.T) *bus.Client {
	t.Helper()
	client := setupPublishTestClient(t)
	testnats.ProvisionedConn(t, client.Conn, preCutStore(testnats.WithInputs(topology.Inputs{SessionMaxAge: 3 * 24 * time.Hour}))...)
	return client
}

func TestTheListenersInterestReaperReadsTheSessionsLastHeartbeat(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"clean stop", "gone entry still held", "never held"} {
		t.Run(row, func(t *testing.T) {
			start := time.Now().Truncate(time.Millisecond)
			heartbeat := start
			written := heartbeat.Add(-2 * time.Hour)
			if row == "never held" {
				written = heartbeat.Add(-40 * 24 * time.Hour)
			}
			stamp := clocktest.New(written)
			sessionClock := clocktest.New(heartbeat)
			timers := clocktest.New(start)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			// The interest rows are stamped on a clock of their own (stamp), apart from the
			// sessions', which is this row's subject; it weighs no role claim.
			harness := newListenerDeliveryHarnessAt(t, setupPublishTestClient(t), sessionClock.Now, []store.OpenOption{store.WithClock(stamp.Now), store.WithTimerClock(timers)}, session.WithSessionLiveWindow(time.Minute), session.WithSessionGoneHorizon(2*time.Minute), session.WithSessionMaxAge(3*24*time.Hour))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			harness := newListenerDeliveryHarnessWith(t, setupPublishTestClient(t), []store.OpenOption{store.WithClock(stamp.Now), store.WithTimerClock(timers)}, session.WithSessionClock(sessionClock.Now), session.WithSessionLiveWindow(time.Minute), session.WithSessionGoneHorizon(2*time.Minute), session.WithSessionMaxAge(3*24*time.Hour))
=======
			harness := newListenerDeliveryHarnessWith(t, heartbeatWiringClient(t), []store.OpenOption{store.WithClock(stamp.Now), store.WithTimerClock(timers)}, session.WithSessionClock(sessionClock.Now), session.WithSessionLiveWindow(time.Minute), session.WithSessionGoneHorizon(2*time.Minute))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			const id, topic = "ses_wired_heartbeat", "notifications.team.heartbeat"
			if _, err := harness.registry.Upsert(store.Interest{SessionID: id, MachineID: "test-machine", Dir: "/work/heartbeat"}, []string{topic}); err != nil {
				t.Fatal(err)
			}
			if row != "never held" {
				if err := harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
					t.Fatal(err)
				}
			}
			if row == "clean stop" {
				rr := httptest.NewRecorder()
				deleteSessionHandler(&listenerDeps{sessions: harness.sessions, clock: clocktest.New(start)}, logging.New("test")).ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+id, nil))
				if rr.Code != http.StatusOK {
					t.Fatalf("clean stop: %d %s", rr.Code, rr.Body.String())
				}
				if got := harness.sessions.LastSeen(id); got != heartbeat.UnixMilli() {
					t.Fatalf("LastSeen after clean stop = %d; want %d", got, heartbeat.UnixMilli())
				}
			}
			passTime := heartbeat.Add(store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond)
			stamp.Set(passTime)
			sessionClock.Set(passTime)
			if row == "gone entry still held" {
				entry, err := harness.sessions.Get(id)
				if err != nil || entry.UpdatedAt != heartbeat.UnixMilli() || harness.sessions.LastSeen(id) != 0 {
					t.Fatalf("fixture must hold the gone entry but no departed heartbeat: %+v, %v, LastSeen %d", entry, err, harness.sessions.LastSeen(id))
				}
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			done := harness.registry.StartReaper(ctx, func(id string) (bool, error) { return sessionMayBeLive(clocktest.New(start), harness.sessions, id) }, sessionLastHeartbeat(harness.sessions), time.Minute, store.InterestReapGrace)
			t.Cleanup(func() { cancel(); testwait.Receive(t, "the listener's interest reaper to end", done) })
			timers.AwaitArmedAt(t, "the listener's first interest reaper tick", start.Add(time.Minute))
			timers.Advance(time.Minute)
			timers.AwaitArmedAt(t, "the listener's interest reaper pass to finish", start.Add(2*time.Minute))
			rr := httptest.NewRecorder()
			adminInterestsHandler(clocktest.New(start), harness.registry, harness.sessions, nil, nil, logging.New("test"), productionCheckCounters{}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/interests/"+id, nil))
			if rr.Code != http.StatusOK {
				t.Fatalf("GET stopped interest: %d %s; want 200", rr.Code, rr.Body.String())
			}
			var got listenerwire.InterestRow
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			wantStamp, wantHeartbeat := heartbeat.UnixMilli(), heartbeat.UnixMilli()
			if row == "never held" {
				wantStamp, wantHeartbeat = passTime.UnixMilli(), 0
			}
			if !got.Stopped || got.MachineID != "" || got.UpdatedAt != wantStamp || got.LastSeen != wantHeartbeat || !slices.Equal(got.Topics, []string{topic}) {
				t.Fatalf("stopped row = %+v; want stopped, stamp %d, last_seen %d and topic %s", got, wantStamp, wantHeartbeat, topic)
			}
		})
	}
}

func TestTheListenersKnownStoreTouchesTheSessionsOfItsMachine(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := clocktest.New(start)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	harness := newListenerDeliveryHarnessAt(t, setupPublishTestClient(t), clk.Now, nil, session.WithSessionMaxAge(3*24*time.Hour), session.WithSessionLiveWindow(5*time.Minute), session.WithSessionGoneHorizon(time.Hour))
	heartbeats := map[string]int64{}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	harness := newListenerDeliveryHarnessWith(t, setupPublishTestClient(t), nil, session.WithSessionClock(clk.Now), session.WithSessionMaxAge(3*24*time.Hour), session.WithSessionLiveWindow(5*time.Minute), session.WithSessionGoneHorizon(time.Hour))
=======
	harness := newListenerDeliveryHarnessWith(t, heartbeatWiringClient(t), nil, session.WithSessionClock(clk.Now), session.WithSessionLiveWindow(5*time.Minute), session.WithSessionGoneHorizon(time.Hour))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	for _, row := range []struct {
		id, machine string
		age         time.Duration
	}{
		{"ses_wiring_live", "test-machine", 0},
		{"ses_wiring_unresponsive", "test-machine", 10 * time.Minute},
		{"ses_wiring_gone", "test-machine", 2 * time.Hour},
		{"ses_wiring_other", "other-machine", 0},
	} {
		clk.Set(start.Add(-row.age))
		if err := harness.sessions.Put(row.id, session.SessionEntry{MachineID: row.machine, SelfSubscribed: true}); err != nil {
			t.Fatal(err)
		}
		heartbeats[row.id] = start.Add(-row.age).UnixMilli()
	}
	clk.Set(start)
	touches := knownTouchSessions(harness.sessions, "test-machine")
	if err := touches.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, listed := range touches.Sessions() {
		ids = append(ids, listed.SessionID)
		if listed.UpdatedAt != heartbeats[listed.SessionID] {
			t.Errorf("machine touch lists %s with heartbeat %d; want its entry's %d", listed.SessionID, listed.UpdatedAt, heartbeats[listed.SessionID])
		}
	}
	slices.Sort(ids)
	if want := []string{"ses_wiring_live", "ses_wiring_unresponsive"}; !slices.Equal(ids, want) {
		t.Fatalf("machine touch ids = %v; want %v", ids, want)
	}
	timers := clocktest.New(start)
	seed := openKnownSessionsOn(t, harness.client.Conn, clk.Now, session.WithKnownSessionTimers(clocktest.New(start)))
	kv, err := harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	revisions := map[string]uint64{}
	for _, id := range []string{"ses_wiring_live", "ses_wiring_unresponsive", "ses_wiring_gone", "ses_wiring_other"} {
		value, err := json.Marshal(session.KnownSession{SessionID: id, Topics: []string{"notifications.team.wiring"}, LastSeen: start.Add(-25 * time.Hour).UnixMilli(), Principal: "bound@example.com", PrincipalRecorded: true})
		if err != nil {
			t.Fatal(err)
		}
		revisions[id], err = kv.Put(id, value)
		if err != nil {
			t.Fatal(err)
		}
	}
	seed.StopWatch()
	known := openKnownSessionsOn(t, harness.client.Conn, clk.Now, session.WithKnownSessionTouches(touches), session.WithKnownSessionTimers(timers))
	timers.AwaitArmedAt(t, "the known store's hourly pass", start.Add(time.Hour))
	timers.Advance(time.Hour)
	timers.AwaitArmedAt(t, "the wired known store's pass to finish", start.Add(2*time.Hour))
	for id, revision := range revisions {
		entry, err := kv.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		record, found, err := known.Read(testwait.Context(t), id)
		if err != nil || !found {
			t.Fatalf("Read(%s) = %+v, %t, %v", id, record, found, err)
		}
		if slices.Contains(ids, id) {
			if entry.Revision() <= revision || record.LastSeen != heartbeats[id] || record.Principal != "bound@example.com" {
				t.Errorf("%s was not touched with its last heartbeat %d and its principal kept: revision %d, record %+v", id, heartbeats[id], entry.Revision(), record)
			}
		} else if entry.Revision() != revision {
			t.Errorf("the sweep touched %s, outside this machine's not-gone sessions", id)
		}
	}
}
