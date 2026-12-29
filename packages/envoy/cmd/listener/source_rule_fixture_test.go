package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestSourceRuleRoleLaneJudgesBeforeItsForward(t *testing.T) {
	t.Parallel()
	const source, holder, role = "github", "ses_source_fixture", "PP.source-fixture"
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true))
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	item := listenerTestEnvelope("notifications.role."+role, "fixture-"+id.New())
	item.Source = source
	harness.coreHandler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	harness.config.roleForwards.settled(t)
	if got := len(callerKeyStored(t, harness.client, contracts.LegacyAgentSubject(holder))); got != 0 {
		t.Errorf("stored %d forwards before judging the role subject", got)
	}
	assertNothingKept(t, harness.client, role)
	requireSourceRuleCount(t, harness, "forged_source", "github", 1)
}
