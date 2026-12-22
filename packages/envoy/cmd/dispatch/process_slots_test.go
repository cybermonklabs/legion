package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

// dispatchSlots are the slots of the lane's Postgres that this test binary's Dispatch processes
// hold, one each from its start until it exits. Its size is what the binary's take of the test
// connection budget allows (storetest.RunProcesses, which TestMain runs):
// testlimits.MaxProcessesAtOnce, the most every lane's server is sized to serve at once, lowered by
// a partial take no lower than testlimits.FewestProcesses. FewestProcesses equals
// MaxProcessesAtOnce, so the pool is always MaxProcessesAtOnce; it is a constant of its own so that
// a lower floor is one change, and reserve then names it. TestMain makes the pool before m.Run, so
// no test reads it before then. startDispatchProcessWith and the memory harness take a process's
// slot with take; reserve is the other way a test holds slots.
//
// No test waits for a slot while it holds one, and that is what ends every wait. A test counts the
// slots of the tests above it as its own (processSlots):
//   - A test's first process waits for a slot, and the test holds none while it waits.
//   - A test that runs n processes at once and calls t.Parallel reserves them before the first
//     start that runs beside another of its own (reserve). It takes the n at once, in its turn,
//     and holds none while it waits. A memory row opens every template another test can build
//     before it reserves, so no slot is held while it waits for that build. A snapshot that runs
//     a server before the reservation runs it as the row's first process and gives its slot back
//     before reserving.
//   - A process that a test starts while another of its own runs takes one of the test's reserved
//     slots. A test that runs alone (no t.Parallel in it or above it) can instead take a free slot
//     at once, and is refused by name when none is free. Neither waits. In a parallel test with no
//     reservation the start is refused by name, whatever the slots' state, so such a test fails on
//     every run, not only when other tests hold the slots.
//
// A parallel test calls t.Parallel before its first start, so no test holds a slot while paused
// there, and every slot a waiter waits for is held by a running test that gives it back without
// waiting for another: the oldest waiter gets its slots as soon as enough are back, and the queue
// drains whatever the number of tests and whatever -parallel is.
var dispatchSlots *processSlots

// processSlots is a slotPool and the slots each test holds of it, by test name. A test counts the
// slots of the tests above it as its own: a subtest that waited for a slot while its parent's
// process held another would be a test waiting for a slot while it holds one, and a subtest uses
// the slots its parent reserved. Sibling subtests are tests of their own, so parallel subtests
// each wait for their own first slot.
type processSlots struct {
	pool   *slotPool
	mu     sync.Mutex
	byTest map[string]*testSlots
}

// testSlots are the slots one test holds: reserved, taken all at once by reserve and held until
// the test ends, of which inUse serve a running process; and held, each taken by one start and
// given back when its process exits.
type testSlots struct{ reserved, inUse, held int }

func newProcessSlots(size int) *processSlots {
	return &processSlots{pool: &slotPool{size: size, free: size}, byTest: map[string]*testSlots{}}
}

// slotsOf is the test name's testSlots, made at its first use. The caller holds s.mu.
func (s *processSlots) slotsOf(name string) *testSlots {
	slots := s.byTest[name]
	if slots == nil {
		slots = &testSlots{}
		s.byTest[name] = slots
	}
	return slots
}

// lineOf is the testSlots of the test name and of each test above it, nearest first, of those
// with an entry, and name's own, made if it has none. The caller holds s.mu.
func (s *processSlots) lineOf(name string) []*testSlots {
	line := []*testSlots{s.slotsOf(name)}
	for parent, cut := cutLast(name); cut; parent, cut = cutLast(parent) {
		if slots := s.byTest[parent]; slots != nil {
			line = append(line, slots)
		}
	}
	return line
}

// cutLast cuts name at its last slash, as a subtest's name joins its parent's, and answers the
// parent's name.
func cutLast(name string) (parent string, cut bool) {
	at := strings.LastIndex(name, "/")
	if at < 0 {
		return name, false
	}
	return name[:at], true
}

