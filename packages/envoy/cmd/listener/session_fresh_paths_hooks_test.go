//go:build testhooks

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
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

func TestARelayWhoseTermEndsAfterItsListLeavesTheListedCurrentsOpenDeleteToTheNextHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends func(rig *relayRig, current string, end func())
	}{
		{"before the keep of the listed current", func(rig *relayRig, _ string, end func()) {
			rig.deps.consumers.afterStoredRowRead = end
		}},
		{"inside the keep, at its read of the listed current", func(rig *relayRig, current string, end func()) {
			rig.deps.consumers.afterStoredRowRead = func() {
				rig.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
					if consumer == current {
						end()
					}
					return nil
				})
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri, admin := selectionHub(t)
			fresh := []bus.ConnectOption{bus.WithConsumerNames(consumernames.ModeFresh)}
			rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, uri, fresh...), uri, uri, fresh, fresh), uri, relayPauseFirst, relayPauseMax, nil)
			consumers := rig.deps.consumers.consumers
			if !consumers.Fresh() {
				t.Fatal("control: the session-consumer connection did not take the fresh mode")
			}
			const sessionID = "ses_fresh_keep_past_term"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			current, _ := freshSessionRecord(t, admin, sessionID)
			listedAt := rig.deps.consumers.mark()
			listed, whole := rig.relays.listConsumers()
			if !whole || listed[sessionID] == nil || listed[sessionID].Name != current.Current {
				t.Fatalf("control: the relays' list = %v, whole %t; want %s's current %s", listed, whole, sessionID, current.Current)
			}
			consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete's request was lost") })
			_, err := consumers.Delete(testwait.Context(t), sessionID, nil)
			consumers.SetDeleteSendFault(nil)
			if record, _ := freshSessionRecord(t, admin, sessionID); err == nil || record.Op == nil || record.Op.Kind != consumernames.OpDelete {
				t.Fatalf("control: the Delete whose request was lost = %v and left the record %+v; want an error and the delete of %s open", err, record, current.Current)
			}

			term, end := context.WithCancel(context.Background())
			rig.relays.eventsMu.Lock()
			rig.relays.term = &relayTerm{ctx: term}
			rig.relays.eventsMu.Unlock()
			row.ends(rig, current.Current, end)
			_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1), listed: listed[sessionID], listedAt: listedAt})
			rig.deps.consumers.afterStoredRowRead = nil
			consumers.SetInfoFault(nil)
			if pull != nil {
				pull.Stop()
			}
			if term.Err() == nil {
				t.Fatal("control: the term did not end inside the restart")
			}
			record, _ := freshSessionRecord(t, admin, sessionID)
			if names := consumersOf(t, admin, sessionID); pull != nil || outcome != relayRetry || !slices.Equal(names, []string{current.Current}) || record.Op == nil || record.Op.Kind != consumernames.OpDelete {
				t.Fatalf("the restart whose term ended %s = pull %t, outcome %d, and left the consumers %v and the record %+v; want no pull, relayRetry (%d), and %s still there with its delete open",
					row.name, pull != nil, outcome, names, record, relayRetry, current.Current)
			}
		})
	}
}
