package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	firstOperation  runtime.RoundOperation = "op-start-1"
	secondOperation runtime.RoundOperation = "op-start-2"
)

func markedWith(t *testing.T, g *rig, r *Runtime, pod string, op runtime.RoundOperation) {
	t.Helper()
	name, err := r.issueSandbox(testTree)
	if err != nil {
		t.Fatalf("the sandbox of %s: %v", testTree, err)
	}
	g.connectEveryRole(name)
	mark, err := r.ReplaceCheckedIssuePod(g.ctx, testTree, pod, op, func(_ context.Context, write func() error, replay bool) error {
		if replay {
			t.Errorf("the first call over pod %s replayed a mark, want it to write its own", pod)
		}
		return write()
	})
	if err != nil || mark != runtime.Marked {
		t.Fatalf("the checked replacement of pod %s with operation %s = %s, %v; want %s", pod, op, mark, err, runtime.Marked)
	}
	markStored(g, r, name, roundDisplacedAnnotation, pod)
}

// markStored waits until r's Sandbox store holds value under the annotation key. A round reads its
// marks from that store, which hears of a write after the API server holds it, so a call that must
// find an earlier mark starts only from then on. A mark's whole patch lands in the store at once, so
// the operation written beside it is there too.
func markStored(g *rig, r *Runtime, name, key, value string) {
	g.t.Helper()
	g.eventually("the store to hold "+key+" = "+value, func() bool {
		s, err := r.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[key] == value
	})
}

func TestARoundsMarkAndItsOperationAreWrittenInOnePatch(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.clearActions()
	markedWith(t, g, g.r, recorded, firstOperation)
	s := g.sandbox(name)
	if s.Annotations[roundDisplacedAnnotation] != recorded || s.Annotations[roundOperationAnnotation] != string(firstOperation) {
		t.Fatalf("the Sandbox records %q for its round and %q for its operation, want %s and %s",
			s.Annotations[roundDisplacedAnnotation], s.Annotations[roundOperationAnnotation], recorded, firstOperation)
	}
	carried := 0
	for _, write := range g.writes() {
		if write.resource != "sandboxes" || write.name != name || !strings.Contains(write.patch, roundDisplacedAnnotation) {
			continue
		}
		carried++
		if !isMergePatch(write.patch) || !strings.Contains(write.patch, roundOperationAnnotation) || !strings.Contains(write.patch, string(firstOperation)) {
			t.Fatalf("the patch that records the round's decision is %q, want one merge patch that carries the operation beside the pod", write.patch)
		}
	}
	if carried != 1 {
		t.Fatalf("%d patches recorded the round's decision, want exactly one carrying both keys", carried)
	}
}

func TestARoundsOwnOperationReplaysItsMarkAndAnotherFindsItForeign(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	markedWith(t, g, g.r, recorded, firstOperation)

	g.clearActions()
	replayed := false
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, replay bool) error {
		replayed = replay
		if err := write(); err != nil {
			return err
		}
		return write()
	})
	if err == nil || !strings.Contains(err.Error(), runtime.ErrMarkSpent.Error()) {
		t.Fatalf("the second mark of a replay = %v, want it spent", err)
	}
	if !replayed || mark != runtime.Marked {
		t.Fatalf("the replacement that names the operation of the mark = %s, replay %t; want %s and a replay", mark, replayed, runtime.Marked)
	}
	if wrote := sandboxWrites(g, name); len(wrote) > 0 {
		t.Fatalf("the replay wrote %v, want nothing: the mark stands", wrote)
	}

	applied := false
	mark, err = g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, secondOperation, func(context.Context, func() error, bool) error {
		applied = true
		return nil
	})
	if err != nil || mark != runtime.AlreadyMarked || applied {
		t.Fatalf("the replacement that names another operation = %s, %v, applied %t; want %s with no apply", mark, err, applied, runtime.AlreadyMarked)
	}
}

func TestAMarkWithNoOperationIsForeignToEveryOperation(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	recorded := loc.Sandbox.PodUID
	g.connectEveryRole(loc.Sandbox.Name)
	if mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue); err != nil || mark != runtime.Marked {
		t.Fatalf("the round that records no operation = %s, %v; want %s", mark, err, runtime.Marked)
	}
	markStored(g, g.r, loc.Sandbox.Name, roundDisplacedAnnotation, recorded)
	if named := g.sandbox(loc.Sandbox.Name).Annotations[roundOperationAnnotation]; named != "" {
		t.Fatalf("the round records operation %q, want none: it names none", named)
	}
	applied := false
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(context.Context, func() error, bool) error {
		applied = true
		return nil
	})
	if err != nil || mark != runtime.AlreadyMarked || applied {
		t.Fatalf("the replacement over a mark that names no operation = %s, %v, applied %t; want %s with no apply", mark, err, applied, runtime.AlreadyMarked)
	}
}

