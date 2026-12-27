//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// slotStep is the step of the run clock every lease run moves by, sampling every replica's cover
// of every slot after each.
const slotStep = 100 * time.Millisecond

// slotSubjects is the subject of every rate slot's key, $KV.envoy_context_records.q.<i>.
var slotSubjects = func() []string {
	subjects := make([]string, catchup.RateSlotCount)
	for i := range subjects {
		subjects[i] = "$KV." + native.ContextRecordsBucket + ".q." + strconv.Itoa(i)
	}
	return subjects
}()

// seenWrite is one write of a rate slot that a replica sent, as its seam saw it: when, on the run
// clock and on the replica's own, the slot, the write's kind (create, take or renewal) and what it
// came to, "" until its answer.
type seenWrite struct {
	run, own      time.Duration
	slot          int
	kind, outcome string
	fault         catchup.SlotFault
}

// seenRead is one leader read of a slot in a replica's take round, as its seam saw it.
type seenRead struct {
	run, own time.Duration
	slot     int
	revision uint64
}

// slotSeam is one replica's seam of its rate slots: its clock, the faults the test sets on its
// writes, reads and pings, and every write and read it saw.
type slotSeam struct {
	clock *catchuptest.RateClock

	mu sync.Mutex
	// unsent lists the kinds of write the seam loses unsent, "*" for every kind.
	unsent map[string]bool
	// answerLostNext answers the next renewal of each slot lost once it lands, and loses every
	// later renewal unsent.
	answerLostNext bool
	answerLost     map[int]bool
	// reading answers the replica's take-round reads of a slot in place of the leader.
	reading map[int]func(revision uint64, holder string, ok bool) (uint64, string, bool)
	// onRead is called once, at the replica's first take-round read after it is set.
	onRead func()
	// onlySelf drops every ping answer but the replica's own.
	onlySelf bool
	// createDrops lists the slots whose next create is sent with no expectation.
	createDrops map[int]bool
	// target replaces the share of each rank.
	target func(n, rank int) int
	// writing, where set, is called before each write of a slot, outside the seam's lock, so a
	// test holds the replica's turn there.
	writing func(slot int, kind string)
	writes  []seenWrite
	reads   []seenRead
	// pending is the index in writes of each slot's write in flight.
	pending map[int]int
	acked   [catchup.RateSlotCount][]time.Duration
	self    func() string
}

func newSlotSeam(clock *catchuptest.RateClock) *slotSeam {
	return &slotSeam{clock: clock, unsent: map[string]bool{}, answerLost: map[int]bool{}, reading: map[int]func(uint64, string, bool) (uint64, string, bool){}, createDrops: map[int]bool{}, pending: map[int]int{}}
}

// hooks are the replica's slot hooks through s.
func (s *slotSeam) hooks() catchup.SlotHooks {
	return catchup.SlotHooks{
		Clock: s.clock,
		Create: func(slot int) bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			drop := s.createDrops[slot]
			delete(s.createDrops, slot)
			return drop
		},
		Writing: func(slot int, kind string) catchup.SlotFault {
			s.mu.Lock()
			writing := s.writing
			s.mu.Unlock()
			if writing != nil {
				writing(slot, kind)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			fault := catchup.SlotSent
			switch {
			case s.unsent["*"] || s.unsent[kind]:
				fault = catchup.SlotUnsent
			case kind == "renewal" && s.answerLostNext && !s.answerLost[slot]:
				s.answerLost[slot] = true
				fault = catchup.SlotAnswerLost
			case kind == "renewal" && s.answerLost[slot]:
				fault = catchup.SlotUnsent
			}
			s.pending[slot] = len(s.writes)
			s.writes = append(s.writes, seenWrite{run: s.clock.Run().Now(), own: s.clock.Now(), slot: slot, kind: kind, fault: fault})
			return fault
		},
		Written: func(slot int, kind, outcome string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if i, ok := s.pending[slot]; ok {
				s.writes[i].outcome = outcome
				delete(s.pending, slot)
				if w := s.writes[i]; outcome == "acknowledged" && w.kind != "create" {
					at, _ := slices.BinarySearch(s.acked[slot], w.own)
					s.acked[slot] = slices.Insert(s.acked[slot], at, w.own)
				}
			}
		},
		Reading: func(slot int, revision uint64, holder string, ok bool) (uint64, string, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if answer := s.reading[slot]; answer != nil {
				revision, holder, ok = answer(revision, holder, ok)
			}
			s.reads = append(s.reads, seenRead{run: s.clock.Run().Now(), own: s.clock.Now(), slot: slot, revision: revision})
			if s.onRead != nil {
				onRead := s.onRead
				s.onRead = nil
				onRead()
			}
			return revision, holder, ok
		},
		PingAnswers: func(ids []string) []string {
			s.mu.Lock()
			onlySelf := s.onlySelf
			s.mu.Unlock()
			if !onlySelf || s.self == nil {
				return ids
			}
			self := s.self()
			return slices.DeleteFunc(ids, func(id string) bool { return id != self })
		},
		Target: func(n, rank int) (int, bool) {
			s.mu.Lock()
			target := s.target
			s.mu.Unlock()
			if target == nil {
				return 0, false
			}
			return target(n, rank), true
		},
	}
}

// set runs change under s's lock.
func (s *slotSeam) set(change func(s *slotSeam)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// seenWrites is every write s saw so far that matches.
func (s *slotSeam) seenWrites(match func(seenWrite) bool) []seenWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []seenWrite
	for _, w := range s.writes {
		if match(w) {
			out = append(out, w)
		}
	}
	return out
}

// seenReads is every take-round read s saw so far that matches.
func (s *slotSeam) seenReads(match func(seenRead) bool) []seenRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []seenRead
	for _, r := range s.reads {
		if match(r) {
			out = append(out, r)
		}
	}
	return out
}

// lastAcknowledged is the replica's own time at which it sent the last write of slot whose
// acknowledgement it was told of, at or before own, and false for none.
func (s *slotSeam) lastAcknowledged(slot int, own time.Duration) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acked := s.acked[slot]
	i, found := slices.BinarySearch(acked, own)
	if found {
		return own, true
	}
	if i == 0 {
		return 0, false
	}
	return acked[i-1], true
}

// slotReplica is a replica of a lease run: its seam and its log.
type slotReplica struct {
	*replica
	seam *slotSeam
	logs *logtest.Buffer
	// stopped is set once the test stopped it.
	stopped bool
	// covered is the slots it covered at the last sample, and first and last the run time it
	// first and last covered each slot, -1 for never.
	covered     [catchup.RateSlotCount]bool
	first, last [catchup.RateSlotCount]time.Duration
}

// covering is the slots p covered at the last sample.
func (p *slotReplica) covering() []int {
	var slots []int
	for i, c := range p.covered {
		if c {
			slots = append(slots, i)
		}
	}
	return slots
}

// instance is the NATS Services instance id p's slot values name.
func (p *slotReplica) instance() string { return catchup.SlotInstanceForTest(p.service) }

// leaseRig is a rig whose replicas run their rate slots on rate clocks of one run, which the test
// steps by slotStep, sampling every replica's cover of every slot after each step.
type leaseRig struct {
	*rig
	t        *testing.T
	run      *catchuptest.RunClock
	replicas []*slotReplica
	// check, where set, is asked after each sample, and fails the test with what it answers.
	checks []func() string
	// admission, where set, offers reads to every running replica at each sample and checks each
	// token they take (leaseAdmissions).
	admission *leaseAdmissions
}

func newLeaseRig(t *testing.T) *leaseRig {
	t.Helper()
	return &leaseRig{rig: newRig(t, startCallers), t: t, run: catchuptest.NewRunClock()}
}

// start starts a replica named name on member index mod 3 with a slot clock at rate, configure
// given its seam and config before it starts, and returns once it serves.
func (l *leaseRig) start(name string, rate float64, configure func(*slotSeam, *replicaConfig)) *slotReplica {
	l.t.Helper()
	seam := newSlotSeam(l.run.Clock(rate))
	logs := &logtest.Buffer{}
	config := replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))}
	if configure != nil {
		configure(seam, &config)
	}
	config.slots = seam.hooks()
	if l.admission != nil {
		l.admission.hook(l.t, name, seam, &config)
	}
	p := &slotReplica{replica: l.rig.start(name, len(l.replicas)%3, config), seam: seam, logs: logs}
	seam.self = p.instance
	for i := range p.first {
		p.first[i], p.last[i] = -1, -1
	}
	l.replicas = append(l.replicas, p)
	return p
}

// stop stops p and takes its clock out of the run's settling.
func (l *leaseRig) stop(p *slotReplica) {
	l.t.Helper()
	if err := p.service.Stop(testwait.Context(l.t)); err != nil {
		l.t.Fatalf("stop the replica %s: %v", p.name, err)
	}
	p.seam.clock.Leave()
	p.stopped = true
}

// step moves the run n steps, sampling after each: two replicas that cover one slot at one step
// fail the test, and so does each check.
func (l *leaseRig) step(n int) {
	l.t.Helper()
	for range n {
		l.run.Step(l.t, slotStep)
		l.sample()
	}
}

// sample reads every running replica's cover of every slot now.
func (l *leaseRig) sample() {
	l.t.Helper()
	now := l.run.Now()
	var holders [catchup.RateSlotCount][]string
	for _, p := range l.replicas {
		for i := range catchup.RateSlotCount {
			covers := !p.stopped && catchup.SlotCoverForTest(p.service, i)
			p.covered[i] = covers
			if !covers {
				continue
			}
			holders[i] = append(holders[i], p.name)
			if p.first[i] < 0 {
				p.first[i] = now
			}
			p.last[i] = now
			own := p.seam.clock.At(now)
			if sent, ok := p.seam.lastAcknowledged(i, own); !ok || own-sent >= catchup.SlotCutoff {
				l.t.Fatalf("at run %s, replica %s covers slot %d at %s on its clock, %s after the last write of it whose acknowledgement it had (%t), at or past the %s cutoff", now, p.name, i, own, own-sent, ok, catchup.SlotCutoff)
			}
		}
	}
	for i, names := range holders {
		if len(names) > 1 {
			l.t.Fatalf("at run %s, slot %d is covered by %v at once", now, i, names)
		}
	}
	for _, check := range l.checks {
		if failed := check(); failed != "" {
			l.t.Fatalf("at run %s: %s", now, failed)
		}
	}
	if l.admission != nil {
		l.admission.offer(l)
	}
}

// until steps the run until holds reports true at a sample, and fails the test, naming what, once
// the run has passed bound from now with it false.
func (l *leaseRig) until(what string, bound time.Duration, holds func() bool) {
	l.t.Helper()
	end := l.run.Now() + bound
	for !holds() {
		if l.run.Now() >= end {
			l.t.Fatalf("at run %s, after %s of the run: no %s\n%s", l.run.Now(), bound, what, l.state())
		}
		l.step(1)
	}
}

// stepTo steps the run until it reaches at.
func (l *leaseRig) stepTo(at time.Duration) {
	l.t.Helper()
	for l.run.Now()+slotStep <= at {
		l.step(1)
	}
}

// state is each replica's covered slots, for a failure's text.
func (l *leaseRig) state() string {
	var b strings.Builder
	for _, p := range l.replicas {
		fmt.Fprintf(&b, "replica %s (instance %s, target %d, stopped %t) covers %v\n", p.name, p.instance(), catchup.SlotTargetForTest(p.service), p.stopped, p.covering())
	}
	return b.String()
}

// settled reports whether every running replica covers want(p) slots and every slot is covered.
func (l *leaseRig) settled(want func(p *slotReplica) bool) bool {
	covered := 0
	for _, p := range l.replicas {
		if p.stopped {
			continue
		}
		if !want(p) {
			return false
		}
		covered += len(p.covering())
	}
	return covered == catchup.RateSlotCount
}

// end checks that every slot key carries no Nats-TTL and is no delete marker, as each run checks at
// its end.
func (l *leaseRig) end() {
	l.t.Helper()
	slotKeysCarryNoTTLAndNoDelete(l.t, l.rig)
}

// slotKeysCarryNoTTLAndNoDelete fails t unless the last message of each slot key that holds one is
// a value with no Nats-TTL.
func slotKeysCarryNoTTLAndNoDelete(t *testing.T, r *rig) {
	t.Helper()
	for _, subject := range slotSubjects {
		msg, err := catchup.LastBySubject(testwait.Context(t), r.js, catchuptest.ContextRecordsStream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", subject, err)
		}
		if ttl := msg.Header.Get("Nats-TTL"); ttl != "" {
			t.Errorf("%s at %d carries Nats-TTL %s, want none", subject, msg.Sequence, ttl)
		}
		if op := msg.Header.Get("KV-Operation"); op != "" {
			t.Errorf("%s at %d is a %s marker, want a value", subject, msg.Sequence, op)
		}
	}
}

// slotValue is the instance id slot's key names now and its revision, "" and 0 for a key never
// written.
func (l *leaseRig) slotValue(slot int) (string, uint64) {
	l.t.Helper()
	msg, err := catchup.LastBySubject(testwait.Context(l.t), l.js, catchuptest.ContextRecordsStream, slotSubjects[slot])
	if errors.Is(err, bus.ErrNoMessage) {
		return "", 0
	}
	if err != nil {
		l.t.Fatalf("read %s: %v", slotSubjects[slot], err)
	}
	return string(msg.Data), msg.Sequence
}

// onlySelf has a replica's seam drop every ping answer but its own.
func onlySelf(s *slotSeam, _ *replicaConfig) { s.onlySelf = true }

const rolloutPingWait = 200 * time.Millisecond

