package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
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

func (r *landedCreateRig) gain(evidence *bindEvidence) {
	r.relays.bindings.mu.Lock()
	r.relays.bindings.latest = evidence
	r.relays.bindings.mu.Unlock()
	r.relays.setOwned(true)
}

func (r *landedCreateRig) awaitNoRelay(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the session's relay on this process to end", func() (relayView, bool) {
		view, ok := r.relayOf(landedCreateSession)
		return view, !ok
	})
}

func (r *landedCreateRig) otherProcess(t *testing.T, mode consumernames.Mode) *bus.SessionConsumers {
	t.Helper()
	threshold := inactiveThresholdFor(r.harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval)
	other, err := bus.ConnectSessionConsumers([]string{r.url}, threshold, nil, bus.WithReplicas(1), bus.WithConsumerNames(mode))
	if err != nil {
		t.Fatalf("connect the other process: %v", err)
	}
	t.Cleanup(other.Close)
	return other
}

func (r *leftReplacement) restartElsewhere(t *testing.T) int {
	t.Helper()
	other := r.otherProcess(t, r.mode)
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

func (r *landedCreateRig) endSession(t *testing.T) {
	t.Helper()
	if err := r.harness.sessions.Delete(testwait.Context(t), landedCreateSession); err != nil {
		t.Fatalf("delete the session's record: %v", err)
	}
	r.awaitNoRelay(t)
}

func (r *landedCreateRig) deleteConsumer(t *testing.T) consumerDelete {
	t.Helper()
	return r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil)
}

// runsThatLooked tells which runs' starts have found a consumer from here on. A relay that another
// run takes over stays started, so its record does not tell when that run has.
func (r *landedCreateRig) runsThatLooked() func(runID string) bool {
	var looked sync.Map
	looks := &r.relays.looks
	looks.mu.Lock()
	defer looks.mu.Unlock()
	onLook := looks.onLook
	looks.onLook = func(look consumerLook) {
		onLook(look)
		if look.by == lookRestart && !look.start.CreatedAt.IsZero() {
			looked.Store(look.runID, true)
		}
	}
	return func(runID string) bool {
		_, has := looked.Load(runID)
		return has
	}
}

func requireRecreation(t *testing.T, got map[string]any, by relayView, reading, boundary uint64) {
	t.Helper()
	if got["relay_id"] != by.id || got["run_id"] != by.owner || got["last_seq"] != float64(reading) || got["boundary"] != float64(boundary) {
		t.Errorf("the record of the recreation is %v, want relay %s, run %s, last_seq %d and boundary %d", got, by.id, by.owner, reading, boundary)
	}
}

func (r *landedCreateRig) requireForgottenAtTheEnd(t *testing.T) {
	t.Helper()
	r.endSession(t)
	if done := r.deleteConsumer(t); done != consumerDeleted {
		t.Fatalf("the delete ended %v, want the consumer deleted", done)
	}
	if r.relays.looks.remembers(landedCreateSession) {
		t.Error("the listener still remembers the session once it ended and its consumer was deleted")
	}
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
			r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil)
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

func (r *landedCreateRig) holdLoop(t *testing.T) (release func()) {
	t.Helper()
	const other = "ses_landed_create_loop"
	reached, let := make(chan struct{}), make(chan struct{})
	var once, letOnce sync.Once
	r.relays.beforeApplyLock = func(sessionID string, _ relayEvent) {
		if sessionID == other {
			once.Do(func() { close(reached); <-let })
		}
	}
	release = func() { letOnce.Do(func() { close(let) }) }
	t.Cleanup(release)
	r.gain(&bindEvidence{heldBefore: true})
	r.subscribe(t, consumerRegistration(other, "epoch-1"))
	testwait.Receive(t, "the relay loop to stop at the other session", reached)
	return release
}

func (r *landedCreateRig) replaceElsewhere(t *testing.T, mode consumernames.Mode) {
	t.Helper()
	r.leavesRequest(t)
	before := r.info(t)
	elsewhere := &leftReplacement{landedCreateRig: r, mode: mode, replaced: before}
	if made := elsewhere.restartElsewhere(t); made != 1 || r.info(t).Created.Equal(before.Created) {
		t.Fatalf("the plant did not take: the other process reported %d recreations, want 1", made)
	}
}

