package supervise

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type placedStore struct {
	*memStore
	tree atomic.Pointer[string]
}

func (s *placedStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	if tree := s.tree.Load(); tree != nil {
		c.Tree = *tree
	}
	return s.memStore.AdmitClaim(ctx, c)
}

func movedHarness(t *testing.T, names string) (*harness, RequestEnd) {
	t.Helper()
	h := newBareHarness(t)
	placed := &placedStore{memStore: h.store}
	h.deps.Store = placed
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	late := RequestEnd{Claim: h.token, Reason: "the tree its issue left lingers", CutsTurn: true}
	seen := h.m.Starts()
	if names == "its tree" {
		late.Tree = h.claim().Tree
	} else {
		late.Starts = &seen
	}
	h.must(RequestEnd{Claim: h.token, Reason: "another stop ended the run first"})
	h.wantState(StateQueued)
	if names == "no start, after a restart of the daemon" {
		h.restart()
		if seen = h.m.Starts(); seen != 0 {
			t.Fatalf("a machine that has begun no start counts %d, want 0", seen)
		}
	}
	moved := "LEGION-300"
	placed.tree.Store(&moved)
	return h, late
}

func TestAnEndDecidedInATreeTheClaimLeftEndsNothing(t *testing.T) {
	t.Parallel()
	for names, want := range map[string]error{"its tree": nil, "its start": ErrStartedSince, "no start, after a restart of the daemon": ErrStartedSince} {
		t.Run("the end names "+names, func(t *testing.T) { lateEndEndsNothing(t, names, want) })
	}
	t.Run("an end decided in the claim's own tree cuts its turn off", func(t *testing.T) {
		t.Parallel()
		h, late := movedHarness(t, "its tree")
		h.reach(StateWorking)
		late.Tree = "LEGION-300"
		if err := h.m.Handle(h.ctx, late); err != nil {
			t.Fatalf("the end = %v, want it done", err)
		}
		h.wantState(StateQueued)
	})
}

func lateEndEndsNothing(t *testing.T, names string, want error) {
	t.Run("the claim is in a turn in its new tree", func(t *testing.T) {
		t.Parallel()
		h, late := movedHarness(t, names)
		h.reach(StateWorking)
		ends := len(h.calls("Stop")) + len(h.calls("Release"))
		if err := h.m.Handle(h.ctx, late); !errors.Is(err, want) {
			t.Fatalf("the late end = %v, want %v", err, want)
		}
		if c := h.claim(); c.State != StateWorking || c.Generation != 2 || c.Tree != "LEGION-300" || len(h.calls("Stop"))+len(h.calls("Release")) != ends {
			t.Fatalf("the claim is %s at generation %d in tree %s after %d more stops or releases, want its turn at generation 2 in LEGION-300 going on",
				c.State, c.Generation, c.Tree, len(h.calls("Stop"))+len(h.calls("Release"))-ends)
		}
	})
	t.Run("the claim's start in its new tree is in flight", func(t *testing.T) {
		t.Parallel()
		h, late := movedHarness(t, names)
		started, cut, release := make(chan struct{}), make(chan error, 1), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		t.Cleanup(finish)
		hold := func(ctx context.Context) error {
			close(started)
			select {
			case <-ctx.Done():
				cut <- context.Cause(ctx)
				return ctx.Err()
			case <-release:
				return nil
			}
		}
		h.rt.OnSpawn, h.rt.OnResume = hold, hold
		spawned := make(chan error, 1)
		go func() { spawned <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
		testwait.ReceiveWithin(t, helperWait(t), "the start in the new tree at the runtime", "the spawn must reach the runtime", started)
		ended := make(chan error, 1)
		go func() { ended <- h.m.Handle(h.ctx, late) }()
		select {
		case cause := <-cut:
			t.Fatalf("the late end cut the start in the new tree short (%v)", cause)
		case err := <-ended:
			if !errors.Is(err, want) {
				t.Fatalf("the late end = %v, want %v", err, want)
			}
		case <-time.After(helperWait(t)):
			t.Fatal("the late end neither ended nor cut the start in flight")
		}
		finish()
		if err := testwait.ReceiveWithin(t, helperWait(t), "the start in the new tree", "the runtime was released", spawned); err != nil {
			t.Fatalf("the start in the new tree = %v, want it run to its end", err)
		}
		if c := h.claim(); c.State != StateLaunching || c.Tree != "LEGION-300" || c.Generation != 2 {
			t.Fatalf("the claim is %s at generation %d in tree %s, want it launching at generation 2 in LEGION-300", c.State, c.Generation, c.Tree)
		}
	})
}

// TestAnEndThatCutAStartEndsNoStartThatFollowed lets another end take the claim's lock after a late end has cut the
// start in flight in the old tree, and starts the claim in its new tree, before the late end takes the lock.
func TestAnEndThatCutAStartEndsNoStartThatFollowed(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(h *harness) error{
		"a task launch": func(h *harness) error { return h.m.StartTaskProcess(h.ctx, "", EndsWithIssue, nil) },
		"a start row":   func(h *harness) error { return h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const newTree = "LEGION-300"
			h := newBareHarness(t)
			placed := &placedStore{memStore: h.store}
			h.deps.Store = placed
			var armed atomic.Bool
			started, spawned := make(chan struct{}), make(chan error, 1)
			ends := 0
			h.deps.AfterStartCut = func(context.Context, RequestEnd) {
				if !armed.CompareAndSwap(true, false) {
					return
				}
				if err := testwait.ReceiveWithin(t, helperWait(t), "the start in the old tree", "its cut must end it", spawned); err == nil {
					t.Error("the start in the old tree ran to its end, want it cut")
				}
				h.must(RequestEnd{Claim: h.token, Reason: "another stop ended the run first"})
				tree := newTree
				placed.tree.Store(&tree)
				h.rt.OnSpawn = nil
				if err := h.m.Retree(h.ctx, newTree); err != nil {
					t.Errorf("re-point the claim to its new tree: %v", err)
				}
				if err := start(h); err != nil {
					t.Errorf("start the claim in its new tree: %v", err)
				}
				h.reach(StateWorking)
				ends = len(h.calls("Stop")) + len(h.calls("Release"))
			}
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())
			h.rt.OnSpawn = func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
			go func() { spawned <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
			testwait.ReceiveWithin(t, helperWait(t), "the start in the old tree at the runtime", "the spawn must reach the runtime", started)
			armed.Store(true)
			seen := h.m.Starts()
			err := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: "the stop was decided in the old tree", CutsTurn: true, Starts: &seen})
			if armed.Load() {
				t.Fatalf("the late end (%v) cut no start, so this test shows nothing", err)
			}
			if !errors.Is(err, ErrStartedSince) {
				t.Fatalf("the late end = %v, want ErrStartedSince", err)
			}
			if c := h.claim(); c.State != StateWorking || c.Tree != newTree || len(h.calls("Stop"))+len(h.calls("Release")) != ends {
				t.Fatalf("the claim is %s at generation %d in tree %s after %d more stops or releases, want its turn in %s going on",
					c.State, c.Generation, c.Tree, len(h.calls("Stop"))+len(h.calls("Release"))-ends, newTree)
			}
		})
	}
}
