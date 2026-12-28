package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type staleClaimKV struct {
	natsgo.KeyValue
	role  string
	stale atomic.Pointer[natsgo.KeyValueEntry]
}

func (kv *staleClaimKV) fallBehind(stale natsgo.KeyValueEntry) { kv.stale.Store(&stale) }

func (kv *staleClaimKV) catchUp() { kv.stale.Store(nil) }

func (kv *staleClaimKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if stale := kv.stale.Load(); key == kv.role && stale != nil {
		return *stale, nil
	}
	return kv.KeyValue.Get(key)
}

func TestARoleMessageForThePreviousHolderReachesTheNewHolderWhileTheClaimsCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{"the role bucket's copy is behind the takeover", true},
		{"control: the role bucket's copy is current", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newDelivererRig(t)
			const (
				previous = "ses_copy_behind_previous"
				next     = "ses_copy_behind_next"
				role     = "copy-behind"
			)
			copyBehind := &staleClaimKV{KeyValue: registryRoleKV(t, rig.harness.registry), role: role}
			setRegistryRoleKV(t, rig.harness.registry, copyBehind)
			previousStandIn := startSessionStandIn(t, rig.url, previous, answerDone)
			heardPrevious := hear(t, previousStandIn)
			rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
			rig.claim(t, previous, role, "")
			bucket, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
			if err != nil {
				t.Fatalf("open the role bucket: %v", err)
			}
			stale, err := bucket.Get(role)
			if err != nil {
				t.Fatalf("read %s's claim by %s: %v", role, previous, err)
			}

			nextStandIn := startSessionStandIn(t, rig.url, next, answerDone)
			heardNext := hear(t, nextStandIn)
			rig.subscribe(t, consumerRegistration(next, "epoch-1"))
			rig.claim(t, next, role, "")

			if tc.behind {
				copyBehind.fallBehind(stale)
			}
			want := map[bool]string{true: previous, false: next}[tc.behind]
			if claim, err := rig.harness.registry.RoleClaim(context.Background(), role); err != nil || claim.HolderSessionID != want {
				t.Fatalf("the registry's direct read of %s's claim names %q (%v), want %q: the copy is not as the row needs it", role, claim.HolderSessionID, err, want)
			}

			event := rig.storeDispatchMessage(t, previous, role)
			if tc.behind {
				if !testwait.Holds(listenerWaitBound(t), 20*time.Millisecond, func() bool {
					return rig.copies.Load() > 0 || heardPrevious.count(event) > 0
				}) {
					t.Fatalf("the previous holder's relay neither copied the role message %s to the kept lane nor handed it to %s in time: no read the copy behind is there for was made", event, previous)
				}
			}
			heard := heardNext.await(30*time.Second, event)
			copyBehind.catchUp()
			if !heard {
				t.Errorf("the new holder %s received %v in time, want the role message %s", next, heardNext.all(), event)
			} else if n := heardNext.count(event); n != 1 {
				t.Errorf("the new holder %s received the role message %s %d times, want once", next, event, n)
			}
			requireNoneHeard(t, heardPrevious, "the previous holder "+previous, event)
		})
	}
}
