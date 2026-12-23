package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestPrivateListOutageDiagnosticsStayBoundedForEveryCachedRoleLane(t *testing.T) {
	t.Parallel()
	const inputBytes, unjudgedRoleCount = 4096, 256
	beforeRequest := func(_ *privateRig, blind func()) { blind() }
	beforeRenewal := func(rig *privateRig, blind func()) {
		rig.deps.afterRegistrationUnlock = func(string) { blind() }
	}
	for _, row := range []struct {
		name   string
		setup  func(*listenerwire.SubscribeRequest) []string
		outage func(*privateRig, func())
	}{
		{
			name: "stated role",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				body.HolderEpochs[" \tPUB."+strings.Repeat("x", inputBytes)+"\n "] = 1
				return nil
			},
			outage: beforeRequest,
		},
		{
			name: "topic",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				body.Topics = []string{"notifications.dispatch.issue.PUB." + strings.Repeat("x", inputBytes)}
				return nil
			},
			outage: beforeRequest,
		},
		{
			name: "six long unjudged roles",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				var topics []string
				for i := range 6 {
					role := fmt.Sprintf("PUB.%s-%d", strings.Repeat("x", inputBytes), i)
					body.HolderEpochs[role] = 1
					topics = append(topics, epochLane(role))
				}
				return topics
			},
			outage: beforeRenewal,
		},
		{
			name: "256 unjudged roles",
			setup: func(body *listenerwire.SubscribeRequest) []string {
				var topics []string
				for i := range unjudgedRoleCount {
					role := fmt.Sprintf("PUB.unjudged-%03d", i)
					body.HolderEpochs[role] = 1
					topics = append(topics, epochLane(role))
				}
				return topics
			},
			outage: beforeRenewal,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			var body listenerwire.SubscribeRequest
			if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
				t.Fatal(err)
			}
			body.ClientInstanceID = holdingProcess
			body.HolderEpochs = map[string]uint64{}
			topics := append(lanes(false, "INFRA.outage-one", "INFRA.outage-two", "INFRA.outage-three"), row.setup(&body)...)
			slices.Sort(topics)
			if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, topics); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the session's cached role lanes", func() bool {
				cached, ok := rig.deps.registry.Cached(privIntruder)
				return ok && slices.Equal(cached.Topics, topics)
			})
			row.outage(rig, blind)
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}

			answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), "/v1/interests/subscribe", string(encoded))

			requirePrivateListOutage(t, answer, row.name)
			for _, topic := range topics {
				role := strings.TrimPrefix(topic, "notifications.role.")
				failure, ok := rig.deps.registry.RenewalFailedWithin(role, privIntruder, time.Hour)
				if !ok || !errors.Is(failure.Err, errPrivateProjectsUnknown) {
					t.Fatalf("%s renewal failure = %+v, recorded %t; want the private-list outage", role, failure, ok)
				}
				length := len(failure.Err.Error())
				// The 512-byte name list, its omitted count and fixed wrappers fit below
				// 1024 bytes; the lane's own role/session identity is not shared context.
				bound := len(role) + len(privIntruder) + 1024
				if length > bound {
					t.Errorf("role of %d bytes retained diagnostic has %d bytes; want at most %d", len(role), length, bound)
				}
			}
		})
	}
}

// The fallback creates its listing after preflight, so this hook changes the list the store
// judges without changing what the handler's initial statement read.
type privateOutageOnRoleScan struct {
	jetstream.KeyValue
	blind func()
}

func (kv privateOutageOnRoleScan) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	kv.blind()
	return kv.KeyValue.Watch(ctx, keys, opts...)
}

func TestFallbackDeregistrationKeepsTheSamePrivateOutageForHeldAndAbsentStatedRoles(t *testing.T) {
	t.Parallel()
	const privateRole, laterRole = "PRIV.lead", "PUB.zeta"
	var firstBody string
	for _, row := range []struct {
		name, holder string
	}{
		{"held by another session", privOwner},
		{"unclaimed", ""},
		{"held by the caller without a lane", privIntruder},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig, blind, _ := newPrivateOutageRig(t)
			rig.makePrivate(t, "PRIV")
			if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
				t.Fatal(err)
			}
			roleKV := registryRoleKV(t, rig.deps.registry)
			if row.holder != "" {
				if err := putSweepRouteRoleClaim(roleKV, privateRole, row.holder, holdingProcess); err != nil {
					t.Fatal(err)
				}
			}
			if err := putSweepRouteRoleClaim(roleKV, laterRole, privIntruder, holdingProcess); err != nil {
				t.Fatal(err)
			}
			privateBefore := epochLeaderClaim(t, rig.deps.registry, privateRole)
			laterBefore := epochLeaderClaim(t, rig.deps.registry, laterRole)
			if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); !slices.Equal(topics, []string{releaseKeptTopic}) {
				t.Fatalf("caller topics = %v; want the same ordinary row with no role lanes", topics)
			}
			refuseRoleClaimView(t, rig.deps.registry)
			if err := rig.deps.registry.RoleViewErr(); !errors.Is(err, store.ErrRoleViewNotReady) {
				t.Fatalf("role view = %v; want ErrRoleViewNotReady so the request scans", err)
			}
			swapRegistryRoleHandle(t, rig.deps.registry, func(base bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(base.Legacy(), privateOutageOnRoleScan{KeyValue: base.WatchHandle(), blind: blind}, base.Streams())
			})
			if _, readable := rig.private.current(); !readable {
				t.Fatal("private list is unreadable before the request's preflight")
			}
			encoded, err := json.Marshal(listenerwire.UnsubscribeRequest{
				SessionID: privIntruder, ClientInstanceID: holdingProcess, HolderEpochs: map[string]uint64{privateRole: 1},
			})
			if err != nil {
				t.Fatal(err)
			}

			answer := rig.call(t, http.MethodPost, rig.namedToken(privIntruder, "INFRA"), "/v1/interests/unsubscribe", string(encoded))

			if _, readable := rig.private.current(); readable {
				t.Error("the fallback scan did not make the private list unreadable")
			}
			if after := epochLeaderClaim(t, rig.deps.registry, privateRole); !reflect.DeepEqual(after, privateBefore) {
				t.Errorf("private claim changed from %+v to %+v during the outage", privateBefore, after)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, laterRole); !reflect.DeepEqual(after, laterBefore) {
				t.Errorf("later PUB.zeta claim changed from %+v to %+v; want the scan to stop at PRIV.lead even when it is absent", laterBefore, after)
			}
			if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); !slices.Equal(topics, []string{releaseKeptTopic}) {
				t.Errorf("caller topics changed to %v during the outage; want the fixed ordinary row unchanged", topics)
			}
			requirePrivateListOutage(t, answer, row.name)
			if firstBody == "" {
				firstBody = answer.Body.String()
			} else if answer.Body.String() != firstBody {
				t.Errorf("outage body = %q; want %q regardless of the private role's occupancy", answer.Body.String(), firstBody)
			}
		})
	}
}
