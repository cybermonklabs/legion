//go:build testhooks

package main

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The server's performed delete is evidence even when the selection record's later clear
// fails. A retry must not count the same owed messages twice. By contrast, a delete whose
// answer was lost proves no performed deletion, even when this test knows the server applied it.
func TestAConsumerDeleteCountsPerformedExpiryEvenWhenSelectionClearFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		clearFails bool
		want       float64
	}{
		{"the selection record refuses its clear", true, 2},
		{"control: the delete answer was lost", false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri, admin := selectionHub(t)
			client, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			rig := newSessionConsumerRigOn(t, client, uri)
			met := metrics.New()
			delivery := rig.deps.consumers
			delivery.outcomes = newDeliveryOutcomes(met)
			freezeRegistrationBudgets(rig.deps)
			const sessionID = "ses_delete_clear_error"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			current, _ := freshSessionRecord(t, admin, sessionID)
			for range 2 {
				publish(t, client, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "owed"))
			}
			testwait.Eventually(t, "the fresh consumer to owe both messages", func() bool {
				info, err := delivery.consumers.Info(testwait.Context(t), sessionID)
				return err == nil && info.NumPending == 2
			})
			if err := rig.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
				t.Fatal(err)
			}
			js, err := admin.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			selection, err := js.StreamInfo("KV_"+consumernames.SessionBucket, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatal(err)
			}
			original := selection.Config
			faultReached := false
			delivery.consumers.SetDeleteAnswerFault(func(name string) error {
				if name != current.Current {
					return errors.New("the delete named another consumer")
				}
				faultReached = true
				if !row.clearFails {
					return errors.New("the delete answer was lost")
				}
				selection.Config.MaxMsgSize = 1
				_, err := js.UpdateStream(&selection.Config, natsgo.Context(testwait.Context(t)))
				return err
			})
			t.Cleanup(func() { delivery.consumers.SetDeleteAnswerFault(nil) })
			if gone := delivery.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil, nil); gone {
				t.Fatal("a delete with an error was reported successful")
			}
			if !faultReached || len(consumersOf(t, admin, sessionID)) != 0 || !strings.Contains(rig.harness.logs.String(), "session consumer delete failed") {
				t.Fatalf("the delete fault was reached %t, remaining consumers %v, logs:\n%s",
					faultReached, consumersOf(t, admin, sessionID), rig.harness.logs.String())
			}
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeExpired): row.want, expirySeries(expirySessionGone): row.want})
			delivery.consumers.SetDeleteAnswerFault(nil)
			if row.clearFails {
				if _, err := js.UpdateStream(&original, natsgo.Context(testwait.Context(t))); err != nil {
					t.Fatal(err)
				}
			}
			if !delivery.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil, nil) {
				t.Fatal("the retry did not clear the selection of the absent consumer")
			}
			requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeExpired): row.want, expirySeries(expirySessionGone): row.want})
		})
	}
}
