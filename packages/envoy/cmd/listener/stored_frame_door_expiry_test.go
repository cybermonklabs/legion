//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheExpiryWalkOwesNoForgedStoredFrame(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t, "notifications.team.a")
	for _, forged := range doorForgedFrames(rig.sessionID) {
		rig.storeRaw(t, forged.subject, []byte(forged.data))
	}
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(rig.sessionID), "door-expiry-control")
	genuine := rig.storeRaw(t, item.Topic, marshalListenerEnvelope(t, item))
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "expiry stored-frame door keeps only the genuine frame", genuine)
}