type loopEvent int

const (
	loopMoved loopEvent = iota
	loopMovedUnheard
	loopEnded
	loopHeld
	loopHeldUnseen
)

type loopRow struct {
	name, window string
	event        loopEvent
}

func loopRows() []loopRow {
	return []loopRow{
		{name: "the session moves to another listener and back", event: loopMoved},
		{name: "the session moves to another listener and back, and the relays hear no change", event: loopMovedUnheard},
		{name: "the session ends and registers again", event: loopEnded},
		{name: "another process holds the binding, and the session registers before the loop reads the gain", event: loopHeld},
		{name: "another process held the binding, and this one binds again and finds no other holder", window: windowSameBinding, event: loopHeldUnseen},
	}
}

func TestTheRestartCountBetweenTwoPassesOfTheLoop(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range loopRows() {
			t.Run(fmt.Sprintf("names %s, %s", mode, row.name), func(t *testing.T) {
				t.Parallel()
				r, _ := newLandedCreateRig(t, mode)
				startSessionStandIn(t, r.url, landedCreateSession, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
				since := streamLastSeq(t, r.harness.client)
				r.relays.runExited(r.run, relayCancelNotOurs)
				release := r.holdLoop(t)
				r.relays.looks.relaysBy(r.relays.wanted)
				if !r.relays.looks.remembers(landedCreateSession) {
					t.Fatal("the plant did not take: the listener remembers no consumer of the session")
				}
				old := r.awaitStarted(t, landedCreateSession)
				begun := r.createRead(t, since)
				counted := &restartRig{landedCreateRig: r}
				counted.counts = counted.reasons(t)
				var before float64
				for _, count := range counted.counts {
					before += count
				}
				counted.wrote = len(awaitRelayRecords(t, r.lines, relayEventConsumerRecreated, map[string]any{"session_id": landedCreateSession}, int(before)))
				started := r.runsThatLooked()
				switch row.event {
				case loopMoved, loopMovedUnheard:
					if row.event == loopMovedUnheard {
						r.relays.stopChange()
					}
					registeredElsewhere(t, r.outcomeRig, landedCreateSession)
					r.replaceElsewhere(t, mode)
				case loopEnded:
					if err := r.harness.sessions.Delete(testwait.Context(t), landedCreateSession); err != nil {
						t.Fatalf("delete the session's record: %v", err)
					}
					r.replaceElsewhere(t, mode)
				case loopHeld, loopHeldUnseen:
					r.relays.setOwned(false)
					r.replaceElsewhere(t, mode)
					evidence := &bindEvidence{heldBefore: true}
					if row.event == loopHeld {
						evidence = &bindEvidence{holder: &bindRead{}}
					}
					r.gain(evidence)
				}
				r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				want := map[string]float64{}
				if row.event == loopHeldUnseen {
					want[metrics.Other] = 1
				}
				if got := counted.since(t); !maps.Equal(got, want) {
					t.Errorf("after the registration %s counted %v, want %v", consumerRestartsMetric, got, want)
				}
				elsewhere := r.info(t).Created
				_, reading := storeAs(t, r.relayRig, "ses_restart_reading", "reading-")
				release()
				next := r.awaitRelay(t, landedCreateSession, "start again in a new run", func(view relayView) bool {
					return view.owner != old.owner && started(view.owner)
				})
				testwait.Until(t, "the new run's pull to wait on the consumer", func() (int, bool) {
					waiting := r.info(t).NumWaiting
					return waiting, waiting > 0
				})
				if !r.info(t).Created.Equal(elsewhere) {
					want[consumerRestartRedeliver] = 1
				}
				if got := counted.since(t); !maps.Equal(got, want) {
					t.Errorf("after the relay's start %s counted %v, want %v", consumerRestartsMetric, got, want)
				}
				if row.event == loopMovedUnheard {
					r.relays.stopChange = r.harness.sessions.OnChange(r.relays.onChange)
				}
				r.requireForgottenAtTheEnd(t)
				if got := counted.since(t); !maps.Equal(got, want) {
					t.Errorf("after the session's end and its consumer's delete %s counted %v, want %v", consumerRestartsMetric, got, want)
				}
				wrote := counted.recreatedRecords()[counted.wrote:]
				if len(wrote) != len(want) {
					t.Fatalf("the relay log holds %d new consumer_recreated records, want one for each count of %v: %v", len(wrote), want, wrote)
				}
				if want[metrics.Other] == 1 {
					requireRecreation(t, wrote[0], old, begun, old.boundary)
				}
				if want[consumerRestartRedeliver] == 1 {
					requireRecreation(t, wrote[len(wrote)-1], next, reading, reading)
				}
			})
		}
	}
}