// take is the slot one Dispatch process of t holds, and answers the call that gives it back. The
// test's cleanup also runs that call, for a start that never ran a process, and only the first
// call counts. A start that uses a reserved slot of t or a test above it, and a start while a
// process of t or a test above it runs, never wait; only a test that holds no slot waits for one
// (dispatchSlots says why).
func (s *processSlots) take(t testing.TB) (release func()) {
	t.Helper()
	name := t.Name()
	s.mu.Lock()
	line := s.lineOf(name)
	running := 0
	for _, slots := range line {
		if slots.inUse < slots.reserved {
			slots.inUse++
			s.mu.Unlock()
			return s.releaseLater(t, func() { slots.inUse-- }, 0)
		}
		running += slots.inUse + slots.held
	}
	own := line[0]
	// Counted before the pool's slot is taken, so that a start of this test on another goroutine
	// meanwhile sees a process of this test running.
	own.held++
	s.mu.Unlock()
	if err := s.poolSlot(t, running); err != nil {
		s.mu.Lock()
		own.held--
		s.mu.Unlock()
		t.Fatalf("%s cannot start a Dispatch process: %v", name, err)
	}
	return s.releaseLater(t, func() { own.held-- }, 1)
}

// poolSlot takes a slot of the pool for a process of t, which already runs running processes of
// its own or of tests above it, or answers why it cannot. A first process waits for its slot. A
// further process of a test that runs alone takes a free slot at once, or is refused when none is
// free, and of a parallel test is refused: it would wait for a slot while its test holds one.
func (s *processSlots) poolSlot(t testing.TB, running int) error {
	if running == 0 {
		return s.pool.take(1)
	}
	if refused := requireRunsAlone(t); refused != nil {
		return fmt.Errorf("it starts a process while %d of its own, or of a test above it, run, and other tests can "+
			"run beside it (%v). A parallel test that runs several processes at once reserves them before its "+
			"first start (dispatchSlots.reserve(t, n)), so that it never waits for a slot while it holds one",
			running, refused)
	}
	if !s.pool.takeFree(1) {
		return fmt.Errorf("it starts its process number %d at once, and no process slot is free: this binary "+
			"may run %d at once (testlimits.MaxProcessesAtOnce is %d, and a take of the test connection "+
			"budget lowers it no lower than testlimits.FewestProcesses, %d)",
			running+1, s.pool.size, testlimits.MaxProcessesAtOnce, testlimits.FewestProcesses)
	}
	return nil
}

// releaseLater answers the call that runs forget under s.mu and gives n slots back to the pool,
// once, and has t's cleanup run it too.
func (s *processSlots) releaseLater(t testing.TB, forget func(), n int) func() {
	var once sync.Once
	release := func() {
		once.Do(func() {
			s.mu.Lock()
			forget()
			s.mu.Unlock()
			s.pool.give(n)
		})
	}
	t.Cleanup(release)
	return release
}

// reserve takes n slots for t, all of them before it returns, and holds them until t ends. A
// parallel test that runs n Dispatch processes at once calls it before the first start that runs
// beside another of its own. Each later start of it or of its subtests takes a reserved slot
// without waiting (take). It takes the n at once, in its turn, and neither t nor a test above it
// holds a slot while it waits.
func (s *processSlots) reserve(t testing.TB, n int) {
	t.Helper()
	name := t.Name()
	s.mu.Lock()
	line := s.lineOf(name)
	holding := 0
	for _, slots := range line {
		holding += slots.reserved + slots.held
	}
	s.mu.Unlock()
	if holding > 0 {
		t.Fatalf("%s reserves process slots while it, or a test above it, holds %d: reserve them before the "+
			"first Dispatch start", name, holding)
	}
	waitStarted := time.Now()
	if err := s.pool.take(n); err != nil {
		if n > testlimits.MaxProcessesAtOnce {
			t.Fatalf("%s cannot reserve %d process slots: %v. These %d are more than "+
				"testlimits.MaxProcessesAtOnce, %d. Every CI lane's Postgres is sized from that "+
				"constant: raise it, so the lanes grow with it", name, n, err, n, testlimits.MaxProcessesAtOnce)
		}
		// Reached only where testlimits.FewestProcesses is below MaxProcessesAtOnce: take refuses n
		// at most MaxProcessesAtOnce only on a pool a partial take made smaller, so this names the
		// floor that let it.
		t.Fatalf("%s cannot reserve %d process slots: %v. This binary's take of the test connection budget "+
			"lowered testlimits.MaxProcessesAtOnce's %d to %d: testlimits.FewestProcesses must cover "+
			"these %d", name, n, err, testlimits.MaxProcessesAtOnce, s.pool.size, n)
	}
	if wait := time.Since(waitStarted); wait >= 100*time.Millisecond {
		t.Logf("twobuild timing: reserve %d process slots %s", n, wait)
	}
	own := line[0]
	s.mu.Lock()
	own.reserved += n
	s.mu.Unlock()
	t.Cleanup(func() {
		s.mu.Lock()
		own.reserved = 0
		s.mu.Unlock()
		s.pool.give(n)
	})
}

