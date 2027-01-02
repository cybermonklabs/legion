package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func interestLastWrite(registry *store.Registry) func(string) int64 {
	return func(id string) int64 {
		row, _ := registry.Cached(id)
		return row.UpdatedAt
	}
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
			client := setupPublishTestClient(t)
			harness := newListenerDeliveryHarnessAt(t, client, sessionClock.Now, []store.OpenOption{store.WithClock(stamp.Now), store.WithTimerClock(timers)}, session.WithSessionLiveWindow(time.Minute), session.WithSessionGoneHorizon(2*time.Minute), session.WithSessionMaxAge(3*24*time.Hour))
			known := openKnownSessionsOn(t, client.Conn, sessionClock.Now)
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
				if _, held := known.Get(id); held {
					t.Fatalf("UNKNOWN: the known-session store holds %s's record before its clean stop, so the stop's answer below could be an earlier one", id)
				}
				plantKnownLastSeen(t, client, known, id, heartbeat.UnixMilli())
				rr := httptest.NewRecorder()
				deleteSessionHandler(&listenerDeps{sessions: harness.sessions, clock: clocktest.New(start)}, logging.New("test")).ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+id, nil))
				if rr.Code != http.StatusOK {
					t.Fatalf("clean stop: %d %s", rr.Code, rr.Body.String())
				}
				testwait.Eventually(t, "the registry to drop "+id+"'s registration at its clean stop", func() bool {
					_, err := harness.sessions.Get(id)
					return err != nil
				})
				if seen := harness.sessions.LastSeenEntry(t.Context(), known, id); seen.MachineID != "" || seen.UpdatedAt != heartbeat.UnixMilli() {
					t.Fatalf("LastSeenEntry after clean stop = %+v; want the known record's entry, with no machine and last_seen %d", seen, heartbeat.UnixMilli())
				}
			}
			passTime := heartbeat.Add(store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond)
			stamp.Set(passTime)
			sessionClock.Set(passTime)
			if row == "gone entry still held" {
				entry, err := harness.sessions.Get(id)
				if _, held := known.Get(id); err != nil || entry.UpdatedAt != heartbeat.UnixMilli() || held {
					t.Fatalf("fixture must hold the gone entry but no known-session record: %+v, %v, record held %t", entry, err, held)
				}
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			done := harness.registry.StartReaper(ctx, func(id string) (bool, error) { return sessionMayBeLive(clocktest.New(start), harness.sessions, id) }, sessionLastHeartbeat(ctx, harness.sessions, known), time.Minute, store.InterestReapGrace)
			t.Cleanup(func() { cancel(); testwait.Receive(t, "the listener's interest reaper to end", done) })
			timers.AwaitArmedAt(t, "the listener's first interest reaper tick", start.Add(time.Minute))
			timers.Advance(time.Minute)
			timers.AwaitArmedAt(t, "the listener's interest reaper pass to finish", start.Add(2*time.Minute))
			rr := httptest.NewRecorder()
			adminInterestsHandler(clocktest.New(start), harness.registry, harness.sessions, nil, nil, logging.New("test"), productionCheckCounters{}, nil, known, nil).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/interests/"+id, nil))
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

// plantKnownLastSeen writes sessionID's known-session record with last_seen at, as a session's
// registration and clean stop leave it, and waits for known's copy to hold it.
func plantKnownLastSeen(t *testing.T, client *bus.Client, known *session.KnownSessions, sessionID string, at int64) {
	t.Helper()
	kv, err := client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	value, err := json.Marshal(session.KnownSession{SessionID: sessionID, LastSeen: at})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(sessionID, value); err != nil {
		t.Fatalf("write %s's known-session record: %v", sessionID, err)
	}
	testwait.Eventually(t, "the known-session copy to hold "+sessionID+"'s record", func() bool {
		record, held := known.Get(sessionID)
		return held && record.LastSeen == at
	})
}

func TestTheListenersKnownTouchesAreTheSessionsOfItsMachineThatHaveNotGone(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Millisecond)
	clk := clocktest.New(start)
	harness := newListenerDeliveryHarnessAt(t, setupPublishTestClient(t), clk.Now, nil, session.WithSessionMaxAge(3*24*time.Hour), session.WithSessionLiveWindow(5*time.Minute), session.WithSessionGoneHorizon(time.Hour))
	heartbeats := map[string]int64{}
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
}
