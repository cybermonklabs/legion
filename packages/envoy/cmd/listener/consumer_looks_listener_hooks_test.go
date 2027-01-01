//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	r.relays.looks.relaysBy(r.relays.wanted)
	retry := r.fake.Now().Add(relayRetryFirst)
	r.gain(&bindEvidence{heldBefore: true})
	r.fake.AwaitArmedAt(t, "the relay's retry of the restart that failed", retry)
	consumers.SetCreateFault(nil)
	consumers.SetDeleteSendFault(nil)
	consumers.SetInfoFault(nil)
	left.relay = r.awaitRelay(t, landedCreateSession, "wait for its retry", func(view relayView) bool { return !view.started })
	r.requireRestarts(t, "after the restart that failed", nil, 0)
	return left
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
				made := streamLastSeq(t, r.harness.client)
				if row != moved {
					r.relays.clearOwned(nil)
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
				_, reading := storeAs(t, r.relayRig, "ses_restart_reading", "reading-")
				want, records := map[string]float64{}, 0
				switch row {
				case moved:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				case movedLost:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
					r.gain(&bindEvidence{heldBefore: true})
				case held:
					r.gain(&bindEvidence{holder: &bindRead{}})
				case kept:
					want, records = map[string]float64{consumerRestartRedeliver: 1}, 1
					r.gain(&bindEvidence{heldBefore: true})
				}
				if row != stopped {
					r.awaitStarted(t, landedCreateSession)
					awaitRelayRecords(t, r.lines, relayEventConsumerRecreated, map[string]any{"session_id": landedCreateSession}, records)
					r.requireRestarts(t, "after this process's relay started again", want, records)
				}
				r.requireForgottenAtTheEnd(t)
				for _, got := range r.requireRestarts(t, "after the session's end and its consumer's delete", want, records) {
					requireRecreation(t, got, r.relay, made, reading)
				}
			})
		}
	}
}

func TestADeleteReportsTheRecreationItFinds(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("names %s, the first delete fails: %t", mode, fails), func(t *testing.T) {
				t.Parallel()
				r := leaveReplacement(t, mode, true)
				made := r.info(t).Name
				r.endSession(t)
				if fails {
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
					if err := r.harness.client.JS().DeleteConsumer(bus.Stream, made); err != nil {
						t.Fatalf("delete the consumer before the retry: %v", err)
					}
				}
				if done := r.deleteConsumer(t); done != consumerDeleted {
					t.Fatalf("the delete ended %v, want the consumer deleted", done)
				}
				wrote := r.requireRestarts(t, "after the delete", map[string]float64{consumerRestartRedeliver: 1}, 1)
				if got := wrote[0]; got["relay_id"] != r.relay.id || got["run_id"] != r.relay.owner {
					t.Errorf("the record names relay %q and run %q, want %q and %q", got["relay_id"], got["run_id"], r.relay.id, r.relay.owner)
				}
				r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				r.awaitStarted(t, landedCreateSession)
				r.requireRestarts(t, "after the session registered again", map[string]float64{consumerRestartRedeliver: 1}, 1)
			})
		}
	}
}

func TestADeleteLooksAtEachConsumerThatItReads(t *testing.T) {
	t.Parallel()
	const (
		stays    = "the consumer stays"
		goes     = "another process deletes the consumer between two rounds"
		open     = "another process deletes the consumer between two rounds, and leaves its operation open"
		reserved = "the consumer vanishes once the delete is reserved"
	)
	for _, order := range []string{stays, goes, open, reserved} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFresh)
			r.replacedElsewhere(t)
			found := r.info(t)
			r.ends(t)
			r.relays.runExited(r.run, relayCancelSessionGone)
			info, err := r.harness.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			stream := info.Config.Metadata[bus.StreamIDMetadataKey]
			other, consumers := r.otherProcess(t, consumernames.ModeFresh), r.deps.consumers.consumers
			reads := 0
			consumers.SetInfoFault(func(name string) error {
				if name != found.Name {
					return nil
				}
				switch reads++; {
				case reads == 1 && order != reserved:
					if err := other.RecordLastFloor(testwait.Context(t), landedCreateSession, found.Name, found.AckFloor.Stream+1, stream); err != nil {
						t.Errorf("the plant did not take: the write that the delete conflicts with = %v", err)
					}
				case reads == 2 && order == reserved:
					if err := r.harness.client.JS().DeleteConsumer(bus.Stream, found.Name); err != nil {
						t.Errorf("the plant did not take: delete the consumer: %v", err)
					}
				case reads == 2 && order != stays:
					if order == open {
						other.SetDeleteAnswerFault(func(string) error { return errors.New("the delete's answer was lost") })
					}
					if _, _, err := other.DeleteAnswered(testwait.Context(t), landedCreateSession, nil); (err != nil) != (order == open) {
						t.Errorf("the plant did not take: the other process's delete = %v", err)
					}
				}
				return nil
			})
			r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil, nil)
			consumers.SetInfoFault(nil)
			if reads < 2 {
				t.Fatalf("the plant did not take: the delete read the consumer %d times", reads)
			}
			if counted, want := r.since(t), map[string]float64{metrics.Other: 1}; !maps.Equal(counted, want) {
				t.Errorf("counted %v, want %v", counted, want)
			}
		})
	}
}