func TestARegistrationWhoseEntryWriteFailsMakesNoLook(t *testing.T) {
	t.Parallel()
	r, _ := newLandedCreateRig(t, consumernames.ModeFixed)
	entry, err := r.harness.sessions.Get(landedCreateSession)
	if err != nil {
		t.Fatalf("read the session's record: %v", err)
	}
	registeredElsewhere(t, r.outcomeRig, landedCreateSession)
	if r.relays.looks.remembers(landedCreateSession) {
		t.Fatal("the plant did not take: the listener remembers a session that moved away")
	}
	js, err := jetstream.New(r.admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	limit := func(size int32) {
		t.Helper()
		stream, err := js.Stream(testwait.Context(t), "KV_"+bus.SessionBucket)
		if err != nil {
			t.Fatalf("read the session bucket's stream: %v", err)
		}
		config := stream.CachedInfo().Config
		config.MaxMsgSize = size
		if _, err := js.UpdateStream(testwait.Context(t), config); err != nil {
			t.Fatalf("limit the session bucket's records to %d bytes: %v", size, err)
		}
	}
	limit(1)
	if code := serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1")).Code; code == http.StatusOK {
		t.Fatal("the plant did not take: the registration whose entry the bucket refuses was answered 200")
	}
	limit(-1)
	r.relays.stopChange()
	r.replaceElsewhere(t, consumernames.ModeFixed)
	if err := r.harness.sessions.Put(landedCreateSession, entry); err != nil {
		t.Fatalf("register the session through another process of the machine: %v", err)
	}
	if next := r.restart(t); next.pull == nil {
		next = r.restart(t)
	}
	series := seriesOf(t, string(r.met.Text(consumerRestartsMetric)), consumerRestartsMetric)
	if got := series[`reason="`+metrics.Other+`"`] + series[`reason="`+consumerRestartLost+`"`]; got != 0 {
		t.Errorf("%s counts %g for a consumer that the other listener replaced, want 0", consumerRestartsMetric, got)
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

func (r *landedCreateRig) lists(listed *jetstream.ConsumerInfo) {
	r.run.listed, r.run.listedAt, r.run.releaseCalls = listed, r.deps.consumers.mark(), r.relays.looks.holdCalls()
}

// The relay's first start keeps the consumer that the gain listed without a call. A call of this
// listener since the list that did not find exactly that consumer makes the list untrue, and the start
// then reads the consumer again. Control: a start that trusts the list after such a call names the
// consumer that is gone.
func TestAStartOnTheGainsListReadsAgainAfterACall(t *testing.T) {
	t.Parallel()
	const (
		none      = "no call ended"
		made      = "a registration made the consumer again"
		foundMade = "a registration found the consumer, and the next made it again"
		foundNone = "a filter write found none, and another process made the consumer again"
	)
	for _, row := range []string{none, made, foundMade, foundNone} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r, first := newLandedCreateRig(t, consumernames.ModeFixed)
			listed := *first
			listed.NumAckPending = 0
			r.lists(&listed)
			lost := map[string]float64{}
			switch row {
			case foundMade:
				r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				fallthrough
			case made:
				r.remake(t, first.Name)
				lost[`reason="`+consumerRestartLost+`"`] = 1
			case foundNone:
				if err := r.harness.client.JS().DeleteConsumer(bus.Stream, first.Name); err != nil {
					t.Fatalf("delete the session's consumer: %v", err)
				}
				if err := r.deps.consumers.storedFilterWrite(testwait.Context(t), r.deps.registry, r.deps.sessions, landedCreateSession, "the test's write"); err != nil {
					t.Fatalf("the filter write that finds no consumer: %v", err)
				}
				if err := r.createsConsumer(t, first.Name, first.Config, first.Config.OptStartSeq, first.Config.FilterSubjects); err != nil {
					t.Fatalf("make the consumer again on another process's behalf: %v", err)
				}
				lost[`reason="`+metrics.Other+`"`] = 1
			}
			want := r.info(t).Created
			if want.Equal(first.Created) != (row == none) {
				t.Fatalf("the plant did not take: the consumer was made at %s, and the listed one at %s", want, first.Created)
			}
			if start := r.restart(t); start.pull == nil || !start.start.CreatedAt.Equal(want) {
				t.Fatalf("the start = %+v, want a pull on the consumer created at %s", start, want)
			}
			if held := r.relays.looks.called; held != nil {
				t.Errorf("the start left the hold on this listener's calls: %v", held)
			}
			for reason, count := range seriesOf(t, string(r.met.Text(consumerRestartsMetric)), consumerRestartsMetric) {
				if count != lost[reason] {
					t.Errorf("%s{%s} counts %g, want %g", consumerRestartsMetric, reason, count, lost[reason])
				}
			}
		})
	}
}