func TestAStaleOperationIsDeletedByTheMarkThatNamesNone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, first := loc.Sandbox.Name, loc.Sandbox.PodUID
	markedWith(t, g, g.r, first, firstOperation)
	next := resumeTester(t, g, g.r, loc)
	if next.Sandbox.PodUID == first {
		t.Fatalf("the launch kept the pod %s, so this case has no second pod", first)
	}
	if s := g.sandbox(name); s.Annotations[roundDisplacedAnnotation] != "" || s.Annotations[roundOperationAnnotation] != "" {
		t.Fatalf("the launch left the round's mark %q and its operation %q, want both cleared",
			s.Annotations[roundDisplacedAnnotation], s.Annotations[roundOperationAnnotation])
	}
	// The launch clears the round's pod and its operation in one patch; once the store holds that
	// clear, an operation it holds can only be the one put back below.
	markStored(g, g.r, name, roundDisplacedAnnotation, "")
	// A daemon from before the operation key clears only the round's pod, so the operation of the
	// first pod's mark can outlive it. The round over the next pod must delete it.
	stored, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	stale := stored.(*unstructured.Unstructured).DeepCopy()
	annotations := stale.GetAnnotations()
	annotations[roundOperationAnnotation] = string(firstOperation)
	stale.SetAnnotations(annotations)
	if err := g.dyn.Tracker().Update(sandboxGVR, stale, testNamespace); err != nil {
		t.Fatal(err)
	}
	markStored(g, g.r, name, roundOperationAnnotation, string(firstOperation))
	g.connectEveryRole(next.Sandbox.Name)
	if mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, next.Sandbox.PodUID, stillDue); err != nil || mark != runtime.Marked {
		t.Fatalf("the round over the pod the launch made = %s, %v; want %s", mark, err, runtime.Marked)
	}
	markStored(g, g.r, name, roundDisplacedAnnotation, next.Sandbox.PodUID)
	if named := g.sandbox(name).Annotations[roundOperationAnnotation]; named != "" {
		t.Fatalf("the Sandbox records operation %q over the second pod, want none: the round that marked it names none", named)
	}
	applied := false
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, next.Sandbox.PodUID, firstOperation, func(context.Context, func() error, bool) error {
		applied = true
		return nil
	})
	if err != nil || mark != runtime.AlreadyMarked || applied {
		t.Fatalf("the replacement that names the operation of an earlier pod's mark = %s, %v, applied %t; want %s with no apply",
			mark, err, applied, runtime.AlreadyMarked)
	}
}

func TestARestartedRuntimeReplaysTheMarkItsOperationMade(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	markedWith(t, g, g.r, recorded, firstOperation)
	r2 := secondRuntime(t, g, func(*Options) {})()
	g.eventually("the restarted runtime's store to hold the mark and its operation", func() bool {
		s, err := r2.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[roundDisplacedAnnotation] == recorded &&
			s.Annotations[roundOperationAnnotation] == string(firstOperation)
	})
	g.connectEveryRole(name)
	replayed := false
	mark, err := r2.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, replay bool) error {
		replayed = replay
		return write()
	})
	if err != nil || mark != runtime.Marked || !replayed {
		t.Fatalf("the restarted runtime's replacement under the same operation = %s, %v, replay %t; want %s and a replay, from the stored annotations alone",
			mark, err, replayed, runtime.Marked)
	}
}