func rolloutPings(_ *slotSeam, config *replicaConfig) {
	config.configure = func(c *catchup.Config) { catchup.SetSlotPingWait(c, rolloutPingWait) }
}

func (l *leaseRig) requirePingWaitFits(wait time.Duration) {
	l.t.Helper()
	for _, d := range []time.Duration{catchup.SlotRenewal, catchup.SlotCutoff, catchup.SlotTakeWait, catchup.SlotPingEvery} {
		if wait >= d {
			l.t.Fatalf("the slot ping's window %s is not below the slot duration %s", wait, d)
		}
	}
	running := 0
	for _, p := range l.replicas {
		if !p.stopped {
			running++
		}
	}
	inbox := l.operator.NewInbox()
	sub, err := l.operator.SubscribeSync(inbox)
	if err != nil {
		l.t.Fatalf("subscribe to the ping's answers: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := l.operator.FlushWithContext(testwait.Context(l.t)); err != nil {
		l.t.Fatalf("flush the ping's subscription: %v", err)
	}
	sent := time.Now()
	if err := l.operator.PublishRequest("$SRV.PING."+catchup.ServiceName, inbox, nil); err != nil {
		l.t.Fatalf("ping %s: %v", catchup.ServiceName, err)
	}
	for answered := range running {
		if _, err := sub.NextMsgWithContext(testwait.Context(l.t)); err != nil {
			l.t.Fatalf("%d of %d replicas answered the ping: %v", answered, running, err)
		}
	}
	took := time.Since(sent)
	l.t.Logf("at run %s, %d replicas answered the ping in %s", l.run.Now(), running, took)
	if wait < 10*took {
		l.t.Fatalf("the slot ping's window %s is below 10 times the ping's round trip of %s", wait, took)
	}
}

// leaseRun is one run of R3's lease, on replicas of a leaseRig that the run starts and drives,
// with its own assertions beside the cover check every sample makes.
type leaseRun struct {
	name  string
	drive func(t *testing.T, l *leaseRig)
}

// leaseRuns are the lease's runs, each the body of the test named after it.
var leaseRuns = []leaseRun{
	{"live holder", func(t *testing.T, l *leaseRig) { cutoffRun(t, l, 1, 1) }},
	{"slow holder and fast taker", func(t *testing.T, l *leaseRig) { cutoffRun(t, l, 1-catchup.SlotDrift, 1+catchup.SlotDrift) }},
	{"lost acknowledgement", lostAcknowledgementRun},
	{"deposed leader", deposedLeaderRun},
	{"second create before the first creator covers", func(t *testing.T, l *leaseRig) { twoCreatesRun(t, l, false) }},
	{"second create after the first creator covers", func(t *testing.T, l *leaseRig) { twoCreatesRun(t, l, true) }},
	{"restore", restoreRun},
	{"token renewal", tokenRenewalRun},
	{"every ping reply dropped", droppedPingsRun},
	{"fourth replica", fourthReplicaRun},
}

// runLease runs the lease runs named, each as a subtest of a rig of its own.
func runLease(t *testing.T, names ...string) {
	for _, name := range names {
		i := slices.IndexFunc(leaseRuns, func(run leaseRun) bool { return run.name == name })
		if i < 0 {
			t.Fatalf("no lease run is named %q", name)
		}
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			l := newLeaseRig(t)
			leaseRuns[i].drive(t, l)
			l.end()
		})
	}
}

// holdAll starts a replica named name at rate that counts only itself, and steps until it covers
// all 72 slots.
func (l *leaseRig) holdAll(name string, rate float64) *slotReplica {
	l.t.Helper()
	p := l.start(name, rate, onlySelf)
	l.until(name+" covering all 72 slots", 2*time.Minute, func() bool { return len(p.covering()) == catchup.RateSlotCount })
	return p
}

// cutoffRun is the live-holder run at the holder's and the taker's rates: a holder that covers
// every slot and keeps serving, whose every write from the taker's first read on is lost unsent,
// and a taker that counts only itself, started so that its first take-round read comes one step
// after the holder's last acknowledged renewal. The holder covers nothing past 15 seconds on its
// clock from its last acknowledged write, which every sample checks, and the taker covers each slot
// only after its 20-second wait from its first read, and covers all 72.
func cutoffRun(t *testing.T, l *leaseRig, holderRate, takerRate float64) {
	holder := l.holdAll("holder", holderRate)
	// The holder renews every slot at one turn every renewal period, on a tick of its own; a wake due
	// at a span on a replica's clock comes at the first step of the run at or past it. So the holder
	// renews next at the first step past one renewal period from its last tick, and a taker started
	// at a step makes its first turn, and its first take-round read, at the first step past one
	// renewal period on its clock: one step after the holder's renewal.
	tick := holder.renewalTick(l)
	nextRenewal := tick + ceilStep(time.Duration(float64(catchup.SlotRenewal)/holderRate))
	start := nextRenewal + slotStep - ceilStep(time.Duration(float64(catchup.SlotRenewal)/takerRate))
	l.stepTo(start)
	taker := l.start("taker", takerRate, func(s *slotSeam, _ *replicaConfig) {
		s.onlySelf = true
		s.onRead = func() { holder.seam.set(func(h *slotSeam) { h.unsent["*"] = true }) }
	})
	l.until("taker covering all 72 slots", 2*time.Minute, func() bool { return len(taker.covering()) == catchup.RateSlotCount })
	reads := taker.seam.seenReads(func(seenRead) bool { return true })
	acked := holder.seam.seenWrites(func(w seenWrite) bool { return w.outcome == "acknowledged" })
	lastAcked := acked[len(acked)-1]
	if gap := reads[0].run - lastAcked.run; gap < 0 || gap > slotStep {
		t.Fatalf("the taker, started at run %s after the holder's renewal tick at %s, made its first read at run %s, %s after the holder's last acknowledged write at %s, want within one step after it", start, tick, reads[0].run, gap, lastAcked.run)
	}
	for i := range catchup.RateSlotCount {
		if own := taker.seam.clock.At(taker.first[i]); own < reads[0].own+catchup.SlotTakeWait {
			t.Errorf("the taker first covered slot %d at %s on its clock, before %s after its first read at %s", i, own, catchup.SlotTakeWait, reads[0].own)
		}
		if holder.last[i] >= 0 {
			if own := holder.seam.clock.At(holder.last[i]); own >= lastAcked.own+catchup.SlotCutoff {
				t.Errorf("the holder last covered slot %d at %s on its clock, %s past its last acknowledged write at %s", i, own, own-lastAcked.own, lastAcked.own)
			}
		}
	}
	if covering := holder.covering(); len(covering) > 0 {
		t.Errorf("the holder still covers %v once the taker covers every slot", covering)
	}
}

// renewalTick steps the run until p renews every slot it covers in one turn, and answers that
// turn's run time.
func (p *slotReplica) renewalTick(l *leaseRig) time.Duration {
	l.t.Helper()
	seen := len(p.seam.seenWrites(func(seenWrite) bool { return true }))
	var tick time.Duration
	l.until(p.name+" renewing every slot it covers in one turn", time.Minute, func() bool {
		at := map[time.Duration]int{}
		for _, w := range p.seam.seenWrites(func(seenWrite) bool { return true })[seen:] {
			if w.kind == "renewal" && w.outcome == "acknowledged" {
				at[w.run]++
			}
		}
		for run, n := range at {
			if n == len(p.covering()) && n > 0 {
				tick = run
				return true
			}
		}
		return false
	})
	return tick
}

// ceilStep is d rounded up to a whole number of slotSteps.
func ceilStep(d time.Duration) time.Duration { return (d + slotStep - 1) / slotStep * slotStep }

// lostAcknowledgementRun: a holder covering every slot renews at 0, acknowledged; its renewal at 5
// seconds lands while the seam drops its acknowledgement, and every later renewal is lost unsent.
// It covers nothing past 15 seconds on its clock from its renewal at 0.
func lostAcknowledgementRun(t *testing.T, l *leaseRig) {
	holder := l.holdAll("holder", 1)
	holder.seam.set(func(s *slotSeam) { s.answerLostNext = true })
	l.until("holder dropping its last covered slot", time.Minute, func() bool { return len(holder.covering()) == 0 })
	for i := range catchup.RateSlotCount {
		lost := holder.seam.seenWrites(func(w seenWrite) bool { return w.slot == i && w.fault == catchup.SlotAnswerLost })
		if len(lost) != 1 {
			t.Fatalf("slot %d had %d renewals whose answer the seam lost, want one", i, len(lost))
		}
		if value, revision := l.slotValue(i); value != holder.instance() || revision == 0 {
			t.Fatalf("slot %d holds %q at %d after the renewal whose answer was lost, want the holder's value that renewal stored", i, value, revision)
		}
		zero, ok := holder.seam.lastAcknowledged(i, lost[0].own-1)
		if !ok {
			t.Fatalf("slot %d had no acknowledged renewal before the one whose answer was lost", i)
		}
		if own := holder.seam.clock.At(holder.last[i]); own >= zero+catchup.SlotCutoff {
			t.Errorf("the holder covered slot %d until %s on its clock, at or past %s after its renewal at %s; the renewal at %s whose answer was lost counts for nothing", i, own, catchup.SlotCutoff, zero, lost[0].own)
		}
	}
}

// deposedLeaderRun: a holder covers every slot; a taker that counts only itself reads slot 0, in
// both reads of its take round, at the revision the holder's slot 0 held before its next renewal,
// as a deposed leader answers. The taker's write of slot 0, conditional on that revision, is
// refused, the taker never covers slot 0, and the holder keeps covering it.
func deposedLeaderRun(t *testing.T, l *leaseRig) {
	holder := l.holdAll("holder", 1)
	value, stale := l.slotValue(0)
	l.until("holder renewing slot 0 past the revision read", time.Minute, func() bool {
		_, revision := l.slotValue(0)
		return revision != stale
	})
	taker := l.start("taker", 1, func(s *slotSeam, _ *replicaConfig) {
		s.onlySelf = true
		s.reading[0] = func(uint64, string, bool) (uint64, string, bool) { return stale, value, true }
	})
	l.until("taker's write of slot 0 being answered", time.Minute, func() bool {
		return len(taker.seam.seenWrites(func(w seenWrite) bool { return w.slot == 0 && w.outcome != "" })) > 0
	})
	l.step(int(catchup.SlotCutoff / slotStep))
	writes := taker.seam.seenWrites(func(w seenWrite) bool { return w.slot == 0 })
	if writes[0].kind != "take" || writes[0].outcome != "refused" {
		t.Errorf("the taker's first write of slot 0 was a %s that came to %q, want a take refused", writes[0].kind, writes[0].outcome)
	}
	if taker.first[0] >= 0 {
		t.Errorf("the taker covered slot 0 from run %s, over its holder's renewals", taker.first[0])
	}
	if !holder.covered[0] {
		t.Errorf("the holder no longer covers slot 0")
	}
}

// twoCreatesRun: two replicas that count only themselves create never-written slot 5, the second
// creator reading it never written and its create sent as one PutKey with no expectation, as the
// server's fail-open check on a store error lets it land; once before the first creator's renewal,
// which is refused so that it never covers the slot, and once after the first creator covers it,
// where the first stops before the second's renewal 20 seconds after its create, the second's first
// cover.
func twoCreatesRun(t *testing.T, l *leaseRig, afterCover bool) {
	const slot = 5
	// Each creator makes its first turn one renewal period after its start, and creates at the end
	// of that turn's take round, 20 seconds later; the first creator renews 20 seconds after its
	// create. The second starts 10 seconds after the first, so it creates between the first's
	// create and renewal, or 22.5 seconds after it, so it creates once the first covers the slot.
	started := l.run.Now()
	first := l.start("first", 1, onlySelf)
	offset := 10 * time.Second
	if afterCover {
		offset = 45 * time.Second / 2
	}
	l.stepTo(started + offset)
	second := l.start("second", 1, func(s *slotSeam, _ *replicaConfig) {
		s.onlySelf = true
		s.reading[slot] = func(uint64, string, bool) (uint64, string, bool) { return 0, "", true }
		s.createDrops[slot] = true
	})
	l.until("second creator covering slot 5", 2*time.Minute, func() bool { return second.covered[slot] })
	created := first.seam.seenWrites(func(w seenWrite) bool { return w.slot == slot && w.kind == "create" })
	creates := second.seam.seenWrites(func(w seenWrite) bool { return w.slot == slot && w.kind == "create" })
	if len(created) != 1 || created[0].outcome != "acknowledged" || len(creates) != 1 || creates[0].outcome != "acknowledged" {
		t.Fatalf("the creates of slot 5 were the first's %+v and the second's %+v, want one acknowledged each", created, creates)
	}
	renewal := created[0].run + catchup.SlotTakeWait
	switch {
	case !afterCover && (creates[0].run <= created[0].run || creates[0].run >= renewal):
		t.Fatalf("the second create came at run %s, not between the first's create at %s and its renewal due at %s", creates[0].run, created[0].run, renewal)
	case afterCover && (first.first[slot] < 0 || first.first[slot] > creates[0].run):
		t.Fatalf("the second create came at run %s, before the first creator covered slot 5 (from %s)", creates[0].run, first.first[slot])
	}
	if !afterCover && first.first[slot] >= 0 {
		t.Errorf("the first creator covered slot 5 from run %s although a second create landed before its renewal due at %s", first.first[slot], renewal)
	}
	if afterCover && first.last[slot] >= second.first[slot] {
		t.Errorf("the first creator covered slot 5 until run %s, not before the second creator's first cover at %s", first.last[slot], second.first[slot])
	}
	if second.first[slot] < creates[0].run+catchup.SlotTakeWait {
		t.Errorf("the second creator first covered slot 5 at run %s, before %s after its create at %s", second.first[slot], catchup.SlotTakeWait, creates[0].run)
	}
}

