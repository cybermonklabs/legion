package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type leftReplacement struct {
	*landedCreateRig
	mode     consumernames.Mode
	replaced *jetstream.ConsumerInfo
	relay    relayView
}

func leaveReplacement(t *testing.T, mode consumernames.Mode, landed bool) *leftReplacement {
	t.Helper()
	r, replaced := newLandedCreateRig(t, mode)
	r.relays.runExited(r.run, relayCancelNotOurs)
	left := &leftReplacement{landedCreateRig: r, mode: mode, replaced: replaced}
	consumers := r.deps.consumers.consumers
	unsent := func(string) error { return errors.New("the request was not sent") }
	switch {
	case landed:
		r.createThen(t, replaced.Config, 3, replaced.Config.FilterSubjects, answerLost)
	case mode == consumernames.ModeFixed:
		consumers.SetDeleteSendFault(unsent)
	default:
		consumers.SetCreateFault(unsent)
	}
	if mode == consumernames.ModeFresh {
		consumers.SetInfoFault(func(name string) error {
			if name == replaced.Name {
				return nil
			}
			return errors.New("the created consumer was not read")
		})
	}
	retry := r.fake.Now().Add(relayRetryFirst)
	r.relays.setOwned(true)
	r.fake.AwaitArmedAt(t, "the relay's retry of the restart that failed", retry)
	consumers.SetCreateFault(nil)
	consumers.SetDeleteSendFault(nil)
	consumers.SetInfoFault(nil)
	left.relay = r.awaitRelay(t, landedCreateSession, "wait for its retry", func(view relayView) bool { return !view.started })
	r.requireRestarts(t, "after the restart that failed", nil, 0)
	return left
}

func (r *leftReplacement) awaitNoRelay(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the session's relay on this process to end", func() (relayView, bool) {
		view, ok := r.relayOf(landedCreateSession)
		return view, !ok
	})
}

func (r *leftReplacement) restartElsewhere(t *testing.T) int {
	t.Helper()
	other, err := bus.ConnectSessionConsumers([]string{r.url}, 0, nil, bus.WithReplicas(1), bus.WithConsumerNames(r.mode))
	if err != nil {
		t.Fatalf("connect the other process: %v", err)
	}
	t.Cleanup(other.Close)
	reported := 0
	for range 3 {
		start, err := other.RestartAtFloor(testwait.Context(t), landedCreateSession, r.replaced.Config.FilterSubjects)
		var unconfirmed *bus.UnconfirmedCreateError
		if errors.As(err, &unconfirmed) {
			reported++
			continue
		}
		if err != nil {
			t.Fatalf("restart the consumer from the other process: %v", err)
		}
		if start.Created {
			reported++
		}
		return reported
	}
	t.Fatal("the other process's restarts never gave it a start")
	return reported
}

func (r *leftReplacement) endSession(t *testing.T) {
	t.Helper()
	if err := r.harness.sessions.Delete(testwait.Context(t), landedCreateSession); err != nil {
		t.Fatalf("delete the session's record: %v", err)
	}
	r.awaitNoRelay(t)
}

func (r *leftReplacement) deleteConsumer(t *testing.T) consumerDelete {
	t.Helper()
	return r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil)
}

func TestARecreationIsReportedByOneProcess(t *testing.T) {
	t.Parallel()
	const (
		moved     = "the session moves to another listener and back"
		movedLost = "the session moves to another listener and back while the binding is lost"
		held      = "another process of the machine holds the binding in between"
		kept      = "no other process holds the binding in between"
		stopped   = "another process of the machine holds the binding, and the session ends"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range []string{moved, movedLost, held, kept, stopped} {
			t.Run(fmt.Sprintf("names %s, %s", mode, row), func(t *testing.T) {
				t.Parallel()
				r := leaveReplacement(t, mode, mode == consumernames.ModeFresh || row == kept)
				gain := func(evidence *bindEvidence) {
					r.relays.bindings.mu.Lock()
					r.relays.bindings.latest = evidence
					r.relays.bindings.mu.Unlock()
					r.relays.setOwned(true)
				}
				if row != moved {
					r.relays.setOwned(false)
				}
				elsewhere := 0
				if row == moved || row == movedLost {
					registeredElsewhere(t, r.outcomeRig, landedCreateSession)
					r.awaitNoRelay(t)
				}
				r.awaitNoRelay(t)
				if row != kept {
					if elsewhere = r.restartElsewhere(t); elsewhere != 1 {
						t.Fatalf("the plant did not take: the other process reported %d recreations, want 1", elsewhere)
					}
				}
				want, records := map[string]float64{}, 0
				switch row {
				case moved:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				case movedLost:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
					gain(&bindEvidence{heldBefore: true})
				case held:
					gain(&bindEvidence{holder: &bindRead{}})
				case kept:
					want, records = map[string]float64{consumerRestartRedeliver: 1}, 1
					retry := r.fake.Now().Add(relayRetryFirst)
					gain(&bindEvidence{heldBefore: true})
					r.fake.AwaitArmedAt(t, "the relay's retry after the restart that reports", retry)
					r.fake.Advance(relayRetryFirst)
				case stopped:
					r.endSession(t)
					if done := r.deleteConsumer(t); done != consumerDeleted {
						t.Fatalf("the delete ended %v, want the consumer deleted", done)
					}
					r.requireRestarts(t, "after the delete", nil, 0)
					return
				}
				r.awaitStarted(t, landedCreateSession)
				r.requireRestarts(t, "after this process's relay started again", want, records)
			})
		}
	}
}

func TestADeleteReportsTheRecreationItFinds(t *testing.T) {
	t.Parallel()
	const (
		once         = "the relay ended first"
		retried      = "the delete fails once"
		anotherBegan = "another process began the replacement"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		rows := []string{once, retried}
		if mode == consumernames.ModeFresh {
			rows = append(rows, anotherBegan)
		}
		for _, row := range rows {
			t.Run(fmt.Sprintf("names %s, %s", mode, row), func(t *testing.T) {
				t.Parallel()
				r := leaveReplacement(t, mode, true)
				run, relay, reason := r.relay.owner, r.relay.id, consumerRestartRedeliver
				r.endSession(t)
				if row == anotherBegan {
					r.deps.consumers.consumers.ForgetReplacement(landedCreateSession)
					run, relay, reason = "", "", metrics.Other
				}
				if row == retried {
					r.deps.consumers.consumers.SetDeleteSendFault(func(name string) error {
						if mode == consumernames.ModeFresh && name == r.replaced.Name {
							return nil
						}
						r.deps.consumers.consumers.SetDeleteSendFault(nil)
						return errors.New("the delete was not sent")
					})
					if done := r.deleteConsumer(t); done != consumerFailed {
						t.Fatalf("the plant did not take: the first delete ended %v, want a failure", done)
					}
				}
				if done := r.deleteConsumer(t); done != consumerDeleted {
					t.Fatalf("the delete ended %v, want the consumer deleted", done)
				}
				wrote := r.requireRestarts(t, "after the delete", map[string]float64{reason: 1}, 1)
				if got := wrote[0]; got["relay_id"] != relay || got["run_id"] != run {
					t.Errorf("the record names relay %q and run %q, want %q and %q", got["relay_id"], got["run_id"], relay, run)
				}
			})
		}
	}
}