func TestOnlyACallerThatNamesAnOperationReadsALaunchsDecisionAsForeign(t *testing.T) {
	t.Parallel()
	for name, op := range map[string]runtime.RoundOperation{"an operation": firstOperation, "no operation": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			g.connectEveryRole(sandboxName)
			if _, err := g.r.recordEnding(g.ctx, g.sandbox(sandboxName), g.pod(sandboxName), true, launchReplacement, ""); err != nil {
				t.Fatalf("record a launch's own decision over the pod it replaces: %v", err)
			}
			if s := g.sandbox(sandboxName); s.Annotations[displacedAnnotation] != recorded || s.Annotations[roundDisplacedAnnotation] != "" {
				t.Fatalf("the Sandbox names %q displaced and %q for a round, want the launch's decision alone",
					s.Annotations[displacedAnnotation], s.Annotations[roundDisplacedAnnotation])
			}
			markStored(g, g.r, sandboxName, displacedAnnotation, recorded)
			applied := false
			mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, op, func(_ context.Context, write func() error, _ bool) error {
				applied = true
				return write()
			})
			if op == "" {
				if err != nil || mark != runtime.Marked || !applied {
					t.Fatalf("the replacement that names no operation over a pod a launch decided = %s, %v, applied %t; want %s with its apply run, as the daemon's rounds have it",
						mark, err, applied, runtime.Marked)
				}
				return
			}
			if err != nil || mark != runtime.AlreadyMarked || applied {
				t.Fatalf("the replacement that names an operation over a pod a launch decided = %s, %v, applied %t; want %s with no apply",
					mark, err, applied, runtime.AlreadyMarked)
			}
		})
	}
}

// lagRig is a rig whose Sandbox store, from the first event that carries a round mark, hears
// nothing more until letGo is called, as an informer that lags behind the API server does.
func lagRig(t *testing.T, options ...rigOption) (g *rig, sandboxName, recorded string, letGo func()) {
	t.Helper()
	release := make(chan struct{})
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var holding atomic.Bool
	g = newRig(t, nil, append(options, withHeldSandboxEvents(release, func(event watch.Event) bool {
		u, ok := event.Object.(*unstructured.Unstructured)
		return ok && holding.Load() && u.GetAnnotations()[roundDisplacedAnnotation] != ""
	}))...)
	loc := g.spawn(workerSpec(t))
	g.connectEveryRole(loc.Sandbox.Name)
	g.clearActions()
	holding.Store(true)
	return g, loc.Sandbox.Name, loc.Sandbox.PodUID, letGo
}

func markWrites(g *rig, name string) int {
	n := 0
	for _, w := range g.writes() {
		if w.resource == "sandboxes" && w.name == name && strings.Contains(w.patch, roundDisplacedAnnotation) {
			n++
		}
	}
	return n
}

func writeTheMark(_ context.Context, write func() error, _ bool) error { return write() }

func TestACallInTheStoresLagStillFindsTheRoundsMark(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op       runtime.RoundOperation
		want     runtime.RoundMark
		replayed bool
	}{
		"another operation is refused as foreign": {op: secondOperation, want: runtime.AlreadyMarked},
		"the same operation replays":              {op: firstOperation, want: runtime.Marked, replayed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, sandboxName, recorded, letGo := lagRig(t)
			first := make(chan error, 1)
			go func() {
				mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, writeTheMark)
				if err == nil && mark != runtime.Marked {
					err = fmt.Errorf("answered %s, want %s", mark, runtime.Marked)
				}
				first <- err
			}()
			g.eventually("the API server to hold the first call's mark", func() bool {
				return g.sandbox(sandboxName).Annotations[roundDisplacedAnnotation] == recorded
			})
			type answer struct {
				mark              runtime.RoundMark
				err               error
				applied, replayed bool
			}
			second := make(chan answer, 1)
			go func() {
				var a answer
				a.mark, a.err = g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, tc.op, func(_ context.Context, write func() error, replay bool) error {
					a.applied, a.replayed = true, replay
					return write()
				})
				second <- a
			}()
			// The store hears the mark only once it is let go. A first call that returns before then
			// gave the turn up while the store lacked its mark, and the second call reads that store;
			// one that keeps the turn holds the second call back until the store is let go.
			var got answer
			var firstErr error
			firstDone := false
			select {
			case got = <-second:
			case firstErr = <-first:
				firstDone = true
				got = testwait.Receive(t, "the second call", second)
			case <-time.After(300 * time.Millisecond):
				letGo()
				got = testwait.Receive(t, "the second call", second)
			}
			letGo()
			if !firstDone {
				firstErr = testwait.Receive(t, "the first call", first)
			}
			if firstErr != nil {
				t.Fatalf("the first call over pod %s: %v", recorded, firstErr)
			}
			if got.err != nil || got.mark != tc.want || got.applied != tc.replayed || got.replayed != tc.replayed {
				t.Fatalf("the call with operation %s right after the first call's mark = %s, %v, applied %t, replay %t; want %s, applied and replayed %t",
					tc.op, got.mark, got.err, got.applied, got.replayed, tc.want, tc.replayed)
			}
			if writes := markWrites(g, sandboxName); writes != 1 {
				t.Fatalf("the two calls wrote the round's mark %d times, want once: the second finds the first's", writes)
			}
		})
	}
}