// While a listener gains the sessions, a call that it serves finds the consumer that the gain listed, or
// learns nothing of it, and then another listener's session works on a message. The relay's first start
// keeps the consumer as it was listed, so that message comes once. Where the call changed the filter,
// the listed one is old, and the start has the message sent again. Control: a start that reads the
// consumer again after every call finds the message unconfirmed, and has it sent again.
func TestAStartOnTheGainsListKeepsTheConsumerThatACallFound(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.during-the-gain"
	writes := func(t *testing.T, r *restartRig) error {
		t.Helper()
		return r.deps.consumers.storedFilterWrite(testwait.Context(t), r.deps.registry, r.deps.sessions, landedCreateSession, "the test's write")
	}
	for _, row := range []struct {
		name  string
		only  consumernames.Mode
		again bool
		play  func(*testing.T, *restartRig)
	}{
		{name: "a registration finds the consumer", play: func(t *testing.T, r *restartRig) {
			r.lists(r.info(t))
			r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
		}},
		{name: "a registration's first read is answered 10008, and its retry finds the consumer", play: func(t *testing.T, r *restartRig) {
			r.lists(r.info(t))
			consumers, reads := r.deps.consumers.consumers, 0
			consumers.SetInfoFault(func(name string) error {
				if reads++; reads == 1 {
					return leaderlessRead(name)
				}
				return nil
			})
			defer consumers.SetInfoFault(nil)
			r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
			if reads < 2 {
				t.Fatalf("the plant did not take: the registration read its consumer %d times", reads)
			}
		}},
		{name: "a registration's filter update is refused", play: func(t *testing.T, r *restartRig) {
			r.lists(r.info(t))
			consumers := r.deps.consumers.consumers
			consumers.SetUpdateFault(func(string) error { return errCreateRefused })
			defer consumers.SetUpdateFault(nil)
			if answer := serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1", topic)); answer.Code == http.StatusOK {
				t.Fatalf("the plant did not take: the registration whose update is refused was answered %d %s", answer.Code, answer.Body)
			}
		}},
		{name: "a registration's create lands before the list, and is answered after the registration", only: consumernames.ModeFixed, play: func(t *testing.T, r *restartRig) {
			info := r.info(t)
			let, landed := r.registersSlowly(t, func(hold func()) {
				r.createThen(t, info.Config, info.AckFloor.Stream+1, info.Config.FilterSubjects, func() error {
					r.lists(r.info(t))
					hold()
					return answerLost()
				})
			})
			let()
			testwait.Receive(t, "the create to land", landed)
		}},
		{name: "a filter write changes nothing", play: func(t *testing.T, r *restartRig) {
			r.lists(r.info(t))
			if err := writes(t, r); err != nil {
				t.Fatalf("the filter write that changes nothing: %v", err)
			}
		}},
		{name: "a filter write's read of the consumer fails", play: func(t *testing.T, r *restartRig) {
			r.lists(r.info(t))
			consumers, unread := r.deps.consumers.consumers, errors.New("the read got no answer")
			consumers.SetInfoFault(func(string) error { return unread })
			defer consumers.SetInfoFault(nil)
			if err := writes(t, r); err != nil && !errors.Is(err, unread) {
				t.Fatalf("the filter write whose read fails: %v", err)
			}
		}},
		{name: "a filter write changes the filter", again: true, play: func(t *testing.T, r *restartRig) {
			r.lists(r.info(t))
			if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{topic}); err != nil {
				t.Fatalf("store the topic: %v", err)
			}
			if err := writes(t, r); err != nil {
				t.Fatalf("the filter write that sets the topic: %v", err)
			}
			if filter := r.info(t).Config.FilterSubjects; !slices.Contains(filter, topic) {
				t.Fatalf("the plant did not take: the consumer filters %q", filter)
			}
		}},
	} {
		for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
			if row.only != "" && row.only != mode {
				continue
			}
			t.Run(fmt.Sprintf("names %s, %s", mode, row.name), func(t *testing.T) {
				t.Parallel()
				r := newRestartRig(t, mode)
				row.play(t, r)
				listed := *r.run.listed
				if listed.NumAckPending != 0 || listed.NumWaiting != 0 || !listed.Created.Equal(r.info(t).Created) {
					t.Fatalf("the plant did not take: the gain listed a consumer created at %s with %d unconfirmed messages and %d requests", listed.Created, listed.NumAckPending, listed.NumWaiting)
				}
				held := r.leavesMessage(t)
				start := r.restart(t)
				if start.pull == nil || !start.start.CreatedAt.Equal(listed.Created) {
					t.Fatalf("the start = %+v, want a pull on the consumer created at %s", start, listed.Created)
				}
				_, want := storeAs(t, r.relayRig, landedCreateSession, "later-")
				if row.again {
					want = held
				}
				if msg, err := start.pull.Next(testwait.Context(t)); err != nil || msg.StreamSeq != want {
					t.Errorf("the relay is sent message %d, %v; want %d, where the other listener's session works on %d", msg.StreamSeq, err, want, held)
				}
			})
		}
	}
}