func restoreRun(t *testing.T, l *leaseRig) {
	holder := l.holdAll("holder", 1)
	_, revision := l.slotValue(0)
	before := catchup.PinnedClientForTest(holder.service)
	sendingBefore := catchup.SendingClientForTest(holder.service)
	restoreBucketBelow(t, l.rig, revision, func() {
		if ack, err := l.js.Publish(testnats.Context(t), slotSubjects[0], []byte("taker-instance")); err != nil || ack.Sequence != revision {
			t.Fatalf("store the taker's value of slot 0: %+v, %v, want it at %d", ack, err, revision)
		}
	})
	testwait.Until(t, "the holder's next pinned connection", func() (bool, bool) {
		now := catchup.PinnedClientForTest(holder.service)
		return now != nil && now != before && now.Connected(), now != nil && now != before && now.Connected()
	})
	testwait.Until(t, "the restored holder to serve before its slot clock advances", func() (string, bool) {
		sending := catchup.SendingClientForTest(holder.service)
		recovered := sending != nil && sending != sendingBefore && sending.Connected()
		return holder.logs.String(), recovered && holder.service.Health().Status == listenerwire.HealthHealthy && catchup.ServingForTest(holder.service)
	})
	// The run stood still across the restore, so what the seam saw before it is told apart by its
	// place in the seam's record, not by its run time.
	all := func(seenWrite) bool { return true }
	writesBefore := len(holder.seam.seenWrites(all))
	readsBefore := len(holder.seam.seenReads(func(seenRead) bool { return true }))
	l.checks = append(l.checks, func() string {
		reads := holder.seam.seenReads(func(seenRead) bool { return true })[readsBefore:]
		var acked []seenWrite
		for _, w := range holder.seam.seenWrites(all)[writesBefore:] {
			if w.outcome == "acknowledged" {
				acked = append(acked, w)
			}
		}
		for _, w := range acked {
			if len(reads) == 0 || w.own < reads[0].own+catchup.SlotTakeWait {
				return fmt.Sprintf("on its new pinned connection the holder's %s of slot %d, sent at %s on its clock, was acknowledged before %s after its first take-round read there (%d reads)", w.kind, w.slot, w.own, catchup.SlotTakeWait, len(reads))
			}
		}
		if len(reads) == 0 {
			return ""
		}
		for i, covers := range holder.covered {
			if covers && !slices.ContainsFunc(acked, func(w seenWrite) bool { return w.slot == i }) {
				return fmt.Sprintf("after its first take-round read on its new pinned connection, the holder covers slot %d, which it has taken nothing of since", i)
			}
		}
		return ""
	})
	// covered counts the slots held before the restore until a sample after the holder dropped them,
	// so only a slot whose write was acknowledged since the restore shows the holder took it again.
	l.until("holder covering a slot it took after the restore", 2*time.Minute, func() bool {
		return slices.ContainsFunc(holder.seam.seenWrites(all)[writesBefore:], func(w seenWrite) bool {
			return w.outcome == "acknowledged" && holder.covered[w.slot]
		})
	})
	l.step(int(catchup.SlotRenewal / slotStep))
	for _, i := range holder.covering() {
		if value, _ := l.slotValue(i); value != holder.instance() {
			t.Errorf("after the restore the holder covers slot %d, whose value names %q", i, value)
		}
	}
}

// restoreBucketBelow restores envoy_context_records under a writer hold: every proxy of the rig's
// replicas is cut, the bucket's stream is made again under a new identity from the messages it
// holds below revision, each at its own sequence, put stores what lands next, and every proxy is
// restored.
func restoreBucketBelow(t *testing.T, r *rig, revision uint64, put func()) {
	t.Helper()
	ctx := testnats.Context(t)
	proxies := r.proxies()
	for _, proxy := range proxies {
		proxy.Cut()
	}
	var below []*jetstream.RawStreamMsg
	for from := uint64(1); from < revision; {
		msg, err := catchup.NextBySubject(ctx, r.js, catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".>", from)
		if errors.Is(err, bus.ErrNoMessage) || (err == nil && msg.Sequence >= revision) {
			break
		}
		if err != nil {
			t.Fatalf("restore: read the bucket from %d: %v", from, err)
		}
		below = append(below, msg)
		from = msg.Sequence + 1
	}
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	notifications := r.streamInfo(bus.Stream).Config
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(ctx, notifications); err != nil {
		t.Fatalf("restore: take the source off %s: %v", bus.Stream, err)
	}
	if err := r.js.DeleteStream(ctx, catchuptest.ContextRecordsStream); err != nil {
		t.Fatalf("restore: delete %s: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitMetaApplied(t)
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "restored-" + newRequestID()}
	stream, err := r.js.CreateStream(ctx, config)
	if err != nil {
		t.Fatalf("restore: make %s again: %v", catchuptest.ContextRecordsStream, err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	next := uint64(1)
	for _, msg := range below {
		for ; next < msg.Sequence; next++ {
			storeBelowHead(t, r, &natsgo.Msg{Subject: holdFiller}, next)
		}
		header := natsgo.Header{}
		for name, values := range msg.Header {
			if !strings.HasPrefix(name, "Nats-Expected") && name != jetstream.MsgIDHeader {
				header[name] = values
			}
		}
		storeBelowHead(t, r, &natsgo.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}, next)
		next++
	}
	for ; next < revision; next++ {
		storeBelowHead(t, r, &natsgo.Msg{Subject: holdFiller}, next)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject(holdFiller)); err != nil {
		t.Fatalf("restore: purge %s: %v", holdFiller, err)
	}
	put()
	for _, proxy := range proxies {
		proxy.Restore()
	}
}

// tokenRenewalRun: a holder covers every slot; its pinned connection ends, as its token's renewal
// ends it, while the bucket's identity stays, and the replica dials the next. It covers every slot
// at every sample throughout, and renews each on the next connection.
func tokenRenewalRun(t *testing.T, l *leaseRig) {
	holder := l.holdAll("holder", 1)
	l.checks = append(l.checks, func() string {
		if n := len(holder.covering()); n != catchup.RateSlotCount {
			return fmt.Sprintf("while its pinned connection ends and the next is dialled, the holder covers %d slots, want all %d", n, catchup.RateSlotCount)
		}
		return ""
	})
	before := catchup.PinnedClientForTest(holder.service)
	holder.pinned.Cut()
	testwait.Until(t, "the holder to drop its ended pinned connection", func() (bool, bool) {
		return catchup.PinnedClientForTest(holder.service) == nil, catchup.PinnedClientForTest(holder.service) == nil
	})
	l.step(int(catchup.SlotRenewal / slotStep))
	holder.pinned.Restore()
	testwait.Until(t, "the holder's next pinned connection", func() (bool, bool) {
		now := catchup.PinnedClientForTest(holder.service)
		return now != nil && now != before && now.Connected(), now != nil && now != before && now.Connected()
	})
	dialled := l.run.Now()
	l.until("holder's renewal of every slot on its next pinned connection", time.Minute, func() bool {
		return len(holder.seam.seenWrites(func(w seenWrite) bool {
			return w.kind == "renewal" && w.outcome == "acknowledged" && w.run >= dialled
		})) >= catchup.RateSlotCount
	})
}

// droppedPingsRun: with every NATS Services reply between three replicas dropped, each counts only
// itself, takes 72 as its share and takes every free slot it reads, and no slot is covered by two.
func droppedPingsRun(t *testing.T, l *leaseRig) {
	var replicas []*slotReplica
	for _, name := range []string{"a", "b", "c"} {
		replicas = append(replicas, l.start(name, 1, onlySelf))
	}
	l.until("every replica holding a target and the slots all covered", 2*time.Minute, func() bool {
		for _, p := range replicas {
			if catchup.SlotTargetForTest(p.service) == 0 {
				return false
			}
		}
		return l.settled(func(*slotReplica) bool { return true })
	})
	for _, p := range replicas {
		if target := catchup.SlotTargetForTest(p.service); target != catchup.RateSlotCount {
			t.Errorf("replica %s counts a share of %d, want all %d", p.name, target, catchup.RateSlotCount)
		}
	}
}

// fourthReplicaRun: three replicas settle at 24 slots each; a fourth started beside them, as a
// controller's lag leaves one, covers only slots whose value names it, and the four settle at 18.
func fourthReplicaRun(t *testing.T, l *leaseRig) {
	for _, name := range []string{"a", "b", "c"} {
		l.start(name, 1, nil)
	}
	l.until("three replicas settled at 24 slots each", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 24 })
	})
	fourth := l.start("d", 1, nil)
	l.checks = append(l.checks, func() string {
		for _, i := range fourth.covering() {
			if value, _ := l.slotValue(i); value != fourth.instance() {
				return fmt.Sprintf("the fourth replica covers slot %d, whose value names %q", i, value)
			}
		}
		return ""
	})
	l.until("four replicas settled at 18 slots each", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 18 })
	})
}

func TestAHolderWhoseRenewalsGoUnansweredStopsCoveringAtItsCutoff(t *testing.T) {
	runLease(t, "live holder")
}

func TestASlowHolderAndAFastTakerNeverCoverTogether(t *testing.T) {
	runLease(t, "slow holder and fast taker")
}

func TestALostAcknowledgementRenewalCountsFromTheOneBefore(t *testing.T) {
	runLease(t, "lost acknowledgement")
}

func TestADeposedLeadersStaleRevisionRefusesTheTake(t *testing.T) {
	runLease(t, "deposed leader")
}

func TestTwoCreatesOfOneSlotNeverCoverTogether(t *testing.T) {
	runLease(t, "second create before the first creator covers", "second create after the first creator covers")
}

func TestARestoreOfTheBucketDropsEverySlotBeforeTheNextRenewal(t *testing.T) {
	runLease(t, "restore")
}

func TestATokenRenewalReconnectKeepsSlots(t *testing.T) {
	runLease(t, "token renewal")
}

func TestWithEveryPingReplyDroppedEachReplicaTriesToHoldAll72(t *testing.T) {
	runLease(t, "every ping reply dropped")
}

func TestAFourthReplicaStartedBesideThreeCoversOnlySlotsItTakes(t *testing.T) {
	runLease(t, "fourth replica")
}

// startTwelve starts twelve replicas, each configured by configure, and steps until they settle
// at six slots each.
func (l *leaseRig) startTwelve(configure func(*slotSeam, *replicaConfig)) {
	l.t.Helper()
	for i := range 12 {
		l.start(fmt.Sprintf("r%02d", i), 1, configure)
	}
	l.until("twelve replicas settled at 6 slots each", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 6 })
	})
}

// With 12 replicas the slots settle at 6 each.
func TestTwelveReplicasSettleAtSixSlotsEach(t *testing.T) {
	l := newLeaseRig(t)
	l.startTwelve(nil)
	l.end()
}

// Eleven replicas, ten holding 7 slots and one holding 2 whose rank is below 72 mod 11 = 6, so that
// it lacks 5, settle at 6 or 7 each within 90 seconds of their shares taking the place of the ones
// they started from, the one below its target sending its five take writes at once, in one take
// round.
func TestElevenReplicasFromTenAtSevenAndOneAtTwoSettleWithin90Seconds(t *testing.T) {
	l := newLeaseRig(t)
	var shares sync.Mutex
	low := -1
	started := func(n, rank int) int {
		shares.Lock()
		defer shares.Unlock()
		if rank == low {
			return 2
		}
		return 7
	}
	for i := range 11 {
		l.start(fmt.Sprintf("r%02d", i), 1, func(s *slotSeam, _ *replicaConfig) { s.target = started })
	}
	instances := make([]string, len(l.replicas))
	for i, p := range l.replicas {
		instances[i] = p.instance()
	}
	slices.Sort(instances)
	shares.Lock()
	low = 0
	shares.Unlock()
	lacking := l.replicas[slices.IndexFunc(l.replicas, func(p *slotReplica) bool { return p.instance() == instances[0] })]
	l.until("ten replicas holding 7 slots and one holding 2", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == map[bool]int{true: 2, false: 7}[p == lacking] })
	})
	agreed := l.run.Now()
	for _, p := range l.replicas {
		p.seam.set(func(s *slotSeam) { s.target = nil })
	}
	l.until("eleven replicas settled at 6 or 7 slots each, the lacking one at 7", 90*time.Second, func() bool {
		return l.settled(func(p *slotReplica) bool {
			n := len(p.covering())
			return (n == 6 || n == 7) && (p != lacking || n == 7)
		})
	})
	takes := lacking.seam.seenWrites(func(w seenWrite) bool { return w.kind == "take" && w.run > agreed && w.outcome == "acknowledged" })
	if len(takes) != 5 || takes[0].run != takes[4].run {
		t.Errorf("the replica that lacked 5 slots took them in the writes %+v, want 5 sent at once", takes)
	}
	l.end()
}

// When one of 12 replicas holding 6 slots each stops, the six that then lack one slot each take the
// six freed slots within 90 seconds of the pings dropping it, with no take refused for a slot that
// another taker wrote.
func TestTheSixSlotsOfAStoppedReplicaAreTakenWithin90Seconds(t *testing.T) {
	l := newLeaseRig(t)
	l.startTwelve(nil)
	stopped := l.replicas[0]
	l.stop(stopped)
	l.step(int(catchup.SlotPingEvery/slotStep) + 10)
	l.until("eleven replicas settled at 6 or 7 slots each", 90*time.Second, func() bool {
		return l.settled(func(p *slotReplica) bool { n := len(p.covering()); return n == 6 || n == 7 })
	})
	for _, p := range l.replicas {
		if refused := p.seam.seenWrites(func(w seenWrite) bool { return w.kind == "take" && w.outcome == "refused" }); len(refused) > 0 {
			t.Errorf("replica %s had its takes %+v refused, each over another taker's write", p.name, refused)
		}
	}
	l.end()
}

