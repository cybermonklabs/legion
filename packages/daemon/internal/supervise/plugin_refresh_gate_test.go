package supervise

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type refreshAsks struct {
	asked    int
	granted  int
	released int
}

type fakeAdmitter struct {
	mu          sync.Mutex
	refuse      bool
	asks        refreshAsks
	corrections []int
}

func newFakeAdmitter() *fakeAdmitter { return &fakeAdmitter{} }

var _ RefreshAdmitter = (*fakeAdmitter)(nil)

func (g *fakeAdmitter) Admit() *RefreshCredit {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asks.asked++
	if g.refuse {
		return nil
	}
	g.asks.granted++
	return &RefreshCredit{
		doRelease: func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.asks.released++
		},
	}
}

func (g *fakeAdmitter) Correct(waiting int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.corrections = append(g.corrections, waiting)
}

func (g *fakeAdmitter) refusing(refuse bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = refuse
}

func (g *fakeAdmitter) counted() refreshAsks {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asks
}

func (g *fakeAdmitter) wantAsks(t *testing.T, why string, want refreshAsks) {
	t.Helper()
	if got := g.counted(); got != want {
		t.Fatalf("%s: the gate was asked %+v, want %+v", why, got, want)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.corrections) != 0 {
		t.Fatalf("%s: a machine corrected the gate with %v, want no correction: that is the sweep's own call", why, g.corrections)
	}
}

func gatedHarness(t *testing.T, rate int) (*harness, *fakeAdmitter) {
	t.Helper()
	gate := newFakeAdmitter()
	return pacedHarness(t, rate, func(d *Deps) { d.RefreshGate = gate }), gate
}

func (h *harness) refreshPass(gate *fakeAdmitter, trigger string) bool {
	h.t.Helper()
	credit := gate.Admit()
	if credit == nil {
		return false
	}
	h.must(StalePlugin{Claim: h.token, Trigger: trigger, Credit: credit})
	return true
}

func (h *harness) mustRefreshPass(gate *fakeAdmitter, trigger string) {
	h.t.Helper()
	if !h.refreshPass(gate, trigger) {
		h.t.Fatalf("the %s pass was refused its credit, want it granted", trigger)
	}
}

type cleanupReservedAfterFirstCheckStore struct {
	*memStore
	answered int
}

func (s *cleanupReservedAfterFirstCheckStore) CheckLaunch(ctx context.Context, c Claim) error {
	s.answered++
	if s.answered > 1 {
		return treelifecycle.ErrCleanupReserved
	}
	return s.memStore.CheckLaunch(ctx, c)
}

func (h *harness) taskTheAgentTook() string {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
	p := h.pending()
	if p.DeliveredAt.IsZero() {
		h.t.Fatalf("the task is %+v, want it prompted and acknowledged: a task the daemon held back is settled by the turn that ends", p)
	}
	return p.ID
}

func (h *harness) turnEndsWithItsResultToCome(sent string) {
	h.t.Helper()
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent})
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.pending(); p.ID != sent || p.ConfirmedAt.IsZero() {
		h.t.Fatalf("the task after the turn ended is %+v, want %s still confirmed: the prompt's result decides whose turn that was", p, sent)
	}
}

func (h *harness) wantTakeBackRefused(gate *fakeAdmitter, kept runtime.Locator, why string) {
	h.t.Helper()
	h.wantState(StateIdle)
	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	if got := h.claim(); got.Locator == nil || *got.Locator != kept {
		h.t.Fatalf("%s: the claim records %+v, want the process it still runs, %+v", why, got.Locator, kept)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		h.t.Fatalf("%s: the claim holds %+v, want the task still confirmed: the take-back's write did not land", why, p)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		h.t.Fatalf("%s: the claim names wake %+v, want none", why, held)
	}
	gate.wantAsks(h.t, why, refreshAsks{asked: 1, granted: 1, released: 1})

	h.store.fail("PutDelivery", nil)
	h.observe(runtime.StaleAddress)

	h.wantWaitingWake(WakeLaunch)
	gate.wantAsks(h.t, "the uncredited post after "+why, refreshAsks{asked: 2, granted: 2, released: 1})
}