func TestARoundWhoseMarkTheStoreDoesNotHoldWaitsAndItsRetryReplays(t *testing.T) {
	t.Parallel()
	g, sandboxName, recorded, letGo := lagRig(t, withTestBootTimeout())
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, writeTheMark)
	var awaiting *runtime.AwaitingPodRound
	if mark != runtime.Marked || !errors.As(err, &awaiting) {
		t.Fatalf("the round whose mark the store does not hold = %s, %v; want %s with the wait for its pod's round, so it fails closed", mark, err, runtime.Marked)
	}
	letGo()
	markStored(g, g.r, sandboxName, roundDisplacedAnnotation, recorded)
	replayed := false
	mark, err = g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, replay bool) error {
		replayed = replay
		return write()
	})
	if err != nil || mark != runtime.Marked || !replayed {
		t.Fatalf("the retry under the same operation = %s, %v, replay %t; want %s and a replay", mark, err, replayed, runtime.Marked)
	}
	if writes := markWrites(g, sandboxName); writes != 1 {
		t.Fatalf("the round and its retry wrote the mark %d times, want once", writes)
	}
}

// TestARoundWhoseMarkLandedWithItsAnswerLostIsFoundByItsRetry holds that a mark whose patch lands
// while its answer is lost stands: the call says Marked, its retry finds the mark (already marked, or
// a replay under the same operation) and writes it no second time, and the next sweep reads the pod
// as decided, so it opens no round. The store lags behind the lost write, as it can.
func TestARoundWhoseMarkLandedWithItsAnswerLostIsFoundByItsRetry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op   runtime.RoundOperation
		want runtime.RoundMark
	}{
		"no operation": {op: "", want: runtime.AlreadyMarked},
		"an operation": {op: firstOperation, want: runtime.Marked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, sandboxName, recorded, letGo := lagRig(t)
			apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
			var lost atomic.Bool
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := a.(k8stesting.PatchAction)
				if patch.GetName() != sandboxName || !strings.Contains(string(patch.GetPatch()), roundDisplacedAnnotation) || !lost.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				g.record(a)
				if _, _, err := apply(a); err != nil {
					return true, nil, err
				}
				return true, nil, fmt.Errorf("the answer to the mark was lost: %w", context.DeadlineExceeded)
			})
			type answer struct {
				mark              runtime.RoundMark
				err               error
				applied, replayed bool
			}
			call := func(out chan<- answer) {
				var a answer
				a.mark, a.err = g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, tc.op, func(_ context.Context, write func() error, replay bool) error {
					a.applied, a.replayed = true, replay
					return write()
				})
				out <- a
			}
			first, second := make(chan answer, 1), make(chan answer, 1)
			go call(first)
			g.eventually("the API server to hold the mark whose answer was lost", func() bool {
				return g.sandbox(sandboxName).Annotations[roundDisplacedAnnotation] == recorded
			})
			go call(second)
			var got, lostAnswer answer
			firstDone := false
			select {
			case got = <-second:
			case lostAnswer = <-first:
				// The call gave the turn up while the store lacked its mark. The retry either answers
				// from that store, or writes the mark again and then waits for the store to hold it.
				firstDone = true
				g.eventually("the retry to answer or to write the mark again", func() bool {
					return len(second) > 0 || markWrites(g, sandboxName) > 1
				})
				letGo()
				got = testwait.Receive(t, "the retry", second)
			case <-time.After(300 * time.Millisecond):
				letGo()
				got = testwait.Receive(t, "the retry", second)
			}
			letGo()
			if !firstDone {
				lostAnswer = testwait.Receive(t, "the call whose answer was lost", first)
			}
			if lostAnswer.mark != runtime.Marked {
				t.Fatalf("the call whose mark landed with its answer lost = %s, %v; want %s: the mark stands", lostAnswer.mark, lostAnswer.err, runtime.Marked)
			}
			if got.err != nil || got.mark != tc.want || got.replayed != (tc.op != "") || got.applied != (tc.op != "") {
				t.Fatalf("the retry = %s, %v, applied %t, replay %t; want %s, applied and replayed only under an operation", got.mark, got.err, got.applied, got.replayed, tc.want)
			}
			if writes := markWrites(g, sandboxName); writes != 1 {
				t.Fatalf("the call and its retry wrote the round's mark %d times, want once", writes)
			}
			loc := sandboxLocator(workerToken, recorded)
			if _, err := g.r.PodDrift(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}); !errors.Is(err, runtime.ErrPodDecided) {
				t.Fatalf("PodDrift of the marked pod = %v, want %v: the next sweep opens no round over it", err, runtime.ErrPodDecided)
			}
		})
	}
}

