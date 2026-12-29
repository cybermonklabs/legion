package main

import (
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

			for _, tc := range []struct {
				sessionID string
				verdict   durableVerdict
				skipped   int
			}{
				{recorded, durableHoldForConsumer, 0},
				{elsewhere, durableAcknowledge, 0},
				{absent, durableDeliver, 0},
			} {
				subject := contracts.AgentSubject(project, tc.sessionID)
				if verdict, skipped := durableNeedsDelivery(harness.config, subject, 1, false); verdict != tc.verdict || skipped != tc.skipped {
					t.Errorf("durableNeedsDelivery(%s) = %v, %d; want %v, %d", subject, verdict, skipped, tc.verdict, tc.skipped)
				}
				harness.coreHandler(&natsgo.Msg{Data: marshalListenerEnvelope(t, listenerTestEnvelope(subject, "forms-"+tc.sessionID))})
			}

			body := metricsBody(t, harness)
			if got := counterValue(t, body, deliveredSeries("skipped")); got != 1 {
				t.Errorf("%s = %d, want 1: only the message to the session with a record is a skip\n%s", deliveredSeries("skipped"), got, body)
			}
			if got := counterValue(t, body, deliveredSeries("wake_reported")); got != 1 {
				t.Errorf("%s = %d, want 1: only the session with no record is woken\n%s", deliveredSeries("wake_reported"), got, body)
			}
			if reports := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(reports) != 1 || reports[0].SessionID != absent {
				t.Errorf("wake lines %+v, want one naming %s", reports, absent)
			}
			awaitWake(t, wakes, wakeKindAgent, absent)
		})
	}
}