// When, of 12 replicas holding 6 slots each, one keeps answering pings while a seam loses its
// renewals unsent and lets its take writes through, its six slots pass their cutoffs and, their
// values still naming it, it takes them back by one take round within 90 seconds of the cutoffs.
func TestAReplicaWhoseRenewalsDroppedTakesItsSlotsBackInOneRound(t *testing.T) {
	l := newLeaseRig(t)
	l.startTwelve(nil)
	dropped := l.replicas[0]
	held := dropped.covering()
	dropped.seam.set(func(s *slotSeam) { s.unsent["renewal"] = true })
	l.until("the dropped replica's slots passing their cutoffs", time.Minute, func() bool { return len(dropped.covering()) == 0 })
	for _, i := range held {
		if value, _ := l.slotValue(i); value != dropped.instance() {
			t.Fatalf("slot %d names %q once its holder's cutoff passed, want its holder %q", i, value, dropped.instance())
		}
	}
	cutoff := l.run.Now()
	l.until("dropped replica covering its six slots again", 90*time.Second, func() bool {
		return slices.Equal(dropped.covering(), held)
	})
	takes := dropped.seam.seenWrites(func(w seenWrite) bool { return w.kind == "take" && w.run > cutoff })
	if len(takes) != len(held) || takes[0].run != takes[len(takes)-1].run {
		t.Errorf("the dropped replica took its slots back in the writes %+v, want one take round's %d at once", takes, len(held))
	}
	l.end()
}

// A replica that covers slots and whose hub check then refuses covers none at the refusal; while
// it refuses, through a 5-second renewal and a take round, its connections publish no write of a
// slot key; once the check passes again and the replica serves again, on the sending connection it
// dials in place of the one the storage connection's cut ended, it covers slots only after a
// 20-second wait from its first take-round read.
func TestNoSlotTakeOrRenewalWhileTheHubCheckRefuses(t *testing.T) {
	l := newLeaseRig(t)
	clock := l.run.Clock(1)
	seam := newSlotSeam(clock)
	h := l.rig.launchHub(t, heldRule(), all(announced(listedBuild)), replicaConfig{slots: seam.hooks()})
	h.requireServes(t, l.rig)
	p := &slotReplica{replica: h.replica, seam: seam, logs: h.logs}
	seam.self = p.instance
	for i := range p.first {
		p.first[i], p.last[i] = -1, -1
	}
	l.replicas = append(l.replicas, p)
	l.until("replica covering all 72 slots", 2*time.Minute, func() bool { return len(p.covering()) == catchup.RateSlotCount })

	after := len(h.hubChecks(t))
	seen := h.replacedSeen(t, "storage")
	replaced(h.proxy, announced(unlistedBuild))
	if v := verdict(h.afterEvent(t, l.rig, after, "storage", readOn("storage", unlistedBuild), seen)); v == catchup.HubCheckPasses {
		t.Fatalf("the hub check passed the unlisted build under a hold that names catch-up")
	}
	for i := range catchup.RateSlotCount {
		if catchup.SlotCoverForTest(h.service, i) {
			t.Fatalf("while its hub check refuses, the replica still covers slot %d", i)
		}
	}
	h.since(t)
	l.step(int((catchup.SlotRenewal + catchup.SlotPingEvery + catchup.SlotTakeWait) / slotStep))
	for _, subject := range h.since(t) {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".q.") {
			t.Errorf("while its hub check refuses, the replica published %s", subject)
		}
	}
	h.requireRefuses(t, l.rig)

	after = len(h.hubChecks(t))
	replaced(h.proxy, announced(listedBuild))
	if v := verdict(h.afterEvent(t, l.rig, after, "storage", readOn("storage", listedBuild), nil)); v != catchup.HubCheckPasses {
		t.Fatalf("the hub check after the storage connection reached a passing server refused: %q", v)
	}
	testwait.Until(t, "the replica to serve again", func() (bool, bool) { got := catchup.ServingForTest(h.service); return got, got })
	passed := l.run.Now()
	l.until("replica covering a slot again", 2*time.Minute, func() bool { return len(p.covering()) > 0 })
	reads := seam.seenReads(func(r seenRead) bool { return r.run >= passed })
	if len(reads) == 0 || clock.At(l.run.Now()) < reads[0].own+catchup.SlotTakeWait {
		t.Errorf("once its hub check passed again at run %s, the replica covered slots at run %s, before %s after its first take-round read (%d reads)", passed, l.run.Now(), catchup.SlotTakeWait, len(reads))
	}
	l.end()
}

// A slot write asks the hub check as it goes, not when its turn begins: the test holds a turn's
// renewals of all 72 slots just before their sends, has the storage connection reconnect to a server
// that the check refuses, and lets them go, and no write of a slot key is published.
func TestASlotWriteHeldAsTheHubCheckRefusesIsNotSent(t *testing.T) {
	l := newLeaseRig(t)
	seam := newSlotSeam(l.run.Clock(1))
	h := l.rig.launchHub(t, heldRule(), all(announced(listedBuild)), replicaConfig{slots: seam.hooks()})
	h.requireServes(t, l.rig)
	p := &slotReplica{replica: h.replica, seam: seam, logs: h.logs}
	seam.self = p.instance
	for i := range p.first {
		p.first[i], p.last[i] = -1, -1
	}
	l.replicas = append(l.replicas, p)
	l.until("replica covering all 72 slots", 2*time.Minute, func() bool { return len(p.covering()) == catchup.RateSlotCount })

	due, release := make(chan struct{}), make(chan struct{})
	reached := sync.OnceFunc(func() { close(due) })
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	seam.set(func(s *slotSeam) {
		s.writing = func(int, string) {
			reached()
			<-release
		}
	})
	stepped := make(chan struct{})
	go func() {
		defer close(stepped)
		l.run.Step(t, catchup.SlotRenewal)
	}()
	testwait.Receive(t, "the turn's renewals to come due", due)
	after := len(h.hubChecks(t))
	seen := h.replacedSeen(t, "storage")
	replaced(h.proxy, announced(unlistedBuild))
	if v := verdict(h.afterEvent(t, l.rig, after, "storage", readOn("storage", unlistedBuild), seen)); v == catchup.HubCheckPasses {
		t.Fatalf("the hub check passed the unlisted build under a hold that names catch-up")
	}
	h.since(t)
	free()
	testwait.Receive(t, "the turn to end", stepped)
	written := 0
	for _, subject := range h.since(t) {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".q.") {
			written++
		}
	}
	if written != 0 {
		t.Errorf("%d renewals held as the hub check came to refuse were published, want none", written)
	}
	l.end()
}

// A replica that covers slots and is stopped covers none after its Stop and sends no write of a
// slot key after it.
func TestAStoppedReplicaRenewsNoSlot(t *testing.T) {
	l := newLeaseRig(t)
	p := l.holdAll("holder", 1)
	l.stop(p)
	for i := range catchup.RateSlotCount {
		if catchup.SlotCoverForTest(p.service, i) {
			t.Errorf("after its Stop the replica covers slot %d", i)
		}
	}
	before := len(p.pinnedSubjects(t))
	l.step(int((catchup.SlotRenewal + catchup.SlotPingEvery) / slotStep))
	for _, subject := range p.pinnedSubjects(t)[before:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".q.") {
			t.Errorf("after its Stop the replica published %s", subject)
		}
	}
	l.end()
}

// noSlotSample is one sample of a no-slot run: each replica's envoy_catchup_slots_held and
// envoy_catchup_start_waiting, by the run clock.
type noSlotSample struct {
	run           time.Duration
	held, waiting []int64
}

// noSlotRun steps the run 2 minutes and samples each replica's gauges every second.
func noSlotRun(t *testing.T, run *catchuptest.RunClock, services []*catchup.Service) []noSlotSample {
	t.Helper()
	var samples []noSlotSample
	for second := range 121 {
		if second > 0 {
			for range time.Second / slotStep {
				run.Step(t, slotStep)
			}
		}
		sample := noSlotSample{run: run.Now()}
		for _, s := range services {
			values := scrape(t, s).values
			held, ok := values[catchup.SlotsHeldSeries]
			if !ok {
				t.Fatalf("at run %s, a replica's /metrics serves no %s", run.Now(), catchup.SlotsHeldSeries)
			}
			sample.held = append(sample.held, held)
			sample.waiting = append(sample.waiting, values[catchup.StartWaitingSeries])
		}
		samples = append(samples, sample)
	}
	return samples
}

// The no-slot runs of the alert's rule, each 2 minutes on the stepped clock with each replica's
// scraped gauges: with every replica stopped from writing the bucket, envoy_catchup_slots_held is 0
// on every replica; with every replica's hub check refusing, the same; with every replica waiting at
// its start for Dispatch's step, slots_held is 0 and envoy_catchup_start_waiting 1 on each; and with
// one replica waiting and the others refusing, slots_held is 0 on all and start_waiting 1 on the
// waiting one alone.
func TestTheSlotsHeldGaugeInEachNoSlotRun(t *testing.T) {
	refusing := func(t *testing.T, l *leaseRig) *catchup.Service {
		return l.rig.on(t).launchHub(t, heldRule(), all(announced(unlistedBuild)), replicaConfig{slots: newSlotSeam(l.run.Clock(1)).hooks()}).service
	}
	waiting := func(t *testing.T, l *leaseRig) *catchup.Service {
		return l.rig.on(t).launch("waiting", 0, replicaConfig{step: stepOff{}, slots: newSlotSeam(l.run.Clock(1)).hooks()}).service
	}
	for _, row := range []struct {
		name    string
		start   func(t *testing.T, l *leaseRig) []*catchup.Service
		waiting []int64
	}{
		{"every replica stopped from writing the bucket", func(t *testing.T, l *leaseRig) []*catchup.Service {
			var services []*catchup.Service
			for _, name := range []string{"a", "b", "c"} {
				services = append(services, l.start(name, 1, func(s *slotSeam, _ *replicaConfig) { s.unsent["*"] = true }).service)
			}
			return services
		}, []int64{0, 0, 0}},
		{"every replica refusing its hub check", func(t *testing.T, l *leaseRig) []*catchup.Service {
			return []*catchup.Service{refusing(t, l), refusing(t, l), refusing(t, l)}
		}, []int64{0, 0, 0}},
		{"every replica waiting at its start", func(t *testing.T, l *leaseRig) []*catchup.Service {
			return []*catchup.Service{waiting(t, l), waiting(t, l), waiting(t, l)}
		}, []int64{1, 1, 1}},
		{"one replica waiting and the others refusing", func(t *testing.T, l *leaseRig) []*catchup.Service {
			return []*catchup.Service{waiting(t, l), refusing(t, l), refusing(t, l)}
		}, []int64{1, 0, 0}},
	} {
		t.Run(strings.ReplaceAll(row.name, " ", "_"), func(t *testing.T) {
			l := newLeaseRig(t)
			services := row.start(t, l)
			for _, sample := range noSlotRun(t, l.run, services) {
				if !slices.Equal(sample.held, []int64{0, 0, 0}) || !slices.Equal(sample.waiting, row.waiting) {
					t.Fatalf("at run %s, %s is %v and %s %v, want slots held [0 0 0] and start waiting %v", sample.run, catchup.SlotsHeldSeries, sample.held, catchup.StartWaitingSeries, sample.waiting, row.waiting)
				}
			}
			l.end()
		})
	}
}

// Every write of a rate slot stays out of ENVOY_NOTIFICATIONS: its last sequence is the same after
// more than 72 slot writes, the take of every slot among them.
func TestASlotWriteReachesNoNotification(t *testing.T) {
	l := newLeaseRig(t)
	p := l.start("holder", 1, onlySelf)
	last := l.streamInfo(bus.Stream).State.LastSeq
	l.until("more than 72 acknowledged slot writes and every slot covered", 2*time.Minute, func() bool {
		return len(p.seam.seenWrites(func(w seenWrite) bool { return w.outcome == "acknowledged" })) > catchup.RateSlotCount && len(p.covering()) == catchup.RateSlotCount
	})
	if now := l.streamInfo(bus.Stream).State.LastSeq; now != last {
		t.Errorf("%s's last sequence moved from %d to %d across the slot writes", bus.Stream, last, now)
	}
	l.end()
}

// A replica whose ENVOY_CATCHUP_IDENTITY names another identity than the one the rig's grant of
// catchup-answer names serves nothing: the hub refuses its reply prefix, so it holds no endpoint
// subscription, answers no $SRV.PING.envoy-catchup and covers no slot, reports not ready, and logs
// the refusal with the identity it tried.
func TestAWrongCatchupIdentityServesNothingAndSaysWhy(t *testing.T) {
	l := newLeaseRig(t)
	const wrong = "catchup-another"
	clock := l.run.Clock(1)
	logs := &logtest.Buffer{}
	p := l.rig.on(t).launch("wrong", 0, replicaConfig{
		logger: slog.New(slog.NewJSONHandler(logs, nil)),
		slots:  newSlotSeam(clock).hooks(),
		env:    []string{catchup.IdentitySetting + "=" + wrong},
	})
	if subs := catchupSubscriptions(t, l.cluster, 0); len(subs) > 0 {
		t.Fatalf("the replica with the wrong identity holds the subscriptions %v, want none of catch-up's", subs)
	}
	if answer, err := l.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("$SRV.PING.%s answered %v (%v), want no responder", catchup.ServiceName, answer, err)
	}
	requireHealthAnswers(t, p.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusServiceUnavailable)
	for range int(time.Minute / slotStep) {
		l.run.Step(t, slotStep)
		for i := range catchup.RateSlotCount {
			if catchup.SlotCoverForTest(p.service, i) {
				t.Fatalf("at run %s, the replica with the wrong identity covers slot %d", l.run.Now(), i)
			}
		}
	}
	logtest.AwaitLogged(t, logs, "the refusal of the reply prefix, with the identity tried", `"identity":"`+wrong+`"`, "_INBOX_envoy.catchup."+wrong)
	l.end()
}