// TestARoundCallPastTheStoresBoundStillFindsTheMark holds that a round decides from the Sandbox as the
// API server holds it, not from the store alone: when the store has not shown a mark within the
// first round's bound, a second call still finds it.
func TestARoundCallPastTheStoresBoundStillFindsTheMark(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op       runtime.RoundOperation
		want     runtime.RoundMark
		replayed bool
	}{
		"another operation is refused as foreign": {op: secondOperation, want: runtime.AlreadyMarked},
		"the same operation replays":              {op: firstOperation, want: runtime.Marked, replayed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, sandboxName, recorded, _ := lagRig(t, withTestBootTimeout())
			mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, writeTheMark)
			var awaiting *runtime.AwaitingPodRound
			if mark != runtime.Marked || !errors.As(err, &awaiting) {
				t.Fatalf("the round whose mark the store does not show within its bound = %s, %v; want %s with the wait, or this case proves nothing", mark, err, runtime.Marked)
			}
			applied, replayed := false, false
			mark, err = g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, tc.op, func(_ context.Context, write func() error, replay bool) error {
				applied, replayed = true, replay
				return write()
			})
			if err != nil || mark != tc.want || applied != tc.replayed || replayed != tc.replayed {
				t.Fatalf("the call with operation %s while the store still lacks the mark = %s, %v, applied %t, replay %t; want %s, applied and replayed %t",
					tc.op, mark, err, applied, replayed, tc.want, tc.replayed)
			}
			if writes := markWrites(g, sandboxName); writes != 1 {
				t.Fatalf("the two calls wrote the round's mark %d times, want once", writes)
			}
		})
	}
}

func TestARoundWhoseSandboxCannotBeReadWaitsAndWritesNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.connectEveryRole(sandboxName)
	var refusing atomic.Bool
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() != sandboxName || !refusing.Load() {
			return false, nil, nil
		}
		return true, nil, errors.New("etcdserver: request timed out")
	})
	g.clearActions()
	refusing.Store(true)
	applied := false
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, _ bool) error {
		applied = true
		return write()
	})
	refusing.Store(false)
	var awaiting *runtime.AwaitingPodRound
	if mark != 0 || !errors.As(err, &awaiting) || applied {
		t.Fatalf("the round whose Sandbox the API server could not answer = %s, %v, applied %t; want no mark and the wait for its pod's round, before any apply", mark, err, applied)
	}
	if wrote := sandboxWrites(g, sandboxName); len(wrote) > 0 {
		t.Fatalf("the round whose Sandbox could not be read wrote %v, want nothing", wrote)
	}
}

// TestARoundAnswersOnlyOnceTheSweepReadsItsPodAsDecided holds that a round answers only once the
// store holds its mark: the sweep reads that store, and before then it would read the pod as one no
// round has decided and open a second round over it.
func TestARoundAnswersOnlyOnceTheSweepReadsItsPodAsDecided(t *testing.T) {
	t.Parallel()
	g, sandboxName, recorded, letGo := lagRig(t)
	done := make(chan error, 1)
	go func() {
		mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue)
		if err == nil && mark != runtime.Marked {
			err = fmt.Errorf("answered %s, want %s", mark, runtime.Marked)
		}
		done <- err
	}()
	g.eventually("the API server to hold the round's mark", func() bool {
		return g.sandbox(sandboxName).Annotations[roundDisplacedAnnotation] == recorded
	})
	// Once its mark is written, a round that does not wait for the store answers within moments,
	// while the store still lacks the mark; one that waits answers only once the store is let go.
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		letGo()
		err = testwait.Receive(t, "the round", done)
	}
	if err != nil {
		t.Fatalf("the round over pod %s: %v", recorded, err)
	}
	loc := sandboxLocator(workerToken, recorded)
	if _, err := g.r.PodDrift(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}); !errors.Is(err, runtime.ErrPodDecided) {
		t.Fatalf("PodDrift once the round answered = %v, want %v: the sweep would open a second round over a pod already decided", err, runtime.ErrPodDecided)
	}
	letGo()
}

