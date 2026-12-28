package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/session"
)

func TestALossIsToldWhereItsAccessFactsChangedBeforeTheAnswerToTheMessageBeforeIt(t *testing.T) {
	t.Parallel()
	const topic = "notifications.github.acme.old-widgets.ci.check_run.completed"
	rig := expiryRigOn(t, expiryRelay(t))
	rig.join(t, expirySession, topic)
	data := marshalListenerEnvelope(t, listenerTestEnvelope(topic, "expiry-facts"))
	first, second := rig.storeRaw(t, topic, data), rig.storeRaw(t, topic, data)
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", first)

	facts := func() session.ExpiryAccessFacts {
		return rig.relays.expiryCandidate(rig.sessionID, rig.streamID(t), bus.StoredMessage{Sequence: second, Subject: topic, Data: data}).AccessFacts
	}
	before := facts()
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatalf("read the new table of renames: %v", err)
	}
	rig.relays.cfg.repositoryRenames = renames
	if after := facts(); after.Equal(before) {
		t.Fatalf("UNKNOWN: with the new table the message has the access facts %+v, as before", after)
	}

	rig.answered(t, first)
	rig.ageOut(t, second)
	rig.leave(t)
	rig.requireLoss(t, "after the second message expired unread", expiryReturn{topics: []string{topic}}, second)
}
