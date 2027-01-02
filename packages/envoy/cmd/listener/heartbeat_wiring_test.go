package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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
			harness := newListenerDeliveryHarnessAt(t, setupPublishTestClient(t), sessionClock.Now, []store.OpenOption{store.WithClock(stamp.Now), store.WithTimerClock(timers)}, session.WithSessionLiveWindow(time.Minute), session.WithSessionGoneHorizon(2*time.Minute), session.WithSessionMaxAge(3*24*time.Hour))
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
				if got := harness.sessions.LastSeenEntry(t.Context(), id).UpdatedAt; got != heartbeat.UnixMilli() {
					t.Fatalf("LastSeen after clean stop = %d; want %d", got, heartbeat.UnixMilli())
				}
			}
			passTime := heartbeat.Add(store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond)
			stamp.Set(passTime)
			sessionClock.Set(passTime)
			if row == "gone entry still held" {
				entry, err := harness.sessions.Get(id)
				if err != nil || entry.UpdatedAt != heartbeat.UnixMilli() || harness.sessions.LastSeenEntry(t.Context(), id).UpdatedAt != 0 {
					t.Fatalf("fixture must hold the gone entry but no departed heartbeat: %+v, %v, LastSeen %d", entry, err, harness.sessions.LastSeenEntry(t.Context(), id).UpdatedAt)
				}
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			done := harness.registry.StartReaper(ctx, func(id string) (bool, error) { return sessionMayBeLive(clocktest.New(start), harness.sessions, id) }, sessionLastHeartbeat(ctx, harness.sessions), time.Minute, store.InterestReapGrace)
			t.Cleanup(func() { cancel(); testwait.Receive(t, "the listener's interest reaper to end", done) })
			timers.AwaitArmedAt(t, "the listener's first interest reaper tick", start.Add(time.Minute))
			timers.Advance(time.Minute)
			timers.AwaitArmedAt(t, "the listener's interest reaper pass to finish", start.Add(2*time.Minute))
			rr := httptest.NewRecorder()
			adminInterestsHandler(clocktest.New(start), harness.registry, harness.sessions, nil, nil, logging.New("test"), productionCheckCounters{}, nil, nil, nil).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/interests/"+id, nil))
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
