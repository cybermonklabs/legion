package sandbox

import (
	"context"
	"errors"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var errApplyRefused = errors.New("the caller's transaction refused")

func TestACheckedReplacementMarksInsideApplyWhileTheTurnIsHeld(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.connectEveryRole(name)
	launched := make(chan error, 1)
	var beforeMark, afterMark string
	var heldInApply bool
	var launchWroteInApply []action
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, "", func(ctx context.Context, write func() error, _ bool) error {
		beforeMark = g.sandbox(name).Annotations[roundDisplacedAnnotation]
		if err := write(); err != nil {
			return err
		}
		afterMark = g.sandbox(name).Annotations[roundDisplacedAnnotation]
		_, free := g.r.tryLockPod(name)
		heldInApply = !free
		g.clearActions()
		header := make(chan string, 1)
		go func() {
			header <- goroutineHeader()
			_, err := g.r.Resume(g.ctx, &loc, testerResume(t))
			launched <- err
		}()
		resuming := testwait.Receive(t, "the launch into the Sandbox to start", header)
		testwait.Eventually(t, "the launch into the Sandbox to wait for the pod's launch turn, or to write or end", func() bool {
			return len(launched) > 0 || len(g.writes()) > 0 || waitsForItsPodsTurn(resuming)
		})
		launchWroteInApply = g.writes()
		return nil
	})
	if err != nil || mark != runtime.Marked {
		t.Fatalf("the checked replacement = %s, %v; want %s", mark, err, runtime.Marked)
	}
	if beforeMark != "" || afterMark != recorded {
		t.Fatalf("the round mark named %q before the mark and %q after it, want none and then %s", beforeMark, afterMark, recorded)
	}
	if !heldInApply {
		t.Fatal("the pod's launch turn was free inside apply, want it held from before apply until apply returns")
	}
	if len(launchWroteInApply) > 0 {
		t.Fatalf("a launch into the Sandbox wrote %v while apply ran, want it waiting for the turn", launchWroteInApply)
	}
	select {
	case err := <-launched:
		if err != nil {
			t.Fatalf("the launch that waited for the turn: %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("the launch that waited for the turn never ended")
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch after the checked replacement asked to evict %v, want exactly the recorded pod %s", evicted, recorded)
	}
}

func TestACheckedReplacementWhoseApplyMarksNothingWritesNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer error
		want   runtime.RoundMark
	}{
		"apply declines": {want: runtime.Declined},
		"apply fails":    {answer: errApplyRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			g.clearActions()
			stops := stopsSent(g, workerToken)
			mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, "", func(context.Context, func() error, bool) error {
				return tc.answer
			})
			if mark != tc.want || !errors.Is(err, tc.answer) || (tc.answer == nil && err != nil) {
				t.Fatalf("the checked replacement = %s, %v; want %s, %v", mark, err, tc.want, tc.answer)
			}
			if wrote := sandboxWrites(g, loc.Sandbox.Name); len(wrote) > 0 {
				t.Fatalf("the checked replacement wrote %v, want nothing", wrote)
			}
			if sent := stopsSent(g, workerToken); sent != stops {
				t.Fatalf("the checked replacement sent %d stops, want none: no mark was written", sent-stops)
			}
			if named := g.sandbox(loc.Sandbox.Name).Annotations[roundDisplacedAnnotation]; named != "" {
				t.Fatalf("the Sandbox's round mark names %q, want none", named)
			}
		})
	}
}

func TestACheckedReplacementsMarkWritesAtMostOnce(t *testing.T) {
	t.Parallel()
	t.Run("a second call", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.connectEveryRole(loc.Sandbox.Name)
		g.clearActions()
		var second error
		mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, "", func(_ context.Context, write func() error, _ bool) error {
			if err := write(); err != nil {
				return err
			}
			second = write()
			return nil
		})
		if err != nil || mark != runtime.Marked {
			t.Fatalf("the checked replacement = %s, %v; want %s", mark, err, runtime.Marked)
		}
		if !errors.Is(second, runtime.ErrMarkSpent) {
			t.Fatalf("the second mark = %v, want %v", second, runtime.ErrMarkSpent)
		}
		if wrote := sandboxWrites(g, loc.Sandbox.Name); len(wrote) != 1 {
			t.Fatalf("the checked replacement wrote %v to the Sandbox, want the one mark", wrote)
		}
	})
	t.Run("a call after apply returned", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.clearActions()
		var kept func() error
		mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, "", func(_ context.Context, write func() error, _ bool) error {
			kept = write
			return nil
		})
		if err != nil || mark != runtime.Declined {
			t.Fatalf("the checked replacement = %s, %v; want %s", mark, err, runtime.Declined)
		}
		if late := kept(); !errors.Is(late, runtime.ErrMarkSpent) {
			t.Fatalf("the mark called after apply returned = %v, want %v", late, runtime.ErrMarkSpent)
		}
		if wrote := sandboxWrites(g, loc.Sandbox.Name); len(wrote) > 0 {
			t.Fatalf("the late mark wrote %v, want nothing", wrote)
		}
	})
}

