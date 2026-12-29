package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type crossingClock struct {
	registered, looked, judged time.Time
	running, armed             atomic.Bool
}

func (c *crossingClock) now() time.Time {
	switch {
	case !c.running.Load():
		return c.registered
	case c.armed.CompareAndSwap(true, false):
		return c.looked
	}
	return c.judged
}

type claimReadArms struct {
	natsgo.KeyValue
	leader bus.KeyValue
	role   string
	clock  *crossingClock
}

func (kv claimReadArms) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	kv.arm(key)
	return entry, err
}

func (kv claimReadArms) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	kv.arm(key)
	return entry, err
}

func (kv claimReadArms) arm(key string) {
	if key == kv.role {
		kv.clock.armed.Store(true)
	}
}

type crossedHolderRole struct {
	deps        *listenerDeps
	role        string
	clock       *crossingClock
	heardHolder <-chan contracts.Envelope
}

func crossCachedHolder(t *testing.T, stopped, holder string, crossing bool) crossedHolderRole {
	t.Helper()
	start := time.Now().Truncate(time.Millisecond)
	clock := &crossingClock{registered: start.Add(-session.LiveWindow + time.Millisecond), looked: start, judged: start}
	if crossing {
		clock.judged = start.Add(2 * time.Millisecond)
	}
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t), session.WithSessionClock(clock.now))
	d := harness.publishDeps(t)
	entry := legionAgentEntry(stopped, "INFRA-206", "reviewer")
	withLegionAgent(t, d, entry)
	claimRoleFor(t, d.registry, d.sessions, holder, entry.RoleToken, nil)
	d.sessions.StopWatch()
	storeSessionHeartbeat(t, d.client, holder, start)
	cached, state := d.sessions.Lookup(holder)
	if cached.UpdatedAt != clock.registered.UnixMilli() || state != session.Live {
		t.Fatalf("UNKNOWN: the cache holds %+v in state %s, not %s's earlier registration live, so the row tests nothing", cached, state, holder)
	}
	looked := session.StateOf(cached, clock.looked, session.LiveWindow, session.GoneHorizon)
	judged := session.StateOf(cached, clock.judged, session.LiveWindow, session.GoneHorizon)
	if looked != session.Live || (judged != session.Live) != crossing {
		t.Fatalf("UNKNOWN: the cached registration of %s reads %s when looked up and %s when judged, so the row tests nothing", holder, looked, judged)
	}
	heard := startStandIn(t, testnats.URL(t), holder)
	swapRegistryRoleHandle(t, d.registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(claimReadArms{KeyValue: old.Legacy(), leader: old, role: entry.RoleToken, clock: clock}, old.WatchHandle(), old.Streams())
	})
	clock.running.Store(true)
	return crossedHolderRole{deps: d, role: entry.RoleToken, clock: clock, heardHolder: heard}
}

func (crossed crossedHolderRole) requireNoHandoff(t *testing.T, stopped, holder string) {
	t.Helper()
	if count, _ := handoffs(t, crossed.deps.client, stopped); count != 0 {
		t.Fatalf("the stream holds %d hand-offs for %s, want none: %s holds %s live, so the message is its", count, stopped, holder, crossed.role)
	}
}

func (crossed crossedHolderRole) requireReachedHolder(t *testing.T, holder, eventID string) {
	t.Helper()
	if heard := testwait.Receive(t, "the live holder "+holder+" to receive the role message "+eventID, crossed.heardHolder); heard.EventID != eventID {
		t.Fatalf("the live holder %s received %s, want the role message %s", holder, heard.EventID, eventID)
	}
	leader, err := bucketSessionEntry(context.Background(), crossed.deps.clk(), crossed.deps.sessions, holder, roleHolderReadTimeout)
	if err != nil {
		t.Fatalf("read %s from the leader: %v", holder, err)
	}
	if state := session.StateOf(leader, crossed.clock.judged, session.LiveWindow, session.GoneHorizon); state != session.Live {
		t.Fatalf("UNKNOWN: the leader's registration of %s reads %s when judged, not live, so the row tests nothing", holder, state)
	}
}

