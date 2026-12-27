package sandbox

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type settleReads struct {
	calls          int
	busy           error
	own, earlier   runtime.ActState
	ownErr, earErr error
	writes         []action
}

func (reads *settleReads) settle(g *rig, pod string) func(context.Context, runtime.ActRead) error {
	return func(ctx context.Context, read runtime.ActRead) error {
		reads.calls++
		reads.writes = g.writes()
		_, _, reads.busy = readAct(g, pod)
		reads.own, reads.ownErr = read(ctx, runtime.PodAct(pod))
		reads.earlier, reads.earErr = read(ctx, runtime.PodAct("uid-an-earlier-pod"))
		return nil
	}
}

func (reads *settleReads) want(t *testing.T) {
	t.Helper()
	if reads.calls != 1 {
		t.Fatalf("the settle hook ran %d times, want once", reads.calls)
	}
	if !errors.Is(reads.busy, runtime.ErrTurnBusy) {
		t.Errorf("ReadAct inside the settle hook answered %v, want ErrTurnBusy: the hook runs under the pod's launch turn", reads.busy)
	}
	if reads.ownErr != nil || reads.own != runtime.ActNotMade {
		t.Errorf("the hook's read of the act on the Sandbox's own pod = %d, %v; want it not made", reads.own, reads.ownErr)
	}
	if reads.earErr != nil || reads.earlier != runtime.ActMade {
		t.Errorf("the hook's read of the act on an earlier pod = %d, %v; want it made", reads.earlier, reads.earErr)
	}
	if len(reads.writes) != 0 {
		t.Errorf("the runtime had written %v when it ran the settle hook, want nothing: the hook comes before the first write", reads.writes)
	}
}

func TestSuspendIssueRunsItsSettleUnderThePodsLaunchTurnBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	t.Run("the hook reads each act under the turn, and the delete goes on", func(t *testing.T) {
		g := newRig(t, nil)
		g.issueLaunchers(workerToken)
		loc := g.spawn(workerSpec(t))
		var reads settleReads
		g.clearActions()
		if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorized, reads.settle(g, loc.Sandbox.PodUID)); err != nil {
			t.Fatalf("SuspendIssue: %v", err)
		}
		reads.want(t)
		if s := g.sandbox(loc.Sandbox.Name); s != nil {
			t.Fatalf("after the suspension the API holds the Sandbox %+v, want it deleted", s)
		}
	})
	t.Run("a hook that refuses ends the suspension before any write", func(t *testing.T) {
		g := newRig(t, nil)
		g.issueLaunchers(workerToken)
		loc := g.spawn(workerSpec(t))
		before := g.sandbox(loc.Sandbox.Name)
		refused := errors.New("the runtime cannot say whether the recorded replacement of its pod was made")
		g.clearActions()
		err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorized, func(context.Context, runtime.ActRead) error { return refused })
		if !errors.Is(err, refused) {
			t.Fatalf("SuspendIssue = %v, want the settle hook's error", err)
		}
		if writes := g.writes(); len(writes) != 0 {
			t.Fatalf("the suspension wrote %v after its settle hook refused, want nothing", writes)
		}
		if after := g.sandbox(loc.Sandbox.Name); !reflect.DeepEqual(after, before) {
			t.Fatalf("after the refused suspension the API holds the Sandbox %+v, want it unchanged, %+v", after, before)
		}
	})
	t.Run("control: a suspension with no hook deletes the Sandbox", func(t *testing.T) {
		g := newRig(t, nil)
		g.issueLaunchers(workerToken)
		loc := g.spawn(workerSpec(t))
		if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorized); err != nil {
			t.Fatalf("SuspendIssue: %v", err)
		}
		if s := g.sandbox(loc.Sandbox.Name); s != nil {
			t.Fatalf("after the suspension the API holds the Sandbox %+v, want it deleted", s)
		}
	})
}

func TestALaunchTheProjectReleaseRefusesAfterRoundPodEndsLeavesItsPodForTheSettle(t *testing.T) {
	t.Parallel()
	var asked []roundAsk
	var ended []roundEnded
	held := &atomic.Bool{}
	g := newRig(t, nil, withRoundPodTook(&ended, func() int { return 0 }), withOptions(func(o *Options) {
		o.ProjectReleaseHolds = held.Load
		o.RoundPodEnds = func(_ context.Context, token claim.Token, podUID string, _ ghrepo.Repository) (bool, error) {
			asked = append(asked, roundAsk{token: token, pod: podUID})
			held.Store(true)
			return true, nil
		}
	}))
	loc := g.spawn(workerSpec(t))
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	g.clearActions()
	_, err := g.r.Resume(g.ctx, &loc, spec)
	wantReleased(t, g, "the launch the mark refused after RoundPodEnds answered yes", err)
	if want := []roundAsk{{token: workerToken, pod: loc.Sandbox.PodUID}}; !slices.Equal(asked, want) {
		t.Fatalf("the launch asked RoundPodEnds %+v, want %+v", asked, want)
	}
	if len(ended) != 1 || ended[0].pod != loc.Sandbox.PodUID || !errors.Is(ended[0].failed, runtime.ErrProjectReleased) {
		t.Fatalf("the launch told the ends %+v, want one, of pod %s and refused by the release", ended, loc.Sandbox.PodUID)
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() != modeRunning {
		t.Fatalf("the refused launch left the Sandbox %+v, want it running its pod", s)
	}
	var reads settleReads
	g.clearActions()
	if err := g.r.SuspendIssue(g.ctx, testTree, testTree, authorized, reads.settle(g, loc.Sandbox.PodUID)); err != nil {
		t.Fatalf("the release's SuspendIssue: %v", err)
	}
	reads.want(t)
	if s := g.sandbox(loc.Sandbox.Name); s != nil {
		t.Fatalf("after the release's delete the API holds the Sandbox %+v, want it deleted", s)
	}
}