func TestACheckedReplacementWhoseApplyFailsAfterItsMarkIsMarkedAndStopsTheRoles(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	stops := stopsSent(g, workerToken)
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, "", func(_ context.Context, write func() error, _ bool) error {
		if err := write(); err != nil {
			return err
		}
		return errApplyRefused
	})
	if mark != runtime.Marked || !errors.Is(err, errApplyRefused) {
		t.Fatalf("the checked replacement whose apply failed after its mark = %s, %v; want %s with the apply's error", mark, err, runtime.Marked)
	}
	if named := g.sandbox(loc.Sandbox.Name).Annotations[roundDisplacedAnnotation]; named != loc.Sandbox.PodUID {
		t.Fatalf("the Sandbox's round mark names %q, want %s: the mark is the decision", named, loc.Sandbox.PodUID)
	}
	if sent := stopsSent(g, workerToken); sent == stops {
		t.Fatal("the checked replacement sent no stop, want the roles of the marked pod stopped")
	}
}

func TestACheckedReplacementOfAPodGoneOrAlreadyMarkedCallsNoApply(t *testing.T) {
	t.Parallel()
	for name, setUp := range map[string]func(t *testing.T, g *rig, loc runtime.Locator){
		"already marked": func(t *testing.T, g *rig, loc runtime.Locator) {
			g.connectEveryRole(loc.Sandbox.Name)
			if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, stillDue); err != nil {
				t.Fatal(err)
			}
			g.eventually("the store to see the round's mark", func() bool {
				s, err := g.r.storedSandbox(loc.Sandbox.Name)
				return err == nil && s != nil && s.Annotations[roundDisplacedAnnotation] == loc.Sandbox.PodUID
			})
		},
		"gone": func(t *testing.T, g *rig, loc runtime.Locator) {
			if _, err := g.r.suspend(g.ctx, g.sandbox(loc.Sandbox.Name)); err != nil {
				t.Fatal(err)
			}
			g.eventually("the store to see the Sandbox suspended", func() bool {
				s, err := g.r.storedSandbox(loc.Sandbox.Name)
				return err == nil && s != nil && s.mode() == modeSuspended
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			setUp(t, g, loc)
			g.clearActions()
			applied := 0
			mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, "", func(_ context.Context, write func() error, _ bool) error {
				applied++
				return write()
			})
			want := map[string]runtime.RoundMark{"already marked": runtime.AlreadyMarked, "gone": runtime.PodGone}[name]
			if err != nil || mark != want {
				t.Fatalf("the checked replacement = %s, %v; want %s", mark, err, want)
			}
			if applied != 0 {
				t.Fatalf("apply ran %d times, want none", applied)
			}
			if wrote := sandboxWrites(g, loc.Sandbox.Name); len(wrote) > 0 {
				t.Fatalf("the checked replacement wrote %v, want nothing", wrote)
			}
		})
	}
}

func TestACheckedReplacementWhoseMarkFindsThePodGoneRecordsNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.clearActions()
	var marked error
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, "", func(_ context.Context, write func() error, _ bool) error {
		g.update(g.pod(name), func(p *corev1.Pod) { p.UID = "uid-pod-in-its-place" })
		marked = write()
		return marked
	})
	if !errors.Is(marked, runtime.ErrPodGone) {
		t.Fatalf("the mark over a pod that went while apply ran = %v, want it to answer that the pod of its sandbox is gone", marked)
	}
	if mark != 0 || err == nil {
		t.Fatalf("the checked replacement = %s, %v; want no mark with the error its apply returned", mark, err)
	}
	if named := g.sandbox(name).Annotations[roundDisplacedAnnotation]; named != "" {
		t.Fatalf("the replacement named %q as the pod it decided to replace, want nothing: its mark wrote nothing", named)
	}
	if wrote := sandboxWrites(g, name); len(wrote) > 0 {
		t.Fatalf("the replacement wrote %v, want nothing", wrote)
	}
	for _, frame := range g.sent(workerToken) {
		if _, stopped := frame.(shimwire.LauncherStop); stopped {
			t.Fatal("the replacement stopped a role, want none stopped: it recorded no decision")
		}
	}
}

var (
	takeTurnFrame = frameOf((*Runtime).takeTurn)
	lockPodFrame  = frameOf((*Runtime).lockPod)
)

func frameOf(method any) string {
	return goruntime.FuncForPC(reflect.ValueOf(method).Pointer()).Name() + "("
}

func goroutineHeader() string {
	buf := make([]byte, 64)
	header, _, _ := strings.Cut(string(buf[:goruntime.Stack(buf, false)]), "[")
	return header + "["
}

func waitsForItsPodsTurn(header string) bool {
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	for dump := range strings.SplitSeq(string(buf[:n]), "\n\n") {
		rest, ok := strings.CutPrefix(dump, header)
		if !ok {
			continue
		}
		status, frames, _ := strings.Cut(rest, "\n")
		for strings.HasPrefix(frames, "runtime.") {
			_, frames, _ = strings.Cut(frames, "\n")
			_, frames, _ = strings.Cut(frames, "\n")
		}
		return strings.HasPrefix(status, "select") && strings.HasPrefix(frames, takeTurnFrame) && strings.Contains(frames, lockPodFrame)
	}
	return false
}