// restartedFromTheStore rebuilds the runtime over the same cluster, as a daemon restart does, and
// waits until its stores hold the pod and every role's launcher has connected to it again.
func restartedFromTheStore(t *testing.T, g *rig, name, recorded string) *Runtime {
	t.Helper()
	r2 := secondRuntime(t, g, func(*Options) {})()
	g.eventually("the restarted runtime's store to hold the pod "+recorded, func() bool {
		pod := r2.storedPod(name)
		return pod != nil && string(pod.UID) == recorded
	})
	g.connectEveryRole(name)
	return r2
}

// TestTheDaemonsOwnRoundFindsItsMarkAfterARestart holds the daemon's own round across a restart.
// It names no operation (podupdate.go passes none to ReplacePod and ReplaceIssuePod): its identity,
// "pod:" and the pod's UID, is what the mark already records as round-displaced-pod. Retried by a
// runtime rebuilt from the cluster, it finds that mark, asks no due and writes nothing; the daemon
// then ends the round from its record (TestTheRoundEndsOverAPodTheRuntimeFoundAlreadyMarkedAsOverOneGone).
func TestTheDaemonsOwnRoundFindsItsMarkAfterARestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.connectEveryRole(name)
	if mark, err := g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue); err != nil || mark != runtime.Marked {
		t.Fatalf("the daemon's round over pod %s = %s, %v; want %s", recorded, mark, err, runtime.Marked)
	}
	r2 := restartedFromTheStore(t, g, name, recorded)
	g.clearActions()
	asked := 0
	mark, err := r2.ReplaceIssuePod(g.ctx, testTree, recorded, countingDue(&asked))
	if err != nil || mark != runtime.AlreadyMarked || asked != 0 {
		t.Fatalf("the daemon's round retried after a restart = %s, %v, due asked %d times; want %s with no due asked", mark, err, asked, runtime.AlreadyMarked)
	}
	if wrote := sandboxWrites(g, name); len(wrote) > 0 {
		t.Fatalf("the round retried after a restart wrote %v, want nothing", wrote)
	}
}

// TestACallersOperationOutlivesARestart holds an external caller's operation across a restart: it
// is kept on the Sandbox beside the mark, so a runtime rebuilt from the cluster replays the caller's
// own mark, refuses another operation as foreign, and carries out a launch fenced on the caller's
// round.
func TestACallersOperationOutlivesARestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	markedWith(t, g, g.r, recorded, firstOperation)
	r2 := restartedFromTheStore(t, g, name, recorded)
	g.clearActions()
	replayed := false
	mark, err := r2.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, replay bool) error {
		replayed = replay
		return write()
	})
	if err != nil || mark != runtime.Marked || !replayed {
		t.Fatalf("the caller's retry under its operation after a restart = %s, %v, replay %t; want %s and a replay", mark, err, replayed, runtime.Marked)
	}
	applied := false
	mark, err = r2.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, secondOperation, func(context.Context, func() error, bool) error {
		applied = true
		return nil
	})
	if err != nil || mark != runtime.AlreadyMarked || applied {
		t.Fatalf("a call under another operation after the restart = %s, %v, applied %t; want %s with no apply", mark, err, applied, runtime.AlreadyMarked)
	}
	if writes := markWrites(g, name); writes != 0 {
		t.Fatalf("the calls after the restart wrote the round's mark %d times, want none: the caller's mark stands", writes)
	}
	if err := fencedResume(t, g, r2, loc, &runtime.RoundFence{PodUID: recorded, Operation: firstOperation}); err != nil {
		t.Fatalf("the launch fenced on the caller's round after the restart = %v, want the round carried out", err)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch after the restart asked to evict %v, want exactly the pod the round recorded, %s", evicted, recorded)
	}
}

