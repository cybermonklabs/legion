package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testwait/slotwait"
)

var dispatchSlots *processSlots

type processSlots struct {
	pool   *slotPool
	mu     sync.Mutex
	byTest map[string]*testSlots
	made   sync.Map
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

func (s *processSlots) reserve(t testing.TB, n int) (release func()) {
	t.Helper()
	name := t.Name()
	if holding := s.heldBy(name); holding > 0 {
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
	s.mu.Lock()
	own := s.slotsOf(name)
	own.reserved += n
	s.mu.Unlock()
	return s.releaseLater(t, func() { own.reserved -= n }, n)
}

func (s *processSlots) openTemplate(t testing.TB, built storetest.Built) *store.Store {
	t.Helper()
	if _, made := s.made.Load(built.Key); !made && s.heldBy(t.Name()) == 0 {
		defer s.reserve(t, 1)()
	}
	database := storetest.OpenBuilt(t, built)
	s.made.Store(built.Key, true)
	return database
}

func (s *processSlots) heldBy(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := 0
	for _, slots := range s.lineOf(name) {
		held += slots.reserved + slots.held
	}
	return held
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

func TestATestTakesItsProcessSlotBeforeItMakesATemplate(t *testing.T) {
	t.Parallel()
	slots := newProcessSlots(2)
	making := make(chan struct{})
	var maker sync.WaitGroup
	defer maker.Wait()
	maker.Go(func() {
		t.Run("maker", func(t *testing.T) {
			slots.openTemplate(t, storetest.Built{Key: "process slots", From: storetest.Template1, Build: func(context.Context, string) error {
				close(making)
				testwait.Eventually(t, "the other test asks for its slots", func() bool {
					slots.pool.mu.Lock()
					defer slots.pool.mu.Unlock()
					return slots.pool.free == 0 || len(slots.pool.queue) > 0
				})
				slots.take(t)()
				return nil
			}})
		})
	})
	t.Run("holder", func(t *testing.T) {
		testwait.Receive(t, "the start of the template", making)
		slots.reserve(t, 2)
		slots.openTemplate(t, storetest.Built{Key: "process slots", From: storetest.Template1})
	})
}

func TestATestThatOpensAMadeTemplateWaitsForNoProcessSlot(t *testing.T) {
	t.Parallel()
	slots := newProcessSlots(1)
	template := storetest.Built{Key: "process slots, made", From: storetest.Template1, Build: func(context.Context, string) error { return nil }}
	slots.openTemplate(t, template)
	slots.pool = &slotPool{}
	slots.openTemplate(t, template)
}