func TestARestartLooksBeforeItLetsTheSessionsLockGo(t *testing.T) {
	t.Parallel()
	r, _ := newLandedCreateRig(t, consumernames.ModeFixed)
	registered := make(chan int, 1)
	r.deps.consumers.consumers.SetCreateFault(func(string) error {
		r.deps.consumers.consumers.SetCreateFault(nil)
		go func() {
			registered <- serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1")).Code
		}()
		return nil
	})
	if first := r.restart(t); first.pull == nil {
		t.Fatalf("the restart = %+v, want a pull", first)
	}
	if code := testwait.Receive(t, "the registration that waited for the restart's lock", registered); code != http.StatusOK {
		t.Fatalf("the registration was answered %d", code)
	}
	r.requireRestarts(t, "after the restart and the registration", map[string]float64{consumerRestartRedeliver: 1}, 1)
}

func TestARegistrationsSlowCreateIsKnownBeforeItLands(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	want := []countedRestart{{reason: consumerRestartLost, from: byRegistration}}
	info := r.info(t)
	let, landed := r.registersSlowly(t, func(hold func()) {
		r.createThen(t, info.Config, info.AckFloor.Stream+1, info.Config.FilterSubjects, func() error { hold(); return answerLost() })
	})
	free := r.deps.consumers.locks.lock(landedCreateSession)
	restarted := make(chan landedRestart, 1)
	go func() { restarted <- r.restart(t) }()
	awaitLockUsers(t, &r.deps.consumers.locks, landedCreateSession, 2)
	let()
	testwait.Until(t, "the create to end", func() (bool, bool) {
		ended := r.deps.consumers.inFlight(landedCreateSession) == nil
		return ended, ended
	})
	free()
	found := testwait.Receive(t, "the relay's restart to end", restarted)
	if found.pull == nil {
		t.Fatalf("the plant did not take: the relay's restart = %+v, want the new consumer and a pull", found)
	}
	found.pull.Stop()
	testwait.Receive(t, "the create to land", landed)
	r.requireCounted(t, "after the relay found the consumer and the create landed", want, r.readings(want))
}

// The record of a consumer that another process made carries no reading of a create that the server
// refused. Control: keep the refusal of a create that ends after its registration's answer.
func TestARefusedSlowCreateLeavesNoReadingBehind(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	filters := r.info(t).Config.FilterSubjects
	let, landed := r.registersSlowly(t, func(hold func()) {
		consumers := r.deps.consumers.consumers
		consumers.SetCreateFault(func(string) error { consumers.SetCreateFault(nil); hold(); return errCreateRefused })
	})
	let()
	testwait.Receive(t, "the refused create to end", landed)
	if start, err := r.otherProcess(t, consumernames.ModeFixed).Ensure(testwait.Context(t), landedCreateSession, filters, 0); err != nil || !start.Created {
		t.Fatalf("the plant did not take: the other process's create = %+v, %v", start, err)
	}
	r.starts(t)
	want := []countedRestart{{reason: consumerRestartLost}}
	r.requireCounted(t, "after the relay found the consumer that another process made", want, r.readings(want))
}