func TestARolePublishReachesTheLiveHolderWhoseCachedRecordLapsesBetweenLookAndJudgement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		crossing bool
		status   int
		kept     bool
	}{
		{"the cached registration lapses between the look and the judgement", true, http.StatusAccepted, true},
		{"control: the cached registration is live when judged too", false, http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stopped, holder = "ses_publish_cache_lapse_stopped", "ses_publish_cache_lapse_holder"
			crossed := crossCachedHolder(t, stopped, holder, tc.crossing)

			encoded, err := json.Marshal(roleMessage(crossed.role, "ses_publish_cache_lapse_sender", "what did the review find?"))
			if err != nil {
				t.Fatal(err)
			}
			recorder, _ := publishThrough(crossed.deps, string(encoded))
			crossed.requireNoHandoff(t, stopped, holder)
			var answer keptPublishAnswer
			if recorder.Code != tc.status || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer.Kept != tc.kept {
				t.Fatalf("a publish to %s, held live by %s: status %d, body %s; want %d with kept %t",
					crossed.role, holder, recorder.Code, recorder.Body.String(), tc.status, tc.kept)
			}
			crossed.requireReachedHolder(t, holder, answer.EventID)
		})
	}
}

func TestAMarkedSendReachesTheLiveHolderWhoseCachedRecordLapsesBetweenLookAndJudgement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		crossing bool
	}{
		{"the cached registration lapses between the look and the judgement", true},
		{"control: the cached registration is live when judged too", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stopped, holder = "ses_marked_cache_lapse_stopped", "ses_marked_cache_lapse_holder"
			const principal = "system:serviceaccount:dispatch:example-dispatch"
			crossed := crossCachedHolder(t, stopped, holder, tc.crossing)
			useDispatchPrincipal(crossed.deps, principal)
			mux := http.NewServeMux()
			mux.Handle("/v1/messages/send", sendHandler(crossed.deps, logging.New("test")))

			got := sendMarkedByDispatch(t, mux, principal, stopped, crossed.role, "what did the review find?")
			crossed.requireNoHandoff(t, stopped, holder)
			if got.status != http.StatusAccepted || !got.Kept {
				t.Fatalf("a send marked with %s to %s, held live by %s: status %d, body %s; want 202 kept for %s",
					crossed.role, stopped, holder, got.status, got.raw, holder)
			}
			crossed.requireReachedHolder(t, holder, got.EventID)
		})
	}
}

func TestANoSessionPublishWithNoLiveHolderResolvesFromTheLeadersOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		claimed bool
		keep    bool
	}{
		{"nobody claims the role", false, true},
		{"the holder has no record", true, true},
		{"control: a keep false publish whose holder has no record", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := keptRoleDeps(t)
			withLegionAgent(t, d, legionAgentEntry("ses_leader_once_agent", "INFRA-213", "planner"))
			role := legionAgentEntry("ses_leader_once_unrecorded", "INFRA-214", "reviewer").RoleToken
			if tc.claimed {
				const holder = "ses_leader_once_holder"
				claimRoleFor(t, d.registry, d.sessions, holder, role, nil)
				if err := d.sessions.Delete(context.Background(), holder); err != nil {
					t.Fatalf("remove %s's session record: %v", holder, err)
				}
			}
			reads := &atomic.Int64{}
			swapRegistryRoleHandle(t, d.registry, func(old bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(leaderReadCount{KeyValue: old.Legacy(), leader: old, reads: reads}, old.WatchHandle(), old.Streams())
			})
			fields := roleMessage(role, "", "who holds this?")
			fields["keep"] = tc.keep
			encoded, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}

			recorder, _ := publishThrough(d, string(encoded))
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("a publish with no source session and keep %t to %s: status %d, body %s; want 404 with nothing kept or handed off",
					tc.keep, role, recorder.Code, recorder.Body.String())
			}
			if got := reads.Load(); got != 1 {
				t.Errorf("a publish with no source session and keep %t to %s, which has no live holder, read the role bucket from its stream's leader %d times, want once: one resolution from the leaders",
					tc.keep, role, got)
			}
		})
	}
}
