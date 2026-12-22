package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A restart must not deliver either form of another session's inbox or ambient topics from an
// older stored row. The controller's concrete mention topic and its own inbox still match.
func TestARelayRestartFiltersOnNoOtherSessionsInboxItsStoredRowNames(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const (
		sessionID = "ses_row_forged_pub"
		victim    = "ses_row_forged_priv"
		role      = "legion-pub-controller"
		lane      = "notifications.slack.*.C12345678.mention"
		otherLane = "notifications.slack.T12345678.C12345678.message"
	)
	victimNewForm := "notifications.agent.PRIV." + victim
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	claimRoles(t, rig.harness.registry, sessionID, role)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", lane))
	requireFilters(t, rig.sessionConsumerRig, sessionID, lane)

	row, _, err := rig.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row: %v", sessionID, err)
	}
	row.Topics = append(row.Topics, contracts.LegacyAgentSubject(victim), victimNewForm, otherLane)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's row: %v", sessionID, err)
	}
	interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := interests.Put(sessionID, value); err != nil {
		t.Fatalf("store %s's row naming %s's inbox: %v", sessionID, victim, err)
	}

	// A new epoch registered after the run's restart replaces the run; its restart reads the row
	// under the session's lock and writes the consumer's filter before it lets the lock go.
	unlock := rig.deps.consumers.locks.lock(sessionID)
	rig.relays.registered(sessionID, true, rig.deps.consumers.mark())
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 2)
	unlock()
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)

	requireFilters(t, rig.sessionConsumerRig, sessionID, lane)
	rig.storeEvent(t, contracts.LegacyAgentSubject(victim))
	rig.storeEvent(t, victimNewForm)
	rig.storeEvent(t, otherLane)
	mine := storeControllerHumanFrame(t, rig.harness.client, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), mine)
}
