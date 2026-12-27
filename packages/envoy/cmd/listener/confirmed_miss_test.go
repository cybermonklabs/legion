package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func loseRoleBucketLeader(t *testing.T, registry *store.Registry) {
	t.Helper()
	swapRegistryRoleHandle(t, registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(leaderlessKV{old.Legacy()}, old.WatchHandle(), old.Streams())
	})
}

func TestAnUnkeptPublishIsRefusedAsUnclaimedOnlyOnALeadersWord(t *testing.T) {
	t.Parallel()
	const agent = "ses_unkept_miss_agent"
	stopped, nobody := legionAgentEntry(agent, "INFRA-213", "reviewer").RoleToken, legionAgentEntry(agent, "INFRA-214", "reviewer").RoleToken
	for _, row := range []struct {
		name       string
		role       string
		leaderless bool
		status     int
		retryAfter string
	}{
		{name: "the leader says that nobody holds the role", role: nobody, status: http.StatusNotFound},
		{name: "no leader answers", role: nobody, leaderless: true, status: http.StatusServiceUnavailable, retryAfter: "1"},
		{name: "no leader answers for a stopped agent's role", role: stopped, leaderless: true, status: http.StatusServiceUnavailable, retryAfter: "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, client := keptRoleDeps(t)
			withLegionAgent(t, d, legionAgentEntry(agent, "INFRA-213", "reviewer"))
			if row.leaderless {
				loseRoleBucketLeader(t, d.registry)
			}
			exceptions, err := client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + ">")
			if err != nil {
				t.Fatalf("subscribe to the exception lanes: %v", err)
			}
			_, before, err := client.StreamIDAndLastSequence(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the stream's end: %v", err)
			}

			recorder, _ := publishThrough(d, `{"topic":"`+contracts.RoleTopicPrefix+row.role+`","source":"agent","source_session":"ses_unkept_miss_sender","message":"who holds this?","keep":false}`)
			if recorder.Code != row.status || recorder.Header().Get("Retry-After") != row.retryAfter {
				t.Errorf("the publish answered %d, Retry-After %q (%s), want %d and %q", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), row.status, row.retryAfter)
			}
			if count, _ := handoffs(t, client, agent); count != 0 {
				t.Errorf("the stream holds %d hand-offs for %s, want none", count, agent)
			}
			if !row.leaderless {
				return
			}
			if _, after, err := client.StreamIDAndLastSequence(testwait.Context(t)); err != nil || after != before {
				t.Errorf("the refused publish moved the stream's end from %d to %d (%v), want nothing stored: its sender sends it again", before, after, err)
			}
			noException(t, exceptions)
		})
	}
}

func TestAPrivateProjectsRoleIsRefusedAlikeWithAndWithoutALeader(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	_, intruder := rig.ownedPrivRole(t)
	withLegionAgent(t, rig.deps, legionAgentEntry("ses_unkept_private_agent", "INFRA-213", "planner"))
	rig.makePrivate(t, "PRIV")
	publish := func() *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, intruder, publishRoute,
			fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"who holds this?","keep":false}`, contracts.RoleTopicPrefix+privRole, privIntruder))
	}
	led := publish()
	requireEdgeRefusal(t, led, http.StatusForbidden, edgeTopicNotInProject, "the INFRA session's publish to PRIV's role")
	loseRoleBucketLeader(t, rig.deps.registry)
	if leaderless := publish(); leaderless.Code != led.Code || leaderless.Body.String() != led.Body.String() {
		t.Errorf("with no leader the publish to PRIV's role answers %d %s, want the same %d %s: another answer would tell its sender of the role", leaderless.Code, leaderless.Body.String(), led.Code, led.Body.String())
	}
}