func (r *landedCreateRig) remake(t *testing.T, name string) {
	t.Helper()
	if err := r.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the session's consumer: %v", err)
	}
	r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
}

func TestABacklogBehindAConsumerARegistrationMadeIsNoHandOver(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("names %s", mode), func(t *testing.T) {
			t.Parallel()
			r, _ := newLandedCreateRig(t, mode)
			if first := r.restart(t); first.pull == nil {
				t.Fatalf("the relay's first start = %+v, want a pull", first)
			}
			before, _ := r.relayOf(landedCreateSession)
			_, last := storeAs(t, r.relayRig, landedCreateSession, "unsent-")
			r.remake(t, r.info(t).Name)
			if next := r.restart(t); next.pull == nil {
				t.Fatalf("the relay's next start = %+v, want a pull", next)
			}
			after, _ := r.relayOf(landedCreateSession)
			if after.boundary != before.boundary || after.boundary >= last {
				t.Errorf("the relay's boundary is %d after a registration made the consumer, want %d, below the message %d that no relay sent", after.boundary, before.boundary, last)
			}
			wrote := r.requireRestarts(t, "after the relay's next start", map[string]float64{consumerRestartRedeliver: 1, consumerRestartLost: 1}, 2)
			if got := wrote[1]; got["last_seq"] != float64(last) || got["boundary"] != float64(before.boundary) {
				t.Errorf("the record of the registration's consumer says last_seq %v and boundary %v, want %d and %d", got["last_seq"], got["boundary"], last, before.boundary)
			}
		})
	}
}

