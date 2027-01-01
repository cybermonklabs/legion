package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/testwait/slotwait"
)

var dispatchSlots *processSlots

var fullMarginClocks sync.Map

type fullMarginClock struct {
	name     string
	mu       sync.Mutex
	spans    []fullMarginSpan
	children []fullMarginChild
}

type fullMarginSpan struct {
	phase      string
	start, end time.Time
}

type fullMarginChild struct {
	pid    int
	output func() string
}

func beginFullMarginClock(parent, leaf *testing.T) {
	clock := &fullMarginClock{name: leaf.Name()}
	fullMarginClocks.Store(leaf.Name(), clock)
	parent.Cleanup(func() {
		fullMarginClocks.Delete(leaf.Name())
		clock.write()
	})
}

func fullMarginClockOf(t testing.TB) *fullMarginClock {
	clock, _ := fullMarginClocks.Load(t.Name())
	trace, _ := clock.(*fullMarginClock)
	return trace
}

func (c *fullMarginClock) record(phase string, start, end time.Time) {
	if c == nil || start.IsZero() {
		return
	}
	c.mu.Lock()
	c.spans = append(c.spans, fullMarginSpan{phase: phase, start: start, end: end})
	c.mu.Unlock()
}

func (c *fullMarginClock) phase(phase string) func() {
	if c == nil {
		return func() {}
	}
	start := time.Now()
	return func() { c.record(phase, start, time.Now()) }
}

func (c *fullMarginClock) child(pid int, output func() string) {
	c.mu.Lock()
	c.children = append(c.children, fullMarginChild{pid: pid, output: output})
	c.mu.Unlock()
}

func (c *fullMarginClock) write() {
	c.mu.Lock()
	spans := append([]fullMarginSpan(nil), c.spans...)
	children := append([]fullMarginChild(nil), c.children...)
	c.mu.Unlock()
	for _, span := range spans {
		fmt.Fprintf(os.Stderr, "full-margin clock test=%q phase=%q edge=begin at=%s\n", c.name, span.phase, span.start.UTC().Format(time.RFC3339Nano))
		fmt.Fprintf(os.Stderr, "full-margin clock test=%q phase=%q edge=end at=%s elapsed=%s\n", c.name, span.phase, span.end.UTC().Format(time.RFC3339Nano), span.end.Sub(span.start))
	}
	for _, child := range children {
		for line := range strings.Lines(child.output()) {
			if _, marker, found := strings.Cut(line, fullMarginBootClockMessage+" "); found {
				fmt.Fprintf(os.Stderr, "full-margin clock test=%q pid=%d child %s %s\n", c.name, child.pid, fullMarginBootClockMessage, strings.TrimSpace(marker))
			}
		}
	}
}

func fullMarginPhase(t testing.TB, phase string) func() {
	return fullMarginClockOf(t).phase(phase)
}

type processSlots struct {
	pool   *slotPool
	mu     sync.Mutex
	byTest map[string]*testSlots
}

type testSlots struct{ reserved, inUse, held int }

func newProcessSlots(size int) *processSlots {
	return &processSlots{pool: &slotPool{size: size, free: size}, byTest: map[string]*testSlots{}}
}

func (s *processSlots) slotsOf(name string) *testSlots {
	slots := s.byTest[name]
	if slots == nil {
		slots = &testSlots{}
		s.byTest[name] = slots
	}
	return slots
}

func (s *processSlots) lineOf(name string) []*testSlots {
	line := []*testSlots{s.slotsOf(name)}
	for parent, cut := cutLast(name); cut; parent, cut = cutLast(parent) {
		if slots := s.byTest[parent]; slots != nil {
			line = append(line, slots)
		}
	}
	return line
}

func cutLast(name string) (parent string, cut bool) {
	at := strings.LastIndex(name, "/")
	if at < 0 {
		return name, false
	}
	return name[:at], true
}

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

func (s *processSlots) poolSlot(t testing.TB, running int) error {
	if running == 0 {
		return s.pool.take(t, 1)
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
	if err := s.pool.take(t, n); err != nil {
		if n > testlimits.MaxProcessesAtOnce {
			t.Fatalf("%s cannot reserve %d process slots: %v. These %d are more than "+
				"testlimits.MaxProcessesAtOnce, %d. Every CI lane's Postgres is sized from that "+
				"constant: raise it, so the lanes grow with it", name, n, err, n, testlimits.MaxProcessesAtOnce)
		}
		t.Fatalf("%s cannot reserve %d process slots: %v. This binary's take of the test connection budget "+
			"lowered testlimits.MaxProcessesAtOnce's %d to %d: testlimits.FewestProcesses must cover "+
			"these %d", name, n, err, testlimits.MaxProcessesAtOnce, s.pool.size, n)
	}
	own := line[0]
	s.mu.Lock()
	own.reserved += n
	s.mu.Unlock()
	endHold := fullMarginPhase(t, "two-process reservation held")
	t.Cleanup(func() {
		s.mu.Lock()
		own.reserved = 0
		s.mu.Unlock()
		s.pool.give(n)
		endHold()
	})
}

const runsAloneEnv = "CMD_DISPATCH_TEST_RUNS_PROCESSES_AT_ONCE"

func requireRunsAlone(t testing.TB) (refused any) {
	defer func() { refused = recover() }()
	t.Setenv(runsAloneEnv, "1")
	return nil
}

type slotPool struct {
	mu         sync.Mutex
	size, free int
	queue      []*slotTaker
}

type slotTaker struct {
	n     int
	ready chan struct{}
}

func (p *slotPool) take(t testing.TB, n int) error {
	if trace := fullMarginClockOf(t); trace != nil {
		start := time.Now()
		defer func() { trace.record(fmt.Sprintf("wait for %d process slots", n), start, time.Now()) }()
	}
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
	slotwait.ForSlot(t, func() { <-taker.ready })
	return nil
}

func (p *slotPool) takeFree(n int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.free < n {
		return false
	}
	p.free -= n
	return true
}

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