// stepOff is a Dispatch that reports its native removal step off, so a replica waits at its start.
type stepOff struct{}

func (stepOff) StepOn(context.Context) (bool, string) {
	return false, "the test's Dispatch reports the native removal step off"
}

// storedReadsOf is each subscription of the store account's clients on member to a stored-read
// subject (catchuptest.StoredReadSubjects), as the member's subsz lists them.
func storedReadsOf(t *testing.T, cluster *testnats.CatchupCluster, member int) []listedSubscription {
	t.Helper()
	subjects := catchuptest.StoredReadSubjects()
	var subs []listedSubscription
	for _, sub := range listedSubscriptions(t, cluster, member) {
		if slices.Contains(subjects, sub.Subject) {
			subs = append(subs, sub)
		}
	}
	return subs
}

// requireStoredReadSubscriptions fails t unless member lists want subscriptions to each stored-read
// subject, each in catch-up's queue group and all of one connection's, and no other subscription to
// them.
func requireStoredReadSubscriptions(t *testing.T, cluster *testnats.CatchupCluster, member, want int, when string) {
	t.Helper()
	counts := map[string]int{}
	connections := map[uint64]bool{}
	var problems []string
	for _, sub := range storedReadsOf(t, cluster, member) {
		if sub.Queue != catchup.QueueGroup {
			problems = append(problems, fmt.Sprintf("a subscription to %s in the queue group %q, not %q", sub.Subject, sub.Queue, catchup.QueueGroup))
		}
		counts[sub.Subject]++
		connections[sub.Cid] = true
	}
	for _, subject := range catchuptest.StoredReadSubjects() {
		if counts[subject] != want {
			problems = append(problems, fmt.Sprintf("%d subscriptions to %s, not %d", counts[subject], subject, want))
		}
	}
	if len(connections) > 1 {
		problems = append(problems, fmt.Sprintf("subscriptions of %d connections, not one replica's", len(connections)))
	}
	if len(problems) > 0 {
		t.Fatalf("%s, member %s lists %s", when, cluster.Name(member), strings.Join(problems, "; "))
	}
}

// receipts is the count of stored reads member delivered to its clients' stored-read
// subscriptions so far.
func receipts(t *testing.T, cluster *testnats.CatchupCluster, member int) int64 {
	t.Helper()
	var n int64
	for _, sub := range storedReadsOf(t, cluster, member) {
		n += sub.Msgs
	}
	return n
}

// answeredReads counts the answers to requests through the session account's import that p
// published so far: one for each stored read it received of a session's.
func answeredReads(t *testing.T, p *replica) int {
	t.Helper()
	n := 0
	for _, subject := range p.subjects(t) {
		if strings.HasPrefix(subject, listenerwire.CatchupImportReplyPrefix) {
			n++
		}
	}
	return n
}

// readOffer sends stored reads through one connection of the rig's session, each of a fresh
// context and of the CI lane, which a replica that covers a slot refuses restricted_lane before it
// reads anything.
type readOffer struct {
	t    *testing.T
	conn *natsgo.Conn
}

func newReadOffer(t *testing.T, r *rig, member int) *readOffer {
	t.Helper()
	return &readOffer{t: t, conn: r.cluster.Connect(t, member, r.cluster.Session(t, rigSession, newContext()))}
}

// send sends one read, and returns its answer, or what its request ended with.
func (o *readOffer) send() (listenerwire.CatchupStoredReadAnswer, error) {
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), rigSession, newContext())
	if err != nil {
		return listenerwire.CatchupStoredReadAnswer{}, err
	}
	request := readSince("notifications.ci.offered", time.Now(), 1)
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		return listenerwire.CatchupStoredReadAnswer{}, err
	}
	msg, err := o.conn.RequestWithContext(testwait.Context(o.t), subject, body)
	if err != nil {
		return listenerwire.CatchupStoredReadAnswer{}, err
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
	if err == nil && answer.RequestID != request.RequestID {
		err = fmt.Errorf("answered %q, for another request than %s", msg.Data, request.RequestID)
	}
	return answer, err
}

// offer sends n reads, up to 64 at once, and answers why each that was not refused restricted_lane,
// as a replica that covers a slot refuses it once it admits it, was answered otherwise or not at
// all. Where rateRefused is set, a read refused unavailable with a retry between one and three
// seconds, as admission refuses one for rate, is answered as it should be too.
func (o *readOffer) offer(n int, rateRefused bool) []error {
	failed := make(chan error, n)
	work := make(chan struct{}, n)
	for range n {
		work <- struct{}{}
	}
	close(work)
	var wg sync.WaitGroup
	for range min(n, 64) {
		wg.Go(func() {
			for range work {
				answer, err := o.send()
				if err == nil && !offeredAnswer(answer, rateRefused) {
					err = fmt.Errorf("answered %s, not refused %s", encoded(answer), listenerwire.CatchupRefusalRestrictedLane)
				}
				if err != nil {
					failed <- err
				}
			}
		})
	}
	wg.Wait()
	close(failed)
	var errs []error
	for err := range failed {
		errs = append(errs, err)
	}
	return errs
}

// offeredAnswer reports whether answer is what an offered read is owed: restricted_lane, or where
// rateRefused is set, admission's unavailable with its random retry.
func offeredAnswer(answer listenerwire.CatchupStoredReadAnswer, rateRefused bool) bool {
	r := answer.Refusal
	switch {
	case r == nil:
		return false
	case r.Code == listenerwire.CatchupRefusalRestrictedLane:
		return true
	}
	return rateRefused && r.Code == listenerwire.CatchupRefusalUnavailable && r.RetryAfterMs != nil && *r.RetryAfterMs >= 1000 && *r.RetryAfterMs <= 3000
}

// served offers n reads and fails o's test unless each is refused restricted_lane.
func (o *readOffer) served(n int) {
	o.t.Helper()
	if errs := o.offer(n, false); len(errs) > 0 {
		o.t.Fatalf("of %d stored reads offered, %d were not refused restricted_lane: %v", n, len(errs), errors.Join(errs...))
	}
}

// storedReadRefusals is the value service serves for envoy_catchup_stored_read_refusals_total of
// kind and reason, and whether it serves that series.
func storedReadRefusals(t *testing.T, service *catchup.Service, kind, reason string) (int64, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := fmt.Sprintf("envoy_catchup_stored_read_refusals_total{kind=%q,reason=%q} ", kind, reason)
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line)+" ", series); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return n, true
		}
	}
	return 0, false
}

// Three replicas holding 24 rate slots each hold 24 queue subscriptions to each stored-read subject
// in catch-up's queue group, each replica's on the member it connects to, and no other subscription
// to them; and of 20,000 stored reads offered over as many contexts, each replica receives a share
// within 5% of its held fraction, a third: the servers pick among the subscriptions. The run clock
// stands still while they are offered, so each replica admits its full session bucket, 263 reads,
// and refuses the rest of what it receives for rate.
func TestEachReplicaHoldsOneQueueSubscriptionPerSlotAndReceivesItsShare(t *testing.T) {
	l := newLeaseRig(t)
	for _, name := range []string{"a", "b", "c"} {
		l.start(name, 1, nil)
	}
	l.until("three replicas settled at 24 slots each", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 24 })
	})
	before := make([]int64, len(l.replicas))
	l.step(10)
	for member := range l.replicas {
		requireStoredReadSubscriptions(t, l.cluster, member, 24, "with its replica covering 24 slots")
		before[member] = receipts(t, l.cluster, member)
	}
	const offered = 20000
	if errs := newReadOffer(t, l.rig, 1).offer(offered, true); len(errs) > 0 {
		t.Fatalf("of %d stored reads offered, %d were neither admitted and refused restricted_lane nor refused for rate: %v", offered, len(errs), errors.Join(errs...))
	}
	var admitted, refused int64
	for _, p := range l.replicas {
		admitted += admittedReads(t, p.service, "session")
		n, _ := storedReadRefusals(t, p.service, "session", "rate")
		refused += n
	}
	if admitted != 3*263 || refused != offered-3*263 {
		t.Fatalf("of %d reads offered, the replicas admitted %d and refused %d for rate, want %d admitted, each replica's whole session bucket, and the rest refused", offered, admitted, refused, 3*263)
	}
	received := testwait.Until(t, "the receipt of every read offered", func() ([]int64, bool) {
		got := make([]int64, len(l.replicas))
		var total int64
		for member := range l.replicas {
			got[member] = receipts(t, l.cluster, member) - before[member]
			total += got[member]
		}
		return got, total == offered
	})
	held := 24.0 / catchup.RateSlotCount
	for member, n := range received {
		if share := float64(n) / offered; share < held*0.95 || share > held*1.05 {
			t.Errorf("replica %s received %d of the %d reads offered, a share of %.4f, not within 5%% of its held fraction %.4f", l.replicas[member].name, n, offered, share, held)
		}
	}
	l.end()
}

// A rollout of three replicas holding 24 slots each, each new pod started beside them before an old
// one stops, as a Deployment rolls: no new pod receives a stored read before it first covers a slot,
// while every read offered between the run's steps is answered by a replica that covers one. Each
// replica's slot ping counts the instances that answer within rolloutPingWait, which the case
// holds below every slot duration and at least 10 times the round trip of a ping it sends at each
// start and once the replicas settle.
func TestARolloutPodReceivesNoStoredReadBeforeItHoldsASlot(t *testing.T) {
	l := newLeaseRig(t)
	var old []*slotReplica
	for _, name := range []string{"a", "b", "c"} {
		old = append(old, l.start(name, 1, rolloutPings))
	}
	l.requirePingWaitFits(rolloutPingWait)
	settled := func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 24 })
	}
	l.until("three replicas settled at 24 slots each", 3*time.Minute, settled)
	l.step(10)
	reads := newReadOffer(t, l.rig, 1)
	for i, gone := range old {
		pod := l.start(fmt.Sprintf("new-%d", i), 1, rolloutPings)
		l.requirePingWaitFits(rolloutPingWait)
		l.until(pod.name+" covering a slot", 3*time.Minute, func() bool {
			if len(pod.covering()) > 0 {
				return true
			}
			failed := reads.offer(4, false)
			if n := answeredReads(t, pod.replica); n > 0 {
				t.Fatalf("at run %s, the rollout's pod %s, which covers no slot yet, received %d stored reads", l.run.Now(), pod.name, n)
			}
			if len(failed) > 0 {
				t.Fatalf("at run %s, of the reads offered during the rollout, %d were not refused restricted_lane: %v", l.run.Now(), len(failed), errors.Join(failed...))
			}
			return false
		})
		l.stop(gone)
		l.until("three replicas settled at 24 slots each once "+gone.name+" stopped", 3*time.Minute, settled)
		l.requirePingWaitFits(rolloutPingWait)
	}
	l.end()
}

// The one-second grace is the routing claim: the other members learn the drain on their own
// clocks, not on the replica's stepped slot clock.
func TestAReadAfterTheLastDrainIsRefusedUnlessASlotCoversIt(t *testing.T) {
	l := newLeaseRig(t)
	holder := l.holdAll("holder", 1)
	l.step(10)
	reads := newReadOffer(t, l.rig, 1)
	reads.served(1)
	atCutoff, release := make(chan struct{}), make(chan struct{})
	var reached, released sync.Once
	free := func() { released.Do(func() { close(release) }) }
	t.Cleanup(free)
	holder.seam.set(func(s *slotSeam) {
		s.unsent["*"] = true
		s.writing = func(slot int, _ string) {
			if catchup.SlotCoverForTest(holder.service, slot) {
				return
			}
			reached.Do(func() { close(atCutoff) })
			<-release
		}
	})
	// The run steps on a goroutine of its own, one step at each ask, since the step that reaches
	// the cutoff waits for the holder's turn, which the seam holds.
	next, stepped := make(chan struct{}), make(chan struct{}, 1)
	t.Cleanup(func() { close(next) })
	go func() {
		for range next {
			l.step(1)
			stepped <- struct{}{}
		}
	}()
	for held := false; !held; {
		next <- struct{}{}
		select {
		case <-stepped:
		case <-atCutoff:
			held = true
		}
	}
	refused, _ := storedReadRefusals(t, holder.service, "session", "rate")
	answer, err := reads.send()
	if err != nil {
		t.Fatalf("the read that reached the holder past its cutoff: %v", err)
	}
	if r := answer.Refusal; r == nil || r.Code != listenerwire.CatchupRefusalUnavailable || r.RetryAfterMs == nil || *r.RetryAfterMs < 1000 || *r.RetryAfterMs > 3000 {
		t.Fatalf("the read that reached the holder past its cutoff was answered %s, want unavailable with a retry interval between 1000 and 3000 ms", encoded(answer))
	}
	if n, _ := storedReadRefusals(t, holder.service, "session", "rate"); n != refused+1 {
		t.Errorf("envoy_catchup_stored_read_refusals_total{kind=\"session\",reason=\"rate\"} = %d after the refusal, want %d", n, refused+1)
	}
	free()
	testwait.Receive(t, "the holder's turn at its cutoff, its drain among it", stepped)
	answered := answeredReads(t, holder.replica)
	testwait.Span(t, time.Second, "a stored read must no longer reach the holder one second after its last drain; the cluster's routes run on real time")
	for range 10 {
		if answer, err := reads.send(); !errors.Is(err, natsgo.ErrNoResponders) {
			t.Fatalf("a read sent a second after the holder's last drain finished was answered %s (%v), want no responder", encoded(answer), err)
		}
	}
	if n := answeredReads(t, holder.replica); n != answered {
		t.Errorf("the holder answered %d reads after its last drain finished, want none", n-answered)
	}
	l.end()
}

