//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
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
	if held := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject("INFRA.reviewer")); len(held) != 0 {
		t.Fatalf("the expiry walk made kept copies of forged frames: %+v", held)
	}
}

func TestTheExpiryWalkReadsACICopyByItsExactKeys(t *testing.T) {
	t.Parallel()
	reference, _ := expiryCIMail(t)
	rig := newExpiryRig(t, reference.Topic)
	for _, data := range [][]byte{marshalListenerEnvelope(t, reference), withKeyAfter(t, reference, "Topic", "notifications.team.a")} {
		stored := bus.StoredMessage{Subject: reference.Topic, Data: data}
		if !rig.relays.expiryNeverTold(stored, checkedStoredFrame(t, stored.Subject, stored.Data), 0) {
			t.Errorf("the loss of a CI copy that only refers to another message is told: %s", data)
		}
	}
}
