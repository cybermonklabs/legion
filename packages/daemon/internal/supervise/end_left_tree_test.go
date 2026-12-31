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

func movedHarness(t *testing.T) (*harness, RequestEnd) {
	t.Helper()
	h := newBareHarness(t)
	placed := &placedStore{memStore: h.store}
	h.deps.Store = placed
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateIdle)
	late := RequestEnd{Reason: "the tree its issue left lingers", CutsTurn: true}.Of(h.claim())
	h.must(RequestEnd{Claim: h.token, Reason: "another stop ended the run first"})
	h.wantState(StateQueued)
	moved := "LEGION-300"
	placed.tree.Store(&moved)
	return h, late
}

func TestAnEndDecidedInATreeTheClaimLeftEndsNothing(t *testing.T) {
	t.Parallel()
	t.Run("the claim is in a turn in its new tree", func(t *testing.T) {
		t.Parallel()
		h, late := movedHarness(t)
		h.reach(StateWorking)
		ends := len(h.calls("Stop")) + len(h.calls("Release"))
		if err := h.m.Handle(h.ctx, late); !errors.Is(err, ErrEndOutdated) {
			t.Fatalf("the late end = %v, want it refused as outdated (%v), with nothing ended", err, ErrEndOutdated)
		}
		if c := h.claim(); c.State != StateWorking || c.Generation != 2 || c.Tree != "LEGION-300" || len(h.calls("Stop"))+len(h.calls("Release")) != ends {
			t.Fatalf("the claim is %s at generation %d in tree %s after %d more stops or releases, want its turn at generation 2 in LEGION-300 going on",
				c.State, c.Generation, c.Tree, len(h.calls("Stop"))+len(h.calls("Release"))-ends)
		}
	})
	t.Run("the claim's start in its new tree is in flight", func(t *testing.T) {
		t.Parallel()
		h, late := movedHarness(t)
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
		if tree := h.m.Published().Tree; tree != late.run.tree {
			t.Fatalf("the published claim is in tree %s while its start is in flight, want the old tree %s: this case proves the check on the start itself", tree, late.run.tree)
		}
		ended := make(chan error, 1)
		go func() { ended <- h.m.Handle(h.ctx, late) }()
		select {
		case cause := <-cut:
			t.Fatalf("the late end cut the start in the new tree short (%v)", cause)
		case err := <-ended:
			if !errors.Is(err, ErrEndOutdated) {
				t.Fatalf("the late end = %v, want it refused as outdated (%v), with nothing ended", err, ErrEndOutdated)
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
	t.Run("an end decided in the claim's own tree cuts its turn off", func(t *testing.T) {
		t.Parallel()
		h, late := movedHarness(t)
		h.reach(StateWorking)
		late = RequestEnd{Reason: late.Reason, CutsTurn: true}.Of(h.claim())
		if err := h.m.Handle(h.ctx, late); err != nil {
			t.Fatalf("the end = %v, want it done", err)
		}
		h.wantState(StateQueued)
	})
}