// A restored bucket must remove the subscriptions as well as slot coverage: otherwise another
// member can still route a read to a replica that cannot admit it.
func TestARestoreDrainsEveryStoredReadSubscription(t *testing.T) {
	l := newLeaseRig(t)
	holder := l.holdAll("holder", 1)
	l.step(10)
	requireStoredReadSubscriptions(t, l.cluster, 0, catchup.RateSlotCount, "with every slot covered")
	reads := newReadOffer(t, l.rig, 1)
	reads.served(1)
	_, revision := l.slotValue(0)
	before := catchup.PinnedClientForTest(holder.service)
	restoreBucketBelow(t, l.rig, revision, func() {
		if ack, err := l.js.Publish(testnats.Context(t), slotSubjects[0], []byte("taker-instance")); err != nil || ack.Sequence != revision {
			t.Fatalf("store the taker's value of slot 0: %+v, %v, want it at %d", ack, err, revision)
		}
	})
	testwait.Until(t, "the holder's next pinned connection", func() (bool, bool) {
		now := catchup.PinnedClientForTest(holder.service)
		return now != nil && now != before && now.Connected(), now != nil && now != before && now.Connected()
	})
	testwait.Until(t, "the holder's answering connection back", func() (listenerwire.Health, bool) {
		health := holder.service.Health()
		return health, health.Status == listenerwire.HealthHealthy
	})
	l.step(int(catchup.SlotRenewal / slotStep))
	if covering := holder.covering(); len(covering) > 0 {
		t.Fatalf("after its turn on its new pinned connection the holder covers %v, want none", covering)
	}
	testwait.Until(t, "the holder to drain every stored-read subscription", func() (int, bool) {
		n := len(storedReadsOf(t, l.cluster, 0))
		return n, n == 0
	})
	requireStoredReadSubscriptions(t, l.cluster, 0, 0, "once the restore dropped every slot")
	answered := answeredReads(t, holder.replica)
	testwait.Span(t, time.Second, "a stored read must no longer reach the restored holder one second after its last drain; the cluster's routes run on real time")
	if answer, err := reads.send(); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a read sent a second after the restore dropped every slot was answered %s (%v), want no responder", encoded(answer), err)
	}
	if n := answeredReads(t, holder.replica); n != answered {
		t.Errorf("the holder answered %d reads once the restore dropped every slot, want none", n-answered)
	}
	l.end()
}

// A pinned connection that a token's renewal ends while the bucket's identity stays, and the
// answering connection that nats.go reconnects in place as the renewal does, leave the holder's
// stored-read subscriptions as they were: it covers every slot throughout, and once nats.go has
// restored its subscriptions on the reconnected connection, its member lists 72 to each stored-read
// subject, no more and no fewer, and a read reaches it. The holder's sending connections reach the
// member past the answering connection's proxy: a token's renewal ends no sending connection, whose
// user has its own expiry, and a replica left with none serves nothing and holds no slot.
func TestATokenRenewalReconnectKeepsSubscriptions(t *testing.T) {
	l := newLeaseRig(t)
	holder := l.start("holder", 1, func(s *slotSeam, config *replicaConfig) {
		s.onlySelf = true
		config.hooks.SendingURLs = []string{l.cluster.Servers[0].URL()}
	})
	l.until("holder covering all 72 slots", 2*time.Minute, func() bool { return len(holder.covering()) == catchup.RateSlotCount })
	requireStoredReadSubscriptions(t, l.cluster, 0, catchup.RateSlotCount, "before the token's renewal")
	l.checks = append(l.checks, func() string {
		if n := len(holder.covering()); n != catchup.RateSlotCount {
			return fmt.Sprintf("while its connections end and come back, the holder covers %d slots, want all %d", n, catchup.RateSlotCount)
		}
		return ""
	})
	before := catchup.PinnedClientForTest(holder.service)
	holder.pinned.Cut()
	holder.answer.Cut()
	testwait.Until(t, "the holder to drop its ended pinned connection", func() (bool, bool) {
		return catchup.PinnedClientForTest(holder.service) == nil, catchup.PinnedClientForTest(holder.service) == nil
	})
	l.step(int(catchup.SlotRenewal / slotStep))
	holder.pinned.Restore()
	holder.answer.Restore()
	testwait.Until(t, "the holder's next pinned connection", func() (bool, bool) {
		now := catchup.PinnedClientForTest(holder.service)
		return now != nil && now != before && now.Connected(), now != nil && now != before && now.Connected()
	})
	testwait.Until(t, "the holder's answering connection back", func() (listenerwire.Health, bool) {
		health := holder.service.Health()
		return health, health.Status == listenerwire.HealthHealthy
	})
	dialled := l.run.Now()
	l.until("holder's renewal of every slot on its next pinned connection", time.Minute, func() bool {
		return len(holder.seam.seenWrites(func(w seenWrite) bool {
			return w.kind == "renewal" && w.outcome == "acknowledged" && w.run >= dialled
		})) >= catchup.RateSlotCount
	})
	testwait.Until(t, "member 0 to list the subscriptions nats.go restored", func() (int, bool) {
		n := len(storedReadsOf(t, l.cluster, 0))
		return n, n >= len(catchuptest.StoredReadSubjects())*catchup.RateSlotCount
	})
	requireStoredReadSubscriptions(t, l.cluster, 0, catchup.RateSlotCount, "after the reconnect")
	newReadOffer(t, l.rig, 1).served(1)
	l.end()
}

// The refusal every stored-read refusal uses answers unavailable with a retry interval drawn at
// random between 1 and 3 seconds, so that callers refused together retry apart: a thousand
// refusals' intervals each lie within [1000, 3000] milliseconds, take at least 10 values, the least
// below 1200 and the greatest above 2800, and raise envoy_catchup_stored_read_refusals_total under
// the refusals' kind and reason by a thousand, each of its four series served at 0 before.
func TestAStoredReadRefusalDrawsItsRetryBetweenOneAndThreeSeconds(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	service := catchuptest.New(t, cluster)
	for _, kind := range []string{"session", "daemon"} {
		for _, reason := range []string{"rate", "in_flight"} {
			if n, ok := storedReadRefusals(t, service, kind, reason); !ok || n != 0 {
				t.Errorf("envoy_catchup_stored_read_refusals_total{kind=%q,reason=%q} is %d (served %t), want served at 0", kind, reason, n, ok)
			}
		}
	}
	retries := map[uint64]bool{}
	least, greatest := uint64(3000), uint64(1000)
	for range 1000 {
		refusal := catchup.StoredReadRefusalForTest(service, "session", "rate")
		if refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil {
			t.Fatalf("a stored-read refusal is %+v, want unavailable with a retry interval", refusal)
		}
		retry := *refusal.RetryAfterMs
		if retry < 1000 || retry > 3000 {
			t.Fatalf("a stored-read refusal's retry interval is %d ms, want within [1000, 3000]", retry)
		}
		retries[retry] = true
		least, greatest = min(least, retry), max(greatest, retry)
	}
	if len(retries) < 10 || least >= 1200 || greatest <= 2800 {
		t.Errorf("a thousand refusals' retry intervals took %d values from %d to %d ms, want at least 10, the least below 1200 and the greatest above 2800", len(retries), least, greatest)
	}
	if n, _ := storedReadRefusals(t, service, "session", "rate"); n != 1000 {
		t.Errorf("envoy_catchup_stored_read_refusals_total{kind=\"session\",reason=\"rate\"} = %d after a thousand refusals, want 1000", n)
	}
}

// admissionReplicas starts three replicas on one run and steps it until they cover 24 slots each.
func admissionReplicas(t *testing.T) *leaseRig {
	t.Helper()
	l := newLeaseRig(t)
	for _, name := range []string{"a", "b", "c"} {
		l.start(name, 1, nil)
	}
	l.until("three replicas settled at 24 slots each", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 24 })
	})
	return l
}

// admittedReads is the value service serves for envoy_catchup_stored_reads_total of kind, and fails
// t where it serves no such series.
func admittedReads(t *testing.T, service *catchup.Service, kind string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := fmt.Sprintf("envoy_catchup_stored_reads_total{kind=%q} ", kind)
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line)+" ", series); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatalf("the replica serves no envoy_catchup_stored_reads_total{kind=%q}", kind)
	return 0
}

// requireAdmissionRefusal fails t unless refusal is admission's: unavailable, with a retry interval
// between one and three seconds, which it answers.
func requireAdmissionRefusal(t *testing.T, what string, refusal *listenerwire.CatchupRefusal) uint64 {
	t.Helper()
	if refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs < 1000 || *refusal.RetryAfterMs > 3000 {
		t.Fatalf("%s was answered %+v, want unavailable with a retry interval between 1000 and 3000 ms", what, refusal)
	}
	return *refusal.RetryAfterMs
}

// admitReads takes n tokens of kind on p, each for a context of its own, and fails t at the first
// that p refuses.
func admitReads(t *testing.T, p *slotReplica, kind string, n int) {
	t.Helper()
	for i := range n {
		release, refusal := catchup.AdmitReadForTest(p.service, kind, fmt.Sprintf("%s.admitted.%d", rigSession, i))
		if refusal != nil {
			t.Fatalf("%s refused its %s read %d of %d: %+v", p.name, kind, i+1, n, refusal)
		}
		release()
	}
}

// refusedRead is service's refusal of one read of kind for caller, nil where it admitted it.
func refusedRead(service *catchup.Service, kind, caller string) *listenerwire.CatchupRefusal {
	release, refusal := catchup.AdmitReadForTest(service, kind, caller)
	if release != nil {
		release()
	}
	return refusal
}

// Each replica's buckets start empty when it first covers a slot, and refill at its held fraction of
// each kind's share: at 24 slots of 72, 263 session reads and 3.67 daemon reads a second. Emptied at
// once, a replica admits no session read 2 ms later, one 4 ms later, 263 in all a second later, and
// 3 daemon reads.
func TestBucketsStartEmptyAndRefillAtTheHeldFraction(t *testing.T) {
	l := newLeaseRig(t)
	for _, name := range []string{"a", "b", "c"} {
		p := l.start(name, 1, nil)
		checked := false
		l.checks = append(l.checks, func() string {
			if checked || len(p.covering()) == 0 {
				return ""
			}
			checked = true
			for _, kind := range []string{"session", "daemon"} {
				if refusedRead(p.service, kind, rigSession+".first") == nil {
					return fmt.Sprintf("replica %s's %s bucket held a read when it first covered a slot", p.name, kind)
				}
			}
			return ""
		})
	}
	l.until("three replicas settled at 24 slots each", 3*time.Minute, func() bool {
		return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 24 })
	})
	for _, p := range l.replicas {
		catchup.EmptyReadBucketsForTest(p.service)
	}
	l.run.Step(t, 2*time.Millisecond)
	for _, p := range l.replicas {
		requireAdmissionRefusal(t, "a session read 2 ms after "+p.name+"'s buckets were emptied", refusedRead(p.service, "session", rigSession+".early"))
	}
	l.run.Step(t, 2*time.Millisecond)
	for _, p := range l.replicas {
		admitReads(t, p, "session", 1)
		requireAdmissionRefusal(t, "a second session read 4 ms after "+p.name+"'s buckets were emptied", refusedRead(p.service, "session", rigSession+".early"))
	}
	l.run.Step(t, 996*time.Millisecond)
	for _, p := range l.replicas {
		admitReads(t, p, "session", 262)
		requireAdmissionRefusal(t, "a session read past "+p.name+"'s second of refill", refusedRead(p.service, "session", rigSession+".late"))
		admitReads(t, p, "daemon", 3)
		requireAdmissionRefusal(t, "a daemon read past "+p.name+"'s second of refill", refusedRead(p.service, "daemon", ""))
	}
	l.end()
}

// A replica that covers every slot and sits idle 5 seconds holds the daemon's whole one-second
// share: of 12 daemon reads sent at once it admits 11, each answered its page, and refuses the
// twelfth unavailable with a retry between one and three seconds, counting 11 admitted under
// daemon and one refusal under daemon and rate.
func TestAnIdleReplicaAdmitsABurstOf11DaemonReadsAndRefusesATwelfth(t *testing.T) {
	d := newDaemonCase(t)
	d.a.slotRun.Step(t, 5*time.Second)
	subject, err := native.DaemonReadSubject(infraToken)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	type answered struct {
		answer listenerwire.CatchupDaemonReadAnswer
		err    error
	}
	ctx := testnats.Context(t)
	bodies := make([][]byte, 12)
	for i := range bodies {
		bodies[i] = encode(t, d.sessionRead(0, 1))
	}
	answers := make(chan answered, len(bodies))
	for _, body := range bodies {
		go func() {
			msg, err := d.daemons[infraToken].RequestWithContext(ctx, subject, body)
			if err != nil {
				answers <- answered{err: err}
				return
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDaemonReadAnswer](msg.Data)
			answers <- answered{answer, err}
		}()
	}
	admitted, refused := 0, 0
	for range bodies {
		got := testwait.Receive(t, "an answer to a daemon read of the burst", answers)
		switch {
		case got.err != nil:
			t.Fatalf("a daemon read of the burst: %v", got.err)
		case got.answer.Result != nil:
			admitted++
		default:
			requireAdmissionRefusal(t, "a daemon read of the burst", got.answer.Refusal)
			refused++
		}
	}
	if admitted != 11 || refused != 1 {
		t.Fatalf("of a burst of 12 daemon reads the idle replica admitted %d and refused %d, want 11 and 1", admitted, refused)
	}
	if n := admittedReads(t, d.a.service, "daemon"); n != 11 {
		t.Errorf("envoy_catchup_stored_reads_total{kind=\"daemon\"} = %d, want 11", n)
	}
	if n, _ := storedReadRefusals(t, d.a.service, "daemon", "rate"); n != 1 {
		t.Errorf("envoy_catchup_stored_read_refusals_total{kind=\"daemon\",reason=\"rate\"} = %d, want 1", n)
	}
}

