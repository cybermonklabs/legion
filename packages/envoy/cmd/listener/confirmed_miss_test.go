package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type leaderlessKV struct{ natsgo.KeyValue }

func (leaderlessKV) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrTimeout
}

func withNoLeader(old bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(leaderlessKV{old.Legacy()}, old.WatchHandle(), old.Streams())
}

type emptyCopyKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
}

func (emptyCopyKV) Get(string) (natsgo.KeyValueEntry, error) { return nil, natsgo.ErrKeyNotFound }

func (kv emptyCopyKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	return kv.leader.NewestFromLeader(ctx, key)
}

func claimSeenByTheLeaderAlone(t *testing.T, d *listenerDeps, holder, role string) {
	t.Helper()
	if _, _, err := d.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: holder, MachineID: "test-machine", Role: role}); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	swapRegistryRoleHandle(t, d.registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(emptyCopyKV{KeyValue: old.Legacy(), leader: old}, old.WatchHandle(), old.Streams())
	})
}

func TestAnUnkeptPublishIsRefusedAsUnclaimedOnlyOnALeadersWord(t *testing.T) {
	t.Parallel()
	const agent, holder = "ses_unkept_miss_agent", "ses_unkept_miss_holder"
	stopped, other := legionAgentEntry(agent, "INFRA-213", "reviewer").RoleToken, legionAgentEntry(agent, "INFRA-214", "reviewer").RoleToken
	loseRoleLeader := func(t *testing.T, d *listenerDeps) {
		swapRegistryRoleHandle(t, d.registry, withNoLeader)
	}
	claimUnseen := func(t *testing.T, d *listenerDeps) {
		if err := d.sessions.Put(holder, liveRoleActEntry); err != nil {
			t.Fatalf("register %s: %v", holder, err)
		}
		claimSeenByTheLeaderAlone(t, d, holder, other)
	}
	for _, row := range []struct {
		name   string
		role   string
		set    func(t *testing.T, d *listenerDeps)
		status int
		says   string
	}{
		{name: "the leader says that nobody holds the role", role: other, set: func(*testing.T, *listenerDeps) {}, status: http.StatusNotFound},
		{name: "no leader answers", role: other, set: loseRoleLeader, status: http.StatusServiceUnavailable},
		{name: "no leader answers for a stopped agent's role", role: stopped, set: loseRoleLeader, status: http.StatusServiceUnavailable},
		{name: "the leader names a live holder", role: other, set: claimUnseen, status: http.StatusServiceUnavailable},
		{name: "no leader returns the session of the holder that one names", role: other, set: func(t *testing.T, d *listenerDeps) {
			claimUnseen(t, d)
			swapSessionHandle(t, d.consumers, d.sessions, withNoLeader)
		}, status: http.StatusServiceUnavailable, says: busUnansweredPrefix + ": read the holder session of role " + other},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, client := keptRoleDeps(t)
			withLegionAgent(t, d, legionAgentEntry(agent, "INFRA-213", "reviewer"))
			row.set(t, d)
			exceptions, err := client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + ">")
			if err != nil {
				t.Fatalf("subscribe to the exception lanes: %v", err)
			}
			_, before, err := client.StreamIDAndLastSequence(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the stream's end: %v", err)
			}

			recorder, _ := publishThrough(d, `{"topic":"`+contracts.RoleTopicPrefix+row.role+`","source":"agent","source_session":"ses_unkept_miss_sender","message":"who holds this?","keep":false}`)
			if recorder.Code != row.status {
				t.Errorf("the publish answered %d (%s), want %d", recorder.Code, recorder.Body.String(), row.status)
			}
			if body := recorder.Body.String(); !strings.Contains(body, row.says) || strings.Contains(body, holder) {
				t.Errorf("the publish answered %s, want it to say %q and not to name %s", body, row.says, holder)
			}
			if count, _ := handoffs(t, client, agent); count != 0 {
				t.Errorf("the stream holds %d hand-offs for %s, want none", count, agent)
			}
			if row.status == http.StatusNotFound {
				return
			}
			if after := recorder.Header().Get("Retry-After"); after != "1" {
				t.Errorf("the publish answered Retry-After %q, want 1", after)
			}
			if _, after, err := client.StreamIDAndLastSequence(testwait.Context(t)); err != nil || after != before {
				t.Errorf("the refused publish moved the stream's end from %d to %d (%v), want nothing stored: its sender sends it again", before, after, err)
			}
			noException(t, exceptions)
		})
	}
}

func TestASendToARunningSessionFindsAHolderThatOnlyTheLeaderKnows(t *testing.T) {
	t.Parallel()
	const role, holder = "INFRA.running", "ses_running_holder"
	d, client := keptRoleDeps(t)
	if err := d.sessions.Put(holder, liveRoleActEntry); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	claimSeenByTheLeaderAlone(t, d, holder, role)

	answer, _ := publishThrough(d, `{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_running_sender","message":"for the holder","connected_only":true}`)

	if got := len(storedEnvelopes(t, client, contracts.LegacyAgentSubject(holder))); answer.Code != http.StatusOK || got != 1 {
		t.Errorf("the send answered %d %s and the holder gets %d messages, want 200 and one", answer.Code, answer.Body, got)
	}
}

func TestAnUnkeptPublishTellsNothingOfAHolderItsSenderMayNotSee(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		session func(bus.KeyValue) bus.KeyValue
	}{
		{name: "the leader names a live holder"},
		{name: "no leader returns the session of the holder that one names", session: withNoLeader},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent = "ses_unkept_private_agent"
			rig := newPrivateRig(t)
			_, intruder := rig.ownedPrivRole(t)
			withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-213", "planner"))
			rig.makePrivate(t, "PRIV")
			role := legionAgentEntry(agent, "INFRA-214", "planner").RoleToken
			publish := func() *httptest.ResponseRecorder {
				return rig.call(t, http.MethodPost, intruder, publishRoute,
					fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"who holds this?","keep":false}`, contracts.RoleTopicPrefix+role, privIntruder))
			}
			unclaimed := publish()
			requireStatus(t, unclaimed, http.StatusNotFound, "the INFRA session's publish to an unclaimed role")
			claimSeenByTheLeaderAlone(t, rig.deps, privOwner, role)
			if row.session != nil {
				swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, row.session)
			}

			if held := publish(); held.Code != unclaimed.Code || held.Body.String() != unclaimed.Body.String() {
				t.Errorf("the publish to a role that PRIV's session holds answers %d %s, want the unclaimed role's %d %s: another answer would tell its sender of that session", held.Code, held.Body.String(), unclaimed.Code, unclaimed.Body.String())
			}
		})
	}
}
