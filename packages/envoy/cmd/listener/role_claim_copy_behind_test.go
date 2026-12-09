package main

import (
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// staleClaimKV is the role bucket as a direct get of a replicated bucket can answer it: once
// fallBehind has given it a claim, a Get of role answers that claim, as a copy of the bucket that
// has not applied a later takeover answers, until catchUp. Every other call is the bucket's own,
// and a read from the stream's leader does not go through this handle. The registry reads through
// it from before the rig's first claim, so its installation races no read of the bucket.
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

// A role message stored for the role's previous holder after another session took the role over
// reaches the new holder and not the previous one, even while the copy of the role bucket that the
// listener's direct gets reach has not applied the takeover. The previous holder's session relay
// judges whether the message is still its session's from the role's claim (takeOverFrame); on a
// replicated bucket a direct get of that claim can answer the previous holder, and the relay then
// hands that holder the message: the sender got its answer, and the new holder never receives it.
// The kept lane's handover that follows the relay's copy resolves the holder from the claim too,
// and a stale read there walks the lane for the previous holder and gives the copy up until the
// next sweep. The copy stays behind through the relay's judgement, every handover and forward,
// and ordered markers on both holders' subjects. Control: with a current copy the message reaches
// the new holder, and not the previous one.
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
			if claim, err := rig.harness.registry.RoleClaim(testwait.Context(t), role); err != nil || claim.HolderSessionID != want {
				t.Fatalf("the registry's direct read of %s's claim names %q (%v), want %q: the copy is not as the row needs it", role, claim.HolderSessionID, err, want)
			}

			event := rig.storeDispatchMessage(t, previous, role)
			if tc.behind {
				ctx := testwait.Context(t)
				testwait.Until(t, "the previous holder's relay to copy or hand over "+event, func() (int64, bool) {
					copied := rig.copies.Load()
					return copied, copied > 0 || heardPrevious.count(event) > 0 || ctx.Err() != nil
				})
				if rig.copies.Load() == 0 && heardPrevious.count(event) == 0 {
					t.Fatalf("the previous holder's relay neither copied the role message %s to the kept lane nor handed it to %s in time: no read the copy behind is there for was made", event, previous)
				}
			}
			throughMarker := func(sessionID string, heard *heardFrames) {
				t.Helper()
				subject := contracts.LegacyAgentSubject(sessionID)
				marker := newEnvelope("agent", subject, "a marker to "+sessionID)
				rig.storeOn(t, sessionID, marker)
				heard.awaitEach(t, sessionID+" to receive the marker "+marker.EventID+" on its own subject", marker.EventID)
			}
			// The source relay has judged every earlier frame and started its handover before
			// reading this marker. Keep the stale reads installed until all resulting work ends
			// and both holders have read final markers stored after its forwards.
			throughMarker(previous, heardPrevious)
			awaitKeptHandoversIdle(t, &rig.harness.config, role)
			rig.harness.config.roleForwards.settled(t)
			throughMarker(previous, heardPrevious)
			throughMarker(next, heardNext)
			heard := heardNext.count(event) > 0
			if !heard {
				t.Errorf("the new holder %s received %v in time, want the role message %s", next, heardNext.all(), event)
			} else if n := heardNext.count(event); n != 1 {
				t.Errorf("the new holder %s received the role message %s %d times, want once", next, event, n)
			}
			requireNoneHeard(t, heardPrevious, "the previous holder "+previous, event)
			copyBehind.catchUp()
		})
	}
}