// Once a bucket is spent, each read above the refill rate is refused unavailable, with retry
// intervals that spread between one and three seconds, each counted under its kind with reason rate.
func TestReadsAboveTheRefillRateAreRefusedWithRetriesBetweenOneAndThreeSeconds(t *testing.T) {
	l := admissionReplicas(t)
	l.step(10)
	p := l.replicas[0]
	admitReads(t, p, "session", 263)
	before, _ := storedReadRefusals(t, p.service, "session", "rate")
	retries := map[uint64]bool{}
	least, greatest := uint64(3000), uint64(1000)
	for i := range 1000 {
		retry := requireAdmissionRefusal(t, "a session read above the refill rate", refusedRead(p.service, "session", fmt.Sprintf("%s.above.%d", rigSession, i)))
		retries[retry] = true
		least, greatest = min(least, retry), max(greatest, retry)
	}
	if len(retries) < 10 || least >= 1200 || greatest <= 2800 {
		t.Errorf("a thousand refusals' retry intervals took %d values from %d to %d ms, want at least 10, the least below 1200 and the greatest above 2800", len(retries), least, greatest)
	}
	if n, _ := storedReadRefusals(t, p.service, "session", "rate"); n != before+1000 {
		t.Errorf("envoy_catchup_stored_read_refusals_total{kind=\"session\",reason=\"rate\"} = %d after a thousand refusals, want %d", n, before+1000)
	}
	l.end()
}

// Each kind admits from its own share alone: with its daemon bucket spent a replica still admits
// its whole session bucket, and with both spent, a second later it admits each kind's own second of
// refill and no more, 263 session reads and 3 daemon reads, whatever the other kind still holds.
func TestEachKindAdmitsOnlyItsOwnShare(t *testing.T) {
	l := admissionReplicas(t)
	l.step(50)
	for _, p := range l.replicas {
		admitReads(t, p, "daemon", 11)
		requireAdmissionRefusal(t, "a daemon read past "+p.name+"'s daemon bucket", refusedRead(p.service, "daemon", ""))
		admitReads(t, p, "session", 263)
		requireAdmissionRefusal(t, "a session read past "+p.name+"'s session bucket", refusedRead(p.service, "session", rigSession+".spent"))
	}
	l.step(10)
	for _, p := range l.replicas {
		admitReads(t, p, "session", 263)
		requireAdmissionRefusal(t, "a session read past "+p.name+"'s second of refill", refusedRead(p.service, "session", rigSession+".spent"))
		admitReads(t, p, "daemon", 3)
		requireAdmissionRefusal(t, "a daemon read past "+p.name+"'s second of refill", refusedRead(p.service, "daemon", ""))
	}
	l.end()
}

// Each admitted read counts once in envoy_catchup_stored_reads_total under its kind, each series
// served at 0 before the first.
func TestEachAdmittedReadIsCountedUnderItsKind(t *testing.T) {
	l := admissionReplicas(t)
	for _, p := range l.replicas {
		if session, daemon := admittedReads(t, p.service, "session"), admittedReads(t, p.service, "daemon"); session != 0 || daemon != 0 {
			t.Fatalf("before any read %s counts %d session and %d daemon reads admitted, want 0 and 0", p.name, session, daemon)
		}
	}
	l.step(10)
	for _, p := range l.replicas {
		admitReads(t, p, "session", 7)
		admitReads(t, p, "daemon", 2)
		if session, daemon := admittedReads(t, p.service, "session"), admittedReads(t, p.service, "daemon"); session != 7 || daemon != 2 {
			t.Errorf("%s counts %d session and %d daemon reads admitted, want 7 and 2", p.name, session, daemon)
		}
	}
	l.end()
}

// A second stored read of one context, while its first is in flight on a replica, is refused there
// unavailable with a retry, reads nothing and counts in_flight; the same read is served a page by
// another replica, and the first replica admits none of it.
func TestASecondReadOfOneContextInFlightOnAReplicaIsRefused(t *testing.T) {
	l := admissionReplicas(t)
	l.step(10)
	a := l.replicas[0]
	cid, _ := l.registerContext(rigSession)
	c := l.client(1, cid)
	release, refusal := catchup.AdmitReadForTest(a.service, "session", rigSession+"."+cid)
	if refusal != nil {
		t.Fatalf("%s refused the context's first read: %+v", a.name, refusal)
	}
	defer release()
	headKey := catchuptest.HeadKey(t, rigSession, cid)
	var reads recorder[bus.StreamRead]
	record := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == headKey || read.Subject == alphaTopic {
			reads.add(read)
		}
		return leader()
	}
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, record))
	t.Cleanup(catchup.PinnedClientForTest(a.service).AnswerStreamReadsForTest(record))
	requireAdmissionRefusal(t, "the context's second read on "+a.name, refusedRead(a.service, "session", rigSession+"."+cid))
	if n, _ := storedReadRefusals(t, a.service, "session", "in_flight"); n != 1 {
		t.Fatalf("envoy_catchup_stored_read_refusals_total{kind=\"session\",reason=\"in_flight\"} on %s = %d, want 1", a.name, n)
	}
	testwait.Until(t, "the context's read served by a replica other than "+a.name, func() (listenerwire.CatchupStoredReadAnswer, bool) {
		answer := c.storedReadOnce(readSince(alphaTopic, time.Now(), 1))
		if answer.Result == nil {
			requireAdmissionRefusal(t, "the context's read while one is in flight on "+a.name, answer.Refusal)
		}
		return answer, answer.Result != nil
	})
	if n := admittedReads(t, a.service, "session"); n != 1 {
		t.Errorf("%s admitted %d session reads while the context's first was in flight on it, want that one alone", a.name, n)
	}
	if got := reads.all(); len(got) > 0 {
		t.Errorf("%s made the store reads %+v of the context while its first read was in flight", a.name, got)
	}
	l.end()
}

// An in_flight refusal is logged with its kind and the caller's subject.
func TestAnInFlightRefusalIsLoggedWithItsCaller(t *testing.T) {
	l := admissionReplicas(t)
	l.step(10)
	p := l.replicas[0]
	caller := rigSession + "." + newContext()
	release, refusal := catchup.AdmitReadForTest(p.service, "session", caller)
	if refusal != nil {
		t.Fatalf("%s refused the context's first read: %+v", p.name, refusal)
	}
	defer release()
	requireAdmissionRefusal(t, "the context's second read on "+p.name, refusedRead(p.service, "session", caller))
	lines := p.logs.Lines("in flight")
	if !strings.Contains(lines, `"kind":"session"`) || !strings.Contains(lines, `"subject":"envoy.catchup.v1.read.session.`+caller+`"`) {
		t.Errorf("%s logged %q for the in_flight refusal, want its kind and the caller's subject", p.name, lines)
	}
	l.end()
}

// admittedToken is one admission token a replica of a lease run took: when, on the run clock, and
// the slots it covered at it.
type admittedToken struct {
	replica string
	run     time.Duration
	slots   []int
}

// admissionSpan is a sample of a lease run that a span of the admission bound starts at: its run
// time, the tokens taken before it, and each replica's of them.
type admissionSpan struct {
	at     time.Duration
	total  int
	counts map[string]int
}

// leaseAdmissions offers reads at 1.5 × R_max to the running replicas of a lease run at each sample
// (offer), records each token they take (hook), and checks at each sample that every token a
// slot's holder takes comes before the first token of the slot's next holder, and that over every
// span from an earlier sample the replicas admitted at most 800 × (T + G) + 789 + 11 H.
type leaseAdmissions struct {
	tokens recorder[admittedToken]
	// spans is every sample so far, each the start of a span.
	spans []admissionSpan
	// counts is the tokens each replica took so far.
	counts map[string]int
	// owner is the replica that took the last token checked on each slot, and last when.
	owner [catchup.RateSlotCount]string
	last  [catchup.RateSlotCount]time.Duration
	// offered counts the reads offered so far and checked the tokens checked; suspended stops the
	// offers while a run holds an admitted read.
	offered, checked int
	suspended        bool
}

// hook makes cfg's ReadAdmitted record each token the replica named name takes, after failing t
// where the token covers no slot, or a slot past its cutoff on the replica's own clock, which seam
// reads, from the last write of it whose acknowledgement arrived; then it calls the ReadAdmitted
// cfg held.
func (a *leaseAdmissions) hook(t *testing.T, name string, seam *slotSeam, cfg *replicaConfig) {
	held := cfg.hooks.ReadAdmitted
	cfg.hooks.ReadAdmitted = func(kind listenerwire.CatchupStoredReadKind, slots []int, at time.Duration, order uint64) {
		if len(slots) == 0 {
			t.Errorf("%s took a token at %s on its clock that covers no slot", name, at)
		}
		for _, slot := range slots {
			if sent, ok := seam.lastAcknowledged(slot, at); !ok || at-sent >= catchup.SlotCutoff {
				t.Errorf("%s took a token on slot %d at %s on its clock, %s after the last write of it whose acknowledgement it had (%t)", name, slot, at, at-sent, ok)
			}
		}
		a.tokens.add(admittedToken{replica: name, run: seam.clock.Run().Now(), slots: slices.Clone(slots)})
		if held != nil {
			held(kind, slots, at, order)
		}
	}
}

// offer offers 120 reads, one step's at 1.5 × R_max, every 73rd the daemon's and the rest each a
// session context's of its own, in turn to each running replica, unless suspended; then it checks
// the tokens taken since its last call.
func (a *leaseAdmissions) offer(l *leaseRig) {
	l.t.Helper()
	now := l.run.Now()
	if a.counts == nil {
		a.counts = map[string]int{}
	}
	var running []*slotReplica
	for _, p := range l.replicas {
		if !p.stopped {
			running = append(running, p)
		}
	}
	for range 120 {
		if a.suspended || len(running) == 0 {
			break
		}
		kind, caller := "session", fmt.Sprintf("%s.offered.%d", rigSession, a.offered)
		if a.offered%73 == 0 {
			kind, caller = "daemon", ""
		}
		if release, _ := catchup.AdmitReadForTest(running[a.offered%len(running)].service, kind, caller); release != nil {
			release()
		}
		a.offered++
	}
	tokens := a.tokens.all()
	for _, token := range tokens[a.checked:] {
		a.counts[token.replica]++
		for _, slot := range token.slots {
			if a.owner[slot] != token.replica {
				if a.owner[slot] != "" && token.run <= a.last[slot] {
					l.t.Fatalf("%s took its first token on slot %d at run %s, not after %s's last on it at %s", token.replica, slot, token.run, a.owner[slot], a.last[slot])
				}
				a.owner[slot] = token.replica
			}
			a.last[slot] = token.run
		}
	}
	a.checked = len(tokens)
	gain := 0.0
	for _, p := range l.replicas {
		gain = max(gain, p.seam.clock.Rate()-1)
	}
	for _, from := range a.spans {
		span := (now - from.at).Seconds()
		g := span * gain
		h := 0
		for replica, n := range a.counts {
			if n > from.counts[replica] {
				h++
			}
		}
		bound := 800*span + 800*g + 789 + 11*float64(h)
		if got := len(tokens) - from.total; float64(got) > bound {
			l.t.Fatalf("from run %s to %s the replicas admitted %d reads, above 800 × (T + G) + 789 + 11 H = %.1f with T %.1f s, G %.3f s and H %d", from.at, now, got, bound, span, g, h)
		}
	}
	counts := make(map[string]int, len(a.counts))
	for replica, n := range a.counts {
		counts[replica] = n
	}
	a.spans = append(a.spans, admissionSpan{at: now, total: len(tokens), counts: counts})
}

// The live-holder run with reads offered at each sample: the holder, whose renewals go unanswered
// while reads keep reaching it, takes no token on its slots past 15 seconds on its clock from its
// last acknowledged write, which hook checks at each token, and refuses the reads it gets after;
// the taker's first token on each slot comes after the holder's last.
func TestAHolderWhoseRenewalsGoUnansweredTakesNoTokenPastItsCutoff(t *testing.T) {
	l := newLeaseRig(t)
	l.admission = &leaseAdmissions{}
	cutoffRun(t, l, 1, 1)
	l.step(10)
	for _, p := range l.replicas {
		if l.admission.counts[p.name] == 0 {
			t.Errorf("%s took no token in the live-holder run", p.name)
		}
	}
	if n, _ := storedReadRefusals(t, l.replicas[0].service, "session", "rate"); n == 0 {
		t.Errorf("the holder refused no read once its slots passed their cutoff")
	}
	l.end()
}

