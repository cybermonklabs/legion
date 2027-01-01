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

// decidedEnd is an end a sender decides on now, naming what it read of the claim's run.
func decidedEnd(h *harness, reason string) RequestEnd {
	issue := h.m.Published().Issue
	return RequestEnd{Claim: h.token, Reason: reason, CutsTurn: true}.Seen(issue, h.m.RunSeen(issue))
}

// startFor records a start row of issue at row on the claim, as a start of issue that names the claim a team shares.
func startFor(ctx context.Context, h *harness, issue string, row int64) error {
	return h.m.StartedFor(ctx, issue, row, nil)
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
	h.reach(StateReady)
	late := decidedEnd(h, "the tree its issue left lingers")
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
		late = decidedEnd(h, late.Reason)
		if err := h.m.Handle(h.ctx, late); err != nil {
			t.Fatalf("the end = %v, want it done", err)
		}
		h.wantState(StateQueued)
	})
}

// TestAStartOfAnotherIssueOnASharedClaimLeavesTheEndOfItsOwnIssue lets a start of another issue, one that names the
// claim a team shares, reach the claim between an end's first checks and its cut. That start is no later run of the
// end's issue, so the end still ends the run it was decided on.
func TestAStartOfAnotherIssueOnASharedClaimLeavesTheEndOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	const otherIssue = "LEGION-301"
	h := newBareHarness(t)
	var armed atomic.Bool
	h.deps.BeforeStartCut = func(ctx context.Context, _ RequestEnd) {
		if armed.CompareAndSwap(true, false) {
			if err := startFor(ctx, h, otherIssue, 1000); err != nil {
				t.Errorf("record the start of %s on the shared claim: %v", otherIssue, err)
			}
		}
	}
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	late := decidedEnd(h, "the stop of the claim's own issue")
	stops := len(h.calls("Stop"))
	armed.Store(true)
	err := h.m.Handle(h.ctx, late)
	if armed.Load() {
		t.Fatalf("the end (%v) never came between its first checks and its cut, so this test shows nothing", err)
	}
	if c := h.claim(); err != nil || !c.RunsNothing() || len(h.calls("Stop")) == stops {
		t.Fatalf("the end after a start of %s on the shared claim = %v, with the claim %s after %d more stops; want it done and the run ended",
			otherIssue, err, c.State, len(h.calls("Stop"))-stops)
	}
}

// TestAnEndDecidedAfterATaskLaunchBeganCutsItAtOnce decides an end after a task launch of the claim began and before
// the launch reached the runtime. The launch is the run the end was decided on, so the end cuts it and ends the
// claim at once, with no wait and no second look. The runtime answers a cut launch as the real one does, with the
// cut, so the launch starts no process.
func TestAnEndDecidedAfterATaskLaunchBeganCutsItAtOnce(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	held, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var armed atomic.Bool
	h.deps.BeforeProcessStart = func(ctx context.Context, _ Claim) {
		if armed.CompareAndSwap(true, false) {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(RequestEnd{Claim: h.token, Reason: "the run before the launch ends"})
	h.wantState(StateQueued)
	h.rt.OnSpawn = func(ctx context.Context) error { return ctx.Err() }
	h.rt.OnResume = h.rt.OnSpawn
	armed.Store(true)
	launched := make(chan error, 1)
	go func() { launched <- h.m.StartTaskProcess(h.ctx, "", EndsWithIssue, nil) }()
	testwait.ReceiveWithin(t, helperWait(t), "the task launch before its process start", "the launch must begin", held)
	late := decidedEnd(h, "the stop was decided after the launch began")
	ended := make(chan error, 1)
	go func() { ended <- h.m.Handle(h.ctx, late) }()
	var err error
	select {
	case err = <-ended:
	case <-time.After(helperWait(t)):
		t.Fatal("the end neither answered nor cut the launch")
	}
	letGo()
	launchErr := testwait.ReceiveWithin(t, helperWait(t), "the task launch", "the launch was let go", launched)
	if c := h.claim(); err != nil || !errors.Is(launchErr, context.Canceled) || !c.RunsNothing() || c.Locator != nil {
		t.Fatalf("the end decided after the launch began = %v, the launch = %v, with the claim %s at %v; want the end done, the launch cut and the claim running nothing",
			err, launchErr, c.State, c.Locator)
	}
}

// TestAnEndThatCutAStartEndsNoStartThatFollowed lets another end take the claim's lock after an end has cut the start
// in flight, and starts the claim again in the same tree, before that end takes the lock. The start that followed is
// a later run than the one the end was decided on, so the end ends nothing of it.
func TestAnEndThatCutAStartEndsNoStartThatFollowed(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	var armed atomic.Bool
	started, spawned := make(chan struct{}), make(chan error, 1)
	ends := 0
	h.deps.AfterStartCut = func(context.Context, RequestEnd) {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		if err := testwait.ReceiveWithin(t, helperWait(t), "the start the end cut", "its cut must end it", spawned); err == nil {
			t.Error("the start the end cut ran to its end, want it cut")
		}
		h.must(RequestEnd{Claim: h.token, Reason: "another stop ended the run first"})
		h.rt.OnSpawn = nil
		if err := h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}); err != nil {
			t.Errorf("start the claim again: %v", err)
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
	testwait.ReceiveWithin(t, helperWait(t), "the start at the runtime", "the spawn must reach the runtime", started)
	late := decidedEnd(h, "the stop was decided on the start in flight")
	armed.Store(true)
	err := h.m.Handle(h.ctx, late)
	if armed.Load() {
		t.Fatalf("the end (%v) cut no start, so this test shows nothing", err)
	}
	if c := h.claim(); !errors.Is(err, ErrEndOutdated) || c.State != StateWorking || len(h.calls("Stop"))+len(h.calls("Release")) != ends {
		t.Fatalf("the end = %v, with the claim %s at generation %d after %d more stops or releases; want it refused as outdated (%v) and the turn of the start that followed going on",
			err, c.State, c.Generation, len(h.calls("Stop"))+len(h.calls("Release"))-ends, ErrEndOutdated)
	}
}

// TestAStopDecidedAfterAStartRowEndsTheLaunchThatRowStarted records a start row on a claim that runs nothing, decides
// an end after that row, and then launches the claim, as the start row's spawn does. The launch begins no run of its
// own: it is the launch the start row's run owes. So the end, decided on that run, ends the launched process.
func TestAStopDecidedAfterAStartRowEndsTheLaunchThatRowStarted(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	if err := startFor(h.ctx, h, h.m.Published().Issue, 1000); err != nil {
		t.Fatalf("record the start row: %v", err)
	}
	decided := decidedEnd(h, "the stop was decided after the start row")
	h.reach(StateReady)
	stops := len(h.calls("Stop"))
	err := h.m.Handle(h.ctx, decided)
	if c := h.claim(); err != nil || !c.RunsNothing() || len(h.calls("Stop")) == stops {
		t.Fatalf("the end decided after the start row = %v, with the claim %s after %d more stops; want it done and the launch the row started ended",
			err, c.State, len(h.calls("Stop"))-stops)
	}
}
