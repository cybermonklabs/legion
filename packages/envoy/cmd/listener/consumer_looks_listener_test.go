package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

type leftReplacement struct {
	*landedCreateRig
	mode     consumernames.Mode
	replaced *jetstream.ConsumerInfo
	relay    relayView
}

func (r *landedCreateRig) gain(evidence *bindEvidence) {
	r.relays.bindings.mu.Lock()
	r.relays.bindings.latest = evidence
	r.relays.bindings.mu.Unlock()
	r.relays.setOwned(endlessTerm())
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
	return r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil, nil)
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

func (r *landedCreateRig) holdReconnects(t *testing.T) (hold func(runID string)) {
	t.Helper()
	var held atomic.Pointer[string]
	r.relays.beforeReconnectWait = func(sessionID string) {
		runID := held.Load()
		if sessionID != landedCreateSession || runID == nil {
			return
		}
		_ = testwait.InHelper(t.Name(), "the relay loop to end the run whose term ended", func() bool {
			view, ok := r.relayOf(landedCreateSession)
			return !ok || view.owner != *runID
		})
	}
	return func(runID string) { held.Store(&runID) }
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
				hold := r.holdReconnects(t)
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
					hold(old.owner)
					r.relays.clearOwned(nil)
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

func (r *landedCreateRig) lists(listed *jetstream.ConsumerInfo) {
	r.run.listed, r.run.listedAt, r.run.releaseCalls = listed, r.deps.consumers.mark(), r.relays.looks.holdCalls()
}

// While a listener gains the sessions, a call of its own on a listed consumer ends, and then another
// listener's session works on a message. The relay's first start keeps the consumer all the same, so that
// message comes once, and it has the facts of the consumer that is there now, where the call or another
// process made it again. A read of it that fails leaves the start the list's facts, and counts no
// restart. The check after a pause compares with the listed consumer, so it finds another one there.
// Controls: a check that takes the new consumer's creation time finds the same one, a start that reads the
// consumer in a restart of its own finds the message unconfirmed and has it sent again, and one that trusts
// the list names the consumer that is gone.
func TestAStartOnTheGainsListStandsAfterACall(t *testing.T) {
	t.Parallel()
	const (
		none      = "no call ended"
		found     = "a registration found the consumer"
		made      = "a registration made the consumer again"
		foundMade = "a registration found the consumer, and the next made it again"
		foundNone = "a filter write found none, and another process made the consumer again"
		refused   = "is refused"
		unread    = "gets no answer"
	)
	for _, row := range []struct {
		mode               consumernames.Mode
		call, read, counts string
	}{
		{mode: consumernames.ModeFixed, call: none},
		{mode: consumernames.ModeFixed, call: found},
		{mode: consumernames.ModeFixed, call: made, counts: consumerRestartLost},
		{mode: consumernames.ModeFixed, call: foundMade, counts: consumerRestartLost},
		{mode: consumernames.ModeFixed, call: foundNone, counts: metrics.Other},
		{mode: consumernames.ModeFixed, call: made, read: refused, counts: consumerRestartLost},
		{mode: consumernames.ModeFixed, call: made, read: unread, counts: consumerRestartLost},
		{mode: consumernames.ModeFresh, call: none},
		{mode: consumernames.ModeFresh, call: found},
		{mode: consumernames.ModeFresh, call: found, read: refused},
		{mode: consumernames.ModeFresh, call: found, read: unread},
	} {
		name := fmt.Sprintf("names %s, %s", row.mode, row.call)
		if row.read != "" {
			name += ", and the relay's read of it " + row.read
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, row.mode)
			listed := r.info(t)
			if listed.NumAckPending != 0 || listed.NumWaiting != 0 {
				t.Fatalf("the plant did not take: the gain lists a consumer with %d unconfirmed messages and %d requests", listed.NumAckPending, listed.NumWaiting)
			}
			r.lists(listed)
			switch row.call {
			case found, foundMade:
				r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
			case foundNone:
				r.vanishes(t)
				if err := r.deps.consumers.storedFilterWrite(testwait.Context(t), r.deps.registry, r.deps.sessions, landedCreateSession, "the test's write"); err != nil {
					t.Fatalf("the filter write that finds no consumer: %v", err)
				}
				if err := r.createsConsumer(t, listed.Name, listed.Config, listed.AckFloor.Stream+1, listed.Config.FilterSubjects); err != nil {
					t.Fatalf("make the consumer again on another process's behalf: %v", err)
				}
			}
			if row.call == made || row.call == foundMade {
				r.remake(t, listed.Name)
			}
			held := r.leavesMessage(t)
			now := r.info(t)
			if row.counts != "" == now.Created.Equal(listed.Created) || now.Delivered.Stream != held {
				t.Fatalf("the plant did not take: the consumer was made at %s, and the listed one at %s, and it delivered up to %d, want %d", now.Created, listed.Created, now.Delivered.Stream, held)
			}
			var start landedRestart
			switch row.read {
			case "":
				start = r.restart(t)
			case refused:
				start = r.restartWithheld(t, r.stall, "$JS.API.CONSUMER.INFO."+bus.Stream+".", func() []byte { return leaderlessConsumerAnswer })
			case unread:
				start = r.restartWithheld(t, r.stall, "$JS.API.CONSUMER.INFO."+bus.Stream+".", func() []byte {
					r.fake.Set(r.fake.Now().Add(storeRequestWaitOr(relayFactReadMost)))
					return nil
				})
			}
			created, delivered, floor := now.Created, now.Delivered.Stream, now.AckFloor.Stream
			if row.call == none || row.read != "" {
				created, delivered, floor = listed.Created, listed.Delivered.Stream, listed.AckFloor.Stream
			}
			if got := start.start; start.pull == nil || !got.CreatedAt.Equal(created) || got.AckFloor < floor || got.Gap || row.call != found && got.PriorDelivered != delivered || got.GapFloor() != listed.AckFloor.Stream {
				t.Fatalf("the start = %+v, want a pull on the consumer created at %s, past its floor %d, which delivered up to %d, and a loss judged from the listed floor %d", start, created, floor, delivered, listed.AckFloor.Stream)
			}
			if got, lost := start.start.LostDelivered, listed.Delivered.Stream; row.counts != "" && row.read == "" && got != lost {
				t.Errorf("the start says that the listed consumer delivered up to %d, want %d", got, lost)
			}
			if held := r.relays.looks.called; held != nil {
				t.Errorf("the start left the hold on this listener's calls: %v", held)
			}
			_, later := storeAs(t, r.relayRig, landedCreateSession, "later-")
			msg, err := start.pull.Next(testwait.Context(t))
			if err != nil || msg.StreamSeq != later {
				t.Errorf("the relay is sent message %d, %v; want %d, since the other listener's session works on %d", msg.StreamSeq, err, later, held)
			}
			want, check := map[string]float64{}, probeMatches
			if row.counts != "" {
				want[row.counts], check = 1, probeMismatch
			}
			frame := &relayFrame{streamID: r.streamID(t), streamSeq: msg.StreamSeq, subject: msg.Subject, storedAt: msg.StoredAt}
			if _, _, got := r.relays.probeIncarnationMatches(testwait.Context(t), r.run, frame); got != check {
				t.Errorf("the check after a pause answers %d, want %d: the consumer was made again since the list: %t", got, check, row.counts != "")
			}
			if got := r.since(t); !maps.Equal(got, want) {
				t.Errorf("%s counted %v, want %v", consumerRestartsMetric, got, want)
			}
		})
	}
}

func (r *landedCreateRig) remake(t *testing.T, name string) {
	t.Helper()
	if err := deleteStoredConsumer(t, r.admin, name); err != nil {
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