// pausedAdmissionRun: a holder that covers every slot is paused at hooks.readAdmitted, between the
// token of a stored read and the read, while its renewals are lost unsent and its slots pass their
// cutoff; the read then runs after the pause as one admission, answered its page and counted once.
func pausedAdmissionRun(t *testing.T, l *leaseRig) {
	held, resume := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	armed := false
	var hold, resumed sync.Once
	free := func() { resumed.Do(func() { close(resume) }) }
	p := l.start("paused-holder", 1, func(s *slotSeam, config *replicaConfig) {
		s.onlySelf = true
		config.hooks.ReadAdmitted = func(listenerwire.CatchupStoredReadKind, []int, time.Duration, uint64) {
			mu.Lock()
			pause := armed
			mu.Unlock()
			if pause {
				hold.Do(func() {
					close(held)
					<-resume
				})
			}
		}
	})
	t.Cleanup(free)
	l.until("the paused holder covering all 72 slots", 2*time.Minute, func() bool { return len(p.covering()) == catchup.RateSlotCount })
	l.step(10)
	p.seam.set(func(s *slotSeam) { s.unsent["*"] = true })
	if l.admission != nil {
		l.admission.suspended = true
	}
	l.run.Step(t, 10*time.Millisecond)
	mu.Lock()
	armed = true
	mu.Unlock()
	cid, _ := l.registerContext(rigSession)
	c := l.client(1, cid)
	before := admittedReads(t, p.service, "session")
	answer := c.storedReadLater(readSince(alphaTopic, time.Now(), 1))
	testwait.Receive(t, "the paused holder's admitted read held before it reads", held)
	l.step(int((catchup.SlotCutoff + time.Second) / slotStep))
	if covering := p.covering(); len(covering) > 0 {
		t.Fatalf("the paused holder still covers %v past its cutoff", covering)
	}
	free()
	got := testwait.Receive(t, "the paused holder's admitted read", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	pageOf(t, "the read admitted before its holder's cutoff and run after it", got.answer)
	if n := admittedReads(t, p.service, "session"); n != before+1 {
		t.Errorf("the paused read counted %d times, want once", n-before)
	}
	if l.admission != nil {
		l.admission.suspended = false
	}
}

func TestAPausedHoldersAdmittedReadRunsAfterThePauseAsOneAdmission(t *testing.T) {
	l := newLeaseRig(t)
	pausedAdmissionRun(t, l)
	l.end()
}

// A replica sent its stop admits no read after it and finishes the reads it admitted: a stored read
// held between its token and its read when Stop begins is answered its page, its wait ended by the
// stop, and Stop returns within its bound only after; a session's stored read and a daemon's read
// delivered after the stop are each refused unavailable with a retry and read nothing; and no write
// of a slot key follows the stop.
func TestAReplicaSentItsStopAdmitsNoReadAfterItAndFinishesItsAdmitted(t *testing.T) {
	held, resume := make(chan struct{}), make(chan struct{})
	var hold, resumed sync.Once
	free := func() { resumed.Do(func() { close(resume) }) }
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken}})
	p := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ReadAdmitted: func(listenerwire.CatchupStoredReadKind, []int, time.Duration, uint64) {
		hold.Do(func() {
			close(held)
			<-resume
		})
	}}})
	t.Cleanup(free)
	r.cover(p)
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	other := r.client(1, newContext())
	d := &daemonCase{t: t, r: r, a: p, daemons: map[string]*natsgo.Conn{infraToken: r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))}, x: cid}
	answer := c.storedReadLater(waiting(readSince(alphaTopic, time.Now(), 1), native.StoredReadMaxWaitMs))
	testwait.Receive(t, "the stored read admitted before the stop held before it reads", held)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 30*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- p.service.Stop(ctx) }()
	testwait.Until(t, "the replica's stop to begin", func() (bool, bool) {
		stopping := catchup.StoppingForTest(p.service)
		return stopping, stopping
	})
	before := len(p.pinnedSubjects(t))
	otherHead := catchuptest.HeadKey(t, rigSession, other.ctx)
	var mu sync.Mutex
	late := false
	var lateReads []bus.StreamRead
	record := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		mu.Lock()
		if late && (read.Stream == native.MailboxStream || read.Subject == alphaTopic || read.Subject == otherHead) {
			lateReads = append(lateReads, read)
		}
		mu.Unlock()
		return leader()
	}
	t.Cleanup(catchup.AnswerStoreReadsForTest(p.service, record))
	t.Cleanup(catchup.PinnedClientForTest(p.service).AnswerStreamReadsForTest(record))
	session, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), rigSession, other.ctx)
	if err != nil {
		t.Fatalf("the read subject: %v", err)
	}
	daemon, err := native.DaemonReadSubject(infraToken)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	// The servers hand a read sent after the stop to these, on the replica's answering connection,
	// whether or not the replica still holds stored-read subscriptions of its own.
	answering, serve := catchup.AnswerClientForTest(p.service), catchup.StoredReadHandlerForTest(p.service)
	for _, subject := range []string{session, daemon} {
		server, err := answering.ServeQueue(testwait.Context(t), subject, catchup.QueueGroup, serve)
		if err != nil {
			t.Fatalf("serve %s on the replica's answering connection: %v", subject, err)
		}
		t.Cleanup(func() { _ = server.Drain() })
	}
	mu.Lock()
	late = true
	mu.Unlock()
	requireAdmissionRefusal(t, "a session's stored read delivered after the stop", other.storedRead(readSince(alphaTopic, time.Now(), 1)).Refusal)
	requireAdmissionRefusal(t, "a daemon's read delivered after the stop", d.read(infraToken, d.sessionRead(0, 1)).Refusal)
	mu.Lock()
	late = false
	read := slices.Clone(lateReads)
	mu.Unlock()
	if len(read) > 0 {
		t.Errorf("the reads delivered after the stop made the store reads %+v", read)
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop returned (%v) while the read it admitted was held", err)
	default:
	}
	freed := time.Now()
	free()
	got := testwait.Receive(t, "the answer to the read admitted before the stop", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if page := pageOf(t, "the read admitted before the stop", got.answer); !page.BoundEnded {
		t.Errorf("the read admitted before the stop was answered %+v, want its wait ended", page)
	}
	if waited := time.Since(freed); waited > answeredWithin {
		t.Errorf("the read admitted before the stop was answered %s after it was let go, want its wait ended by the stop", waited)
	}
	if err := testwait.Receive(t, "Stop to return once the admitted read answered", stopped); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for _, subject := range p.pinnedSubjects(t)[before:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".q.") {
			t.Errorf("after its stop the replica published %s", subject)
		}
	}
}

func TestAReplicaSentItsStopAdmitsNoReadWhileItStillCoversItsSlots(t *testing.T) {
	armed, due, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	reached := sync.OnceFunc(func() { close(due) })
	free := sync.OnceFunc(func() { close(release) })
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken}})
	p := r.start("a", 0, replicaConfig{slots: catchup.SlotHooks{Writing: func(int, string) catchup.SlotFault {
		select {
		case <-armed:
			reached()
			<-release
			return catchup.SlotUnsent
		default:
			return catchup.SlotSent
		}
	}}})
	t.Cleanup(free)
	r.cover(p)
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	d := &daemonCase{t: t, r: r, a: p, daemons: map[string]*natsgo.Conn{infraToken: r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))}, x: cid}
	close(armed)
	stepped := make(chan struct{})
	go func() {
		defer close(stepped)
		p.slotRun.Step(t, catchup.SlotRenewal)
	}()
	testwait.Receive(t, "the replica's renewals to come due", due)
	pageOf(t, "a session's stored read before the stop", c.storedRead(readSince(alphaTopic, time.Now(), 1)))
	resultOfDaemonRead(t, "a daemon's read before the stop", d.read(infraToken, d.sessionRead(0, 1)))
	type counts struct{ admitted, refused int64 }
	count := func(kind string) counts {
		t.Helper()
		refused, _ := storedReadRefusals(t, p.service, kind, "rate")
		return counts{admitted: admittedReads(t, p.service, kind), refused: refused}
	}
	session, daemon := count("session"), count("daemon")
	ctx := testwait.Context(t)
	stopped := make(chan error, 1)
	go func() { stopped <- p.service.Stop(ctx) }()
	testwait.Until(t, "the replica's stop to begin", func() (bool, bool) {
		stopping := catchup.StoppingForTest(p.service)
		return stopping, stopping
	})
	sessionAnswer := c.storedRead(readSince(alphaTopic, time.Now(), 1))
	daemonAnswer := d.read(infraToken, d.sessionRead(0, 1))
	for slot := range catchup.RateSlotCount {
		if !catchup.SlotCoverForTest(p.service, slot) {
			t.Fatalf("after the reads sent once its stop began the replica does not cover slot %d, want every slot covered", slot)
		}
	}
	if got, want := count("session"), (counts{admitted: session.admitted, refused: session.refused + 1}); got != want {
		t.Errorf("after a session's stored read sent once its stop began the replica counts %+v, want %+v", got, want)
	}
	if got, want := count("daemon"), (counts{admitted: daemon.admitted, refused: daemon.refused + 1}); got != want {
		t.Errorf("after a daemon's read sent once its stop began the replica counts %+v, want %+v", got, want)
	}
	requireAdmissionRefusal(t, "a session's stored read sent once the stop began", sessionAnswer.Refusal)
	requireAdmissionRefusal(t, "a daemon's read sent once the stop began", daemonAnswer.Refusal)
	free()
	testwait.Receive(t, "the held renewals to end", stepped)
	if err := testwait.Receive(t, "Stop to return once the slot loop ended", stopped); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

var admissionRuns = append(slices.Clone(leaseRuns),
	leaseRun{"paused holder", pausedAdmissionRun},
	leaseRun{"twelve replicas", func(_ *testing.T, l *leaseRig) {
		l.startTwelve(nil)
	}},
	leaseRun{"rollout", func(_ *testing.T, l *leaseRig) {
		settled := func() bool {
			return l.settled(func(p *slotReplica) bool { return len(p.covering()) == 24 })
		}
		for _, name := range []string{"a", "b", "c"} {
			l.start(name, 1, rolloutPings)
		}
		l.requirePingWaitFits(rolloutPingWait)
		l.until("three replicas settled at 24 slots each", 3*time.Minute, settled)
		for i := range 3 {
			l.start(fmt.Sprintf("new-%d", i), 1, rolloutPings)
			l.requirePingWaitFits(rolloutPingWait)
			l.until("new-"+strconv.Itoa(i)+" covering a slot", 3*time.Minute, func() bool {
				return len(l.replicas[len(l.replicas)-1].covering()) > 0
			})
			l.stop(l.replicas[i])
			l.until("three replicas settled at 24 slots each once one stopped", 3*time.Minute, settled)
			l.requirePingWaitFits(rolloutPingWait)
		}
	}},
)

func runAdmission(t *testing.T, name string) {
	i := slices.IndexFunc(admissionRuns, func(run leaseRun) bool { return run.name == name })
	if i < 0 {
		t.Fatalf("no lease run is named %q", name)
	}
	l := newLeaseRig(t)
	l.admission = &leaseAdmissions{}
	admissionRuns[i].drive(t, l)
	l.step(100)
	if len(l.admission.tokens.all()) == 0 {
		t.Fatalf("the %s run took no token of the reads offered", name)
	}
	l.end()
}

// The live-holder run, with reads offered at 1.5 × R_max over many contexts at each sample, keeps
// the token order of every slot and the admission bound (leaseAdmissions).
func TestTheLiveHolderRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "live holder")
}

// The run of a slow holder and a fast taker, with reads offered at 1.5 × R_max over many contexts
// at each sample, keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestTheSlowHolderAndFastTakerRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "slow holder and fast taker")
}

// The lost-acknowledgement run, with reads offered at 1.5 × R_max over many contexts at each
// sample, keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestTheLostAcknowledgementRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "lost acknowledgement")
}

// The deposed-leader run, with reads offered at 1.5 × R_max over many contexts at each sample,
// keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestTheDeposedLeaderRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "deposed leader")
}

// The run of a second create before the first creator covers, with reads offered at 1.5 × R_max
// over many contexts at each sample, keeps the token order of every slot and the admission bound
// (leaseAdmissions).
func TestTheSecondCreateBeforeTheFirstCreatorCoversRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "second create before the first creator covers")
}

// The run of a second create after the first creator covers, with reads offered at 1.5 × R_max
// over many contexts at each sample, keeps the token order of every slot and the admission bound
// (leaseAdmissions).
func TestTheSecondCreateAfterTheFirstCreatorCoversRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "second create after the first creator covers")
}

// The restore run, with reads offered at 1.5 × R_max over many contexts at each sample, keeps the
// token order of every slot and the admission bound (leaseAdmissions).
func TestTheRestoreRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "restore")
}

// The token-renewal run, with reads offered at 1.5 × R_max over many contexts at each sample,
// keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestTheTokenRenewalRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "token renewal")
}

// The run with every ping reply dropped, with reads offered at 1.5 × R_max over many contexts at
// each sample, keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestTheDroppedPingRepliesRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "every ping reply dropped")
}

// The fourth-replica run, with reads offered at 1.5 × R_max over many contexts at each sample,
// keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestTheFourthReplicaRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "fourth replica")
}

// The paused-holder run, with reads offered at 1.5 × R_max over many contexts at each sample,
// keeps the token order of every slot and the admission bound (leaseAdmissions).
func TestThePausedHolderRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "paused holder")
}

// Twelve replicas, with reads offered at 1.5 × R_max over many contexts at each sample, keep the
// token order of every slot and the admission bound (leaseAdmissions).
func TestTheTwelveReplicasRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "twelve replicas")
}

// A rollout of three replicas, each new pod started beside them before an old one stops, with
// reads offered at 1.5 × R_max over many contexts at each sample, keeps the token order of every
// slot and the admission bound (leaseAdmissions). Each replica's slot ping counts the instances
// that answer within rolloutPingWait, which the run holds below every slot duration and at least
// 10 times the round trip of a ping it sends at each start and once the replicas settle.
func TestTheRolloutRunKeepsTokenOrderAndTheAdmissionBound(t *testing.T) {
	runAdmission(t, "rollout")
}