// TestARoundWhoseSandboxReadIsRefusedAnswersTheRefusal holds that a refusal the API server will give
// again is the caller's to see: the round answers the refusal itself, not the wait for its pod's
// round, so it is not retried for ever with no signal. Forbidden and Unauthorized are each held:
// the Sandbox read's rules class Forbidden as permanent and leave Unauthorized unclassed
// (fault/kubernetes.go:59,70), which is Transient. It runs no apply and writes nothing.
func TestARoundWhoseSandboxReadIsRefusedAnswersTheRefusal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal func(sandboxName string) error
		is      func(error) bool
	}{
		"forbidden": {
			refusal: func(sandboxName string) error {
				return apierrors.NewForbidden(schema.GroupResource{Group: "agents.x-k8s.io", Resource: "sandboxes"}, sandboxName,
					errors.New(`the daemon's service account may not get sandboxes`))
			},
			is: apierrors.IsForbidden,
		},
		"unauthorized": {
			refusal: func(string) error {
				return apierrors.NewUnauthorized("the daemon's service account token is not valid")
			},
			is: apierrors.IsUnauthorized,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			g.connectEveryRole(sandboxName)
			var refusing atomic.Bool
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() != sandboxName || !refusing.Load() {
					return false, nil, nil
				}
				return true, nil, tc.refusal(sandboxName)
			})
			g.clearActions()
			refusing.Store(true)
			applied := false
			mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, _ bool) error {
				applied = true
				return write()
			})
			refusing.Store(false)
			var awaiting *runtime.AwaitingPodRound
			if mark != 0 || !tc.is(err) || errors.As(err, &awaiting) || applied {
				t.Fatalf("the round whose Sandbox read the API server refused = %s, %v, applied %t; want no mark and the refusal itself, not a wait, before any apply", mark, err, applied)
			}
			if wrote := sandboxWrites(g, sandboxName); len(wrote) > 0 {
				t.Fatalf("the round whose Sandbox read was refused wrote %v, want nothing", wrote)
			}
		})
	}
}

// TestARoundWhoseSandboxDoesNotDecodeAnswersTheFailure holds that a Sandbox the runtime cannot
// decode is the caller's to see, as a refusal is: the same object fails the same way on every read,
// so a wait would retry the round for ever with no signal. It runs no apply and writes nothing.
func TestARoundWhoseSandboxDoesNotDecodeAnswersTheFailure(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.connectEveryRole(sandboxName)
	stored, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, sandboxName)
	if err != nil {
		t.Fatal(err)
	}
	undecodable := stored.(*unstructured.Unstructured).DeepCopy()
	undecodable.Object["spec"] = "not a Sandbox's spec"
	var serving atomic.Bool
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() != sandboxName || !serving.Load() {
			return false, nil, nil
		}
		return true, undecodable.DeepCopy(), nil
	})
	g.clearActions()
	serving.Store(true)
	applied := false
	mark, err := g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation, func(_ context.Context, write func() error, _ bool) error {
		applied = true
		return write()
	})
	serving.Store(false)
	var awaiting *runtime.AwaitingPodRound
	if mark != 0 || err == nil || errors.As(err, &awaiting) || applied {
		t.Fatalf("the round whose Sandbox does not decode = %s, %v, applied %t; want no mark and the failure itself, not a wait, before any apply", mark, err, applied)
	}
	if wrote := sandboxWrites(g, sandboxName); len(wrote) > 0 {
		t.Fatalf("the round whose Sandbox does not decode wrote %v, want nothing", wrote)
	}
}

// TestARoundRefusesASandboxOfAnotherProject holds that a round marks only its own project's Sandbox,
// as the launch makes only its own project's (relaunch.go:1081): a Sandbox under the round's name
// whose project label names another project is refused, with nothing asked or written.
func TestARoundRefusesASandboxOfAnotherProject(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	sandboxName := loc.Sandbox.Name
	g.connectEveryRole(sandboxName)
	stored, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, sandboxName)
	if err != nil {
		t.Fatal(err)
	}
	other := stored.(*unstructured.Unstructured).DeepCopy()
	labels := other.GetLabels()
	labels[labelProject] = "another-project"
	other.SetLabels(labels)
	if err := g.dyn.Tracker().Update(sandboxGVR, other, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.clearActions()
	asked := 0
	mark, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, countingDue(&asked))
	if mark != 0 || err == nil || !strings.Contains(err.Error(), "is not project") || asked != 0 {
		t.Fatalf("the round over a Sandbox of another project = %s, %v, due asked %d times; want no mark, the refusal, and no due asked", mark, err, asked)
	}
	if wrote := sandboxWrites(g, sandboxName); len(wrote) > 0 {
		t.Fatalf("the round over a Sandbox of another project wrote %v, want nothing", wrote)
	}
}