func (r *restartRig) registersSlowly(t *testing.T, plant func(hold func())) (let func(), landed <-chan struct{}) {
	t.Helper()
	held := clocktest.New(time.Now())
	r.deps.clock, r.deps.consumers.clock = held, held
	start := held.Now()
	reached, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	let = func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	r.deps.consumers.afterLand = func(string) { close(ended) }
	plant(func() { close(reached); <-release })
	r.vanishes(t)
	r.reads(t, byRegistration)
	answered := make(chan int, 1)
	go func() {
		answered <- serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1")).Code
	}()
	testwait.Receive(t, "the registration's create to reach the server", reached)
	held.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	held.Advance(consumerCreateGrace)
	if code := testwait.Receive(t, "the registration to answer before its create does", answered); code != http.StatusOK {
		t.Fatalf("the registration was answered %d", code)
	}
	return let, ended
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

// Between two calls of one registration the session's lock is free, so the relay can look there.
// Control: replay every call's steps in one look, after the last.
func TestARegistrationReplaysNoReadFromBeforeItLetTheLockGo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		mode  consumernames.Mode
		gone  bool
		wants countedRestart
	}{
		{name: "the relay replaces the consumer it read", mode: consumernames.ModeFixed, wants: countedRestart{reason: consumerRestartRedeliver, raises: true}},
		{name: "the relay replaces the consumer it read", mode: consumernames.ModeFresh, wants: countedRestart{reason: consumerRestartRedeliver, raises: true}},
		{name: "the relay takes the consumer it made", mode: consumernames.ModeFresh, gone: true, wants: countedRestart{reason: consumerRestartLost, from: byRegistration}},
	} {
		t.Run(fmt.Sprintf("names %s, %s", row.mode, row.name), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, row.mode)
			body := consumerRegistration(landedCreateSession, "epoch-1", heldAdded)
			if row.gone {
				r.vanishes(t)
				body = consumerRegistration(landedCreateSession, "epoch-1")
			} else {
				r.holdsMessage(t)
			}
			r.reads(t, byRegistration)
			r.read[byStart] = r.read[byRegistration]
			held := r.hold.Hold("$JS.API.CONSUMER.CREATE.")
			answered, taken, restarted := make(chan int, 1), make(chan func(), 1), make(chan landedRestart, 1)
			locks := &r.deps.consumers.locks
			go func() {
				answered <- serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", body).Code
			}()
			testwait.Receive(t, "the registration's write of the consumer to go unanswered", held.Withheld())
			go func() { taken <- locks.lock(landedCreateSession) }()
			awaitLockUsers(t, locks, landedCreateSession, 2)
			go func() {
				start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
				restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
			}()
			awaitLockUsers(t, locks, landedCreateSession, 3)
			r.hold.Cut()
			free := testwait.Receive(t, "the registration to let the lock go", taken)
			r.hold.Restore()
			testwait.Until(t, "the listener's connection to answer again", func() (error, bool) {
				_, _, _, err := r.deps.consumers.consumers.StreamIDAndSequences(testwait.Context(t))
				return err, err == nil
			})
			free()
			restart := testwait.Receive(t, "the relay's restart to end", restarted)
			if (restart.pull == nil) != row.gone || restart.outcome != relayRetry {
				t.Fatalf("the plant did not take: the relay's restart = %+v, want relayRetry, and no pull only where it took the consumer that the registration made", restart)
			}
			if restart.pull != nil {
				r.takes(t, restart.pull)
			}
			if code := testwait.Receive(t, "the registration to answer", answered); code != http.StatusOK {
				t.Fatalf("the registration was answered %d", code)
			}
			r.restarted(t, byStart)
			want := []countedRestart{row.wants}
			readings := r.readings(want)
			r.starts(t)
			r.requireCounted(t, "after the registration and the relay's next start", want, readings)
		})
	}
}
