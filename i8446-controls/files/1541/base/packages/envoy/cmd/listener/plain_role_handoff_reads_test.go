package main

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
)

type leaderReadCount struct {
	natsgo.KeyValue
	leader bus.KeyValue
	reads  *atomic.Int64
}

func (kv leaderReadCount) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	kv.reads.Add(1)
	return kv.leader.NewestFromLeader(ctx, key)
}

func countLeaderReads(t *testing.T, d *listenerDeps) *atomic.Int64 {
	t.Helper()
	reads := &atomic.Int64{}
	counted := func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(leaderReadCount{KeyValue: old.Legacy(), leader: old, reads: reads}, old.WatchHandle(), old.Streams())
	}
	swapRegistryRoleHandle(t, d.registry, counted)
	swapSessionHandle(t, d.consumers, d.sessions, counted)
	return reads
}

func legionRegistryConsumerCalls(calls []string) int {
	made := 0
	for _, call := range calls {
		if strings.HasPrefix(call, "$JS.API.CONSUMER.") && strings.Contains(call, "KV_"+bus.LegionAgentBucket) {
			made++
		}
	}
	return made
}

func TestAPlainRolePublishWithNoLiveHolderMakesNoLeaderRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    string
		claimed bool
		reads   bool
	}{
		{"a plain role nobody claims", "plain-reads-unclaimed", false, false},
		{"a plain role whose holder has no record", "plain-reads-lapsed", true, false},
		{"a Legion role of a project with no answering record, nobody claiming it", legionclaim.RoleToken("quiet", "INFRA-214", "reviewer"), false, false},
		{"a Legion role of a project with no answering record, its holder with no record", legionclaim.RoleToken("quiet", "INFRA-215", "reviewer"), true, false},
		{"control: a Legion role nobody claims", legionclaim.RoleToken("infra", "INFRA-211", "reviewer"), false, true},
		{"control: a Legion role whose holder has no record", legionclaim.RoleToken("infra", "INFRA-212", "reviewer"), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := keptRoleDeps(t)
			withLegionAgent(t, d, legionAgentEntry("ses_plain_reads_agent", "INFRA-213", "planner"))
			if tc.claimed {
				const holder = "ses_plain_reads_holder"
				claimRoleFor(t, d.registry, d.sessions, holder, tc.role, nil)
				if err := d.sessions.Delete(context.Background(), holder); err != nil {
					t.Fatalf("remove %s's session record: %v", holder, err)
				}
			}
			reads := countLeaderReads(t, d)
			calls, scans := watchJetStreamAPI(t, testnats.URL(t), d.client.Conn, "$JS.API.CONSUMER.>", "$JS.API.STREAM.INFO.>"), forced1541FollowScans(t, testnats.URL(t), jetStreamInboxPrefix(t, d.client.Conn))

			recorder, _ := publishThrough(d, `{"topic":"`+contracts.RoleTopicPrefix+tc.role+`","source":"agent","message":"who holds this?","keep":false}`)
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("a publish with keep false to %s: status %d, body %s; want 404 with nothing kept or handed off", tc.role, recorder.Code, recorder.Body.String())
			}
			switch got := reads.Load(); {
			case !tc.reads && got != 0:
				t.Errorf("a publish to %s with no live holder made %d reads from a bucket stream's leader, want none: no Legion agent's daemon can be handed its message", tc.role, got)
			case tc.reads && got == 0:
				t.Errorf("control: a publish to the Legion role %s with no live holder made no read from a bucket stream's leader, want its confirmation's: the count does not see them", tc.role)
			}
			switch scanned := legionRegistryConsumerCalls(scans.required(t, tc.reads, calls.callsBeforeControl(t, d.client.JS()))); {
			case !tc.reads && scanned != 0:
				t.Errorf("a publish to %s with no live holder made %d consumer calls on the Legion agent registry, want no scan of it: no Legion agent's daemon can be handed its message", tc.role, scanned)
			case tc.reads && scanned == 0:
				t.Errorf("control: a publish to the Legion role %s with no live holder made no consumer call on the Legion agent registry, want its scan's: the probe does not see them", tc.role)
			}
		})
	}
	t.Log("FORCED 1541")
}
