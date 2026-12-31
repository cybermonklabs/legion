package main

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	natsgo "github.com/nats-io/nats.go"
)

func TestAnAgentSubjectNamesItsSessionInEitherForm(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]string{
		"notifications.agent.s1":       "s1",
		"notifications.agent._.s1":     "s1",
		"notifications.agent.INFRA.s1": "s1",
		"notifications.agent.ses-a-1":  "ses-a-1",
	} {
		if got := agentSubjectSession(subject); got != want {
			t.Errorf("agentSubjectSession(%q) = %q, want %q", subject, got, want)
		}
	}
}

func TestTheAgentPathReadsTheSessionOfEitherForm(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"INFRA", contracts.NoProject} {
		t.Run(project, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			wakes := agentWakeProbe(t, harness)
			suffix := id.New()
			recorded, elsewhere, absent := "ses_forms_recorded_"+suffix, "ses_forms_elsewhere_"+suffix, "ses_forms_absent_"+suffix
			if err := harness.sessions.Put(recorded, session.SessionEntry{
				SelfSubscribed: true, MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "e",
			}); err != nil {
				t.Fatalf("register %s: %v", recorded, err)
			}
			if _, err := harness.registry.Upsert(store.Interest{SessionID: elsewhere, MachineID: "other-machine"}, []string{contracts.LegacyAgentSubject(elsewhere)}); err != nil {
				t.Fatalf("register %s through another listener: %v", elsewhere, err)
			}

			reads, refused := harness.config, harness.config
			refused.consumerGrant = answeredBy(func(context.Context) (bool, error) { return false, nil })
			refused.consumerGrant.setRefused(func() bool { return true })
			type decision struct {
				verdict durableVerdict
				skipped int
			}
			for _, tc := range []struct {
				sessionID      string
				reads, refused decision
			}{
				{recorded, decision{durableHoldForConsumer, 0}, decision{durableAcknowledge, 1}},
				{elsewhere, decision{durableDeliver, 0}, decision{durableAcknowledge, 0}},
				{absent, decision{durableDeliver, 0}, decision{durableDeliver, 0}},
			} {
				subject := contracts.AgentSubject(project, tc.sessionID)
				for _, listener := range []struct {
					name string
					cfg  listenerDeliveryHandlerConfig
					want decision
				}{{"that reads session consumers", reads, tc.reads}, {"that may not read them", refused, tc.refused}} {
					if verdict, skipped := durableNeedsDelivery(listener.cfg, subject, 1, false); (decision{verdict, skipped}) != listener.want {
						t.Errorf("a listener %s: durableNeedsDelivery(%s) = %v, %d; want %+v", listener.name, subject, verdict, skipped, listener.want)
					}
				}
				harness.coreHandler(&natsgo.Msg{Data: marshalListenerEnvelope(t, listenerTestEnvelope(subject, "forms-"+tc.sessionID))})
			}

			body := metricsBody(t, harness)
			if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
				t.Errorf("%s = %d, want 1: only the message to the session with a record is a skip\n%s", deliveredSeries("skipped"), got, body)
			}
			if got := counterValue(t, body, deliveredSeries("wake_reported")); got != 2 {
				t.Errorf("%s = %d, want 2: each session with no record is woken, whichever listener its row names\n%s", deliveredSeries("wake_reported"), got, body)
			}
			var woken []string
			for _, report := range deliveryRecords(t, harness.logs.String(), "listener agent wake reported") {
				woken = append(woken, report.SessionID)
			}
			if want := []string{elsewhere, absent}; !slices.Equal(woken, want) {
				t.Errorf("wake lines name %q, want %q", woken, want)
			}
			awaitWake(t, wakes, wakeKindAgent, elsewhere)
			awaitWake(t, wakes, wakeKindAgent, absent)
		})
	}
}
