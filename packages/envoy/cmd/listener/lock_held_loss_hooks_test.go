//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestASessionLockIsNotHeldWhileWaitingForTheMainConnection(t *testing.T) {
	t.Parallel()
	t.Run("registerPass", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_register"
		registration := consumerRegistration(sessionID, "epoch-1")
		rig.subscribe(t, registration)
		var body listenerwire.SubscribeRequest
		if err := json.Unmarshal([]byte(registration), &body); err != nil {
			t.Fatalf("decode the registration: %v", err)
		}
		plan, err := rig.deps.registry.PlanInterest(testwait.Context(t), sessionID, body.Topics)
		if err != nil {
			t.Fatalf("plan the session's interests before the cut: %v", err)
		}
		cutMainConnection(t, hold, client)
		budget, cancel := context.WithTimeout(testwait.Context(t), sendRequestBudget)
		defer cancel()
		budgetEnds, _ := budget.Deadline()
		var passErr error
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			_, _, _, passErr = rig.deps.registerPass(budget, budgetEnds, "test-machine", body, plan, session.TokenProjects{}, false, 0, nil, nil, &interestMutation{}, "", "", sessionAsked{})
		})
		testwait.Receive(t, "the registration's pass to return", returned)
		if !errors.Is(passErr, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the pass made with the main connection down answered %v, want the loss (bus.ErrRequestLostWithConnection), which its caller waits for holding nothing", passErr)
		}
	})
	t.Run("deleteConsumer", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_delete"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		cutMainConnection(t, hold, client)
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			rig.deps.consumers.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil, nil)
		})
		hold.Restore()
		testwait.Receive(t, "the consumer delete to return", returned)
	})
	t.Run("storedFilter", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		t.Cleanup(func() { relays.stop(testwait.Context(t)) })
		const sessionID = "ses_lock_held_restart"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		cutMainConnection(t, hold, client)
		run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
		var outcome relayOutcome
		var pull *bus.SessionPull
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			_, pull, outcome = relays.restart(testwait.Context(t), run)
		})
		testwait.Receive(t, "the relay restart to return", returned)
		if pull != nil {
			pull.Stop()
		}
		if outcome != relayReconnected || !errors.Is(run.connLost, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the restart made with the main connection down returned outcome %d with %v, want relayReconnected with the loss, which the relay's loop waits for holding nothing", outcome, run.connLost)
		}
	})
	t.Run("the stream of a consumer that another process made again", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		t.Cleanup(func() { relays.stop(testwait.Context(t)) })
		relays.eventsMu.Lock()
		relays.term = endlessTerm()
		relays.eventsMu.Unlock()
		const sessionID = "ses_lock_held_identity"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		consumers := rig.deps.consumers.consumers
		before, err := consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}
		follows := func(topic string) {
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
				t.Errorf("store %s on the session's row: %v", topic, err)
			}
		}
		follows("notifications.dispatch.issue.LOCKHELDIDENTITY.>")
		consumers.SetUpdateFault(func(string) error {
			consumers.SetUpdateFault(nil)
			if err := client.JS().DeleteConsumer(bus.Stream, before.Name); err != nil {
				t.Errorf("delete the consumer on another process's behalf: %v", err)
			}
			if err := createConsumerOn(t, client.Connection(), before.Name, before.Config, before.Config.OptStartSeq, before.Config.FilterSubjects); err != nil {
				t.Errorf("make the consumer again on another process's behalf: %v", err)
			}
			follows("notifications.dispatch.issue.LOCKHELDIDENTITYLATER.>")
			consumers.SetInfoFault(func(string) error {
				consumers.SetInfoFault(nil)
				cutMainConnection(t, hold, client)
				return bus.ErrSessionConsumerNotFound
			})
			return nil
		})
		run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
		var pull *bus.SessionPull
		var start bus.SessionConsumerStart
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			start, pull, _ = relays.restart(testwait.Context(t), run)
		})
		testwait.Receive(t, "the relay restart to return", returned)
		if pull == nil || !start.MadeAgain || start.StreamID == "" || run.connLost != nil {
			t.Fatalf("the restart whose main connection went after its filter was settled returned %+v with %v, want the start as it was, and a pull", start, run.connLost)
		}
		pull.Stop()
	})
	t.Run("storedFilterWrite", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_filter"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		const added = "notifications.dispatch.issue.LOCKHELDFILTER.>"
		if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
			t.Fatalf("store %s on the session's row: %v", added, err)
		}
		cutMainConnection(t, hold, client)
		var writeErr error
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			writeErr = rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rig.deps.sessions, sessionID, "the test's write")
		})
		hold.Restore()
		testwait.Receive(t, "the filter write to return once the connection was back", returned)
		if writeErr != nil {
			t.Fatalf("the filter write made with the main connection down answered %v once the connection was back, want nil: a write of the row it read again on the connection that came back", writeErr)
		}
		requireFilteredOnStoredRow(t, rig, sessionID)
	})
}