// runsAloneEnv is the variable requireRunsAlone sets for the rest of a test. Nothing reads it:
// setting it through testing's Setenv is how a test shows that no other test runs beside it. No
// Dispatch process inherits it, since startDispatchProcessWith and the memory harness write out a
// process's whole environment.
const runsAloneEnv = "CMD_DISPATCH_TEST_RUNS_PROCESSES_AT_ONCE"

// requireRunsAlone answers why t can have other tests running beside it, or nil when it cannot:
// when neither t nor a test above it called t.Parallel. The check is testing's own for a test that
// changes the process: Setenv panics in a test that is parallel or under a parallel one, and makes
// a later t.Parallel in it panic, so the answer holds for the rest of the test.
func requireRunsAlone(t testing.TB) (refused any) {
	defer func() { refused = recover() }()
	t.Setenv(runsAloneEnv, "1")
	return nil
}

// slotPool hands out slots first come, first served: a taker that must wait queues, and each freed
// slot goes to the oldest taker, whole, once enough are free for it. A taker of two therefore
// waits only for the takers ahead of it. With a channel, each freed slot went to whichever taker of
// one won it, so a taker of two holding one of its two could wait out the whole run.
//
// Each slot a queued taker waits for is held by a running test that gives it back without waiting
// for another (dispatchSlots), so the oldest taker always gets its slots. A take of more slots than
// the pool has could never be served, and the pool refuses it at once (take).
type slotPool struct {
	mu         sync.Mutex
	size, free int
	queue      []*slotTaker
}

// slotTaker is one queued take: how many slots it needs, and the channel closed once it has them.
type slotTaker struct {
	n     int
	ready chan struct{}
}

// take waits until n slots are this caller's, behind every taker that queued before it, or answers
// at once why it cannot: n is more than the pool's slots.
func (p *slotPool) take(n int) error {
	if n > p.size {
		return fmt.Errorf("it needs %d process slots, and there are %d", n, p.size)
	}
	p.mu.Lock()
	if len(p.queue) == 0 && p.free >= n {
		p.free -= n
		p.mu.Unlock()
		return nil
	}
	taker := &slotTaker{n: n, ready: make(chan struct{})}
	p.queue = append(p.queue, taker)
	p.mu.Unlock()
	<-taker.ready
	return nil
}

// takeFree takes n slots now if n are free, and answers whether it did. It neither queues nor waits
// behind the queue. Only a test that already holds a slot calls it (processSlots.take), and such a
// test gives its slots back without waiting for any, so going ahead of the queued takers, who hold
// none, delays them but never stops them.
func (p *slotPool) takeFree(n int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.free < n {
		return false
	}
	p.free -= n
	return true
}

// give hands n slots back, to the queued takers in turn.
func (p *slotPool) give(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.free += n
	for len(p.queue) > 0 && p.free >= p.queue[0].n {
		p.free -= p.queue[0].n
		close(p.queue[0].ready)
		p.queue = p.queue[1:]
	}
}
