package sandbox

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type roundEntry func(g *rig, loc runtime.Locator, podUID string, due func(context.Context) error) (runtime.RoundMark, error)

var roundEntries = map[string]roundEntry{
	"by issue": func(g *rig, _ runtime.Locator, podUID string, due func(context.Context) error) (runtime.RoundMark, error) {
		return g.r.ReplaceIssuePod(g.ctx, testTree, podUID, due)
	},
	"by claim": func(g *rig, loc runtime.Locator, podUID string, due func(context.Context) error) (runtime.RoundMark, error) {
		loc.Sandbox.PodUID = podUID
		return g.r.ReplacePod(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}, due)
	},
}

func countingDue(asked *int) func(context.Context) error {
	return func(context.Context) error {
		*asked++
		return nil
	}
}

func TestARoundsReplacementSaysItMarkedThePodWhenItsCallbackRan(t *testing.T) {
	t.Parallel()
	for name, replace := range roundEntries {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			g.connectEveryRole(loc.Sandbox.Name)
			asked := 0
			mark, err := replace(g, loc, loc.Sandbox.PodUID, countingDue(&asked))
			if err != nil || mark != runtime.Marked {
				t.Fatalf("the replacement of the recorded pod = %s, %v; want %s", mark, err, runtime.Marked)
			}
			if asked != 1 {
				t.Fatalf("the callback ran %d times, want once", asked)
			}
			if named := g.sandbox(loc.Sandbox.Name).Annotations[roundDisplacedAnnotation]; named != loc.Sandbox.PodUID {
				t.Fatalf("the Sandbox's round mark names %q, want %s", named, loc.Sandbox.PodUID)
			}
		})
	}
}

func TestARoundsReplacementOfAPodAlreadyMarkedSaysSoAndRunsNoCallback(t *testing.T) {
	t.Parallel()
	for name, replace := range roundEntries {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			g.connectEveryRole(loc.Sandbox.Name)
			if mark, err := replace(g, loc, loc.Sandbox.PodUID, stillDue); err != nil || mark != runtime.Marked {
				t.Fatalf("the first replacement = %s, %v; want %s", mark, err, runtime.Marked)
			}
			g.eventually("the store to see the round's mark", func() bool {
				s, err := g.r.storedSandbox(loc.Sandbox.Name)
				return err == nil && s != nil && s.Annotations[roundDisplacedAnnotation] == loc.Sandbox.PodUID
			})
			g.clearActions()
			asked := 0
			mark, err := replace(g, loc, loc.Sandbox.PodUID, countingDue(&asked))
			if err != nil || mark != runtime.AlreadyMarked {
				t.Fatalf("the replacement of a pod already marked = %s, %v; want %s", mark, err, runtime.AlreadyMarked)
			}
			if asked != 0 {
				t.Fatalf("the callback ran %d times, want none: the pod was already marked", asked)
			}
			if wrote := g.writes(); len(wrote) > 0 {
				t.Fatalf("the replacement of a pod already marked wrote %v, want nothing", wrote)
			}
		})
	}
}

func TestARoundsReplacementOfAPodThatIsGoneSaysSoAndRunsNoCallback(t *testing.T) {
	t.Parallel()
	for name, replace := range roundEntries {
		for gone, setUp := range map[string]func(t *testing.T, g *rig, loc runtime.Locator) string{
			"another pod stored": func(t *testing.T, g *rig, loc runtime.Locator) string {
				g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) { p.UID = "uid-pod-of-another-round" })
				g.eventually("the store to hold the other pod", func() bool {
					pod := g.r.storedPod(loc.Sandbox.Name)
					return pod != nil && pod.UID == "uid-pod-of-another-round"
				})
				return loc.Sandbox.PodUID
			},
			"the Sandbox suspended": func(t *testing.T, g *rig, loc runtime.Locator) string {
				if _, err := g.r.suspend(g.ctx, g.sandbox(loc.Sandbox.Name)); err != nil {
					t.Fatal(err)
				}
				g.eventually("the store to see the Sandbox suspended", func() bool {
					s, err := g.r.storedSandbox(loc.Sandbox.Name)
					return err == nil && s != nil && s.mode() == modeSuspended
				})
				return loc.Sandbox.PodUID
			},
			"no Sandbox": func(t *testing.T, g *rig, loc runtime.Locator) string {
				if err := g.dyn.Tracker().Delete(sandboxGVR, testNamespace, loc.Sandbox.Name); err != nil {
					t.Fatal(err)
				}
				g.eventually("the store to lose the Sandbox", func() bool {
					s, err := g.r.storedSandbox(loc.Sandbox.Name)
					return err == nil && s == nil
				})
				return loc.Sandbox.PodUID
			},
		} {
			t.Run(name+", "+gone, func(t *testing.T) {
				t.Parallel()
				g := newRig(t, nil)
				loc := g.spawn(workerSpec(t))
				podUID := setUp(t, g, loc)
				g.clearActions()
				asked := 0
				mark, err := replace(g, loc, podUID, countingDue(&asked))
				if err != nil || mark != runtime.PodGone {
					t.Fatalf("the replacement of a pod that is gone = %s, %v; want %s", mark, err, runtime.PodGone)
				}
				if asked != 0 {
					t.Fatalf("the callback ran %d times, want none: the recorded pod is gone", asked)
				}
				if wrote := g.writes(); len(wrote) > 0 {
					t.Fatalf("the replacement of a pod that is gone wrote %v, want nothing", wrote)
				}
			})
		}
	}
}

func TestARoundsReplacementWhoseRoleStopFailsSaysItMarkedThePodAndFails(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	g := newRig(t, nil, withHeldStops(release))
	loc := g.spawn(workerSpec(t))
	bounded, cancel := context.WithTimeout(g.ctx, 300*time.Millisecond)
	defer cancel()
	asked := 0
	mark, err := g.r.ReplaceIssuePod(bounded, testTree, loc.Sandbox.PodUID, countingDue(&asked))
	if err == nil {
		t.Fatalf("the replacement whose role's launcher never answers its stop = %s, %v; want it failed", mark, err)
	}
	if mark != runtime.Marked || asked != 1 {
		t.Fatalf("the failed replacement says %s after its callback ran %d times, want %s after once: the mark landed before the stop failed", mark, asked, runtime.Marked)
	}
	if named := g.sandbox(loc.Sandbox.Name).Annotations[roundDisplacedAnnotation]; named != loc.Sandbox.PodUID {
		t.Fatalf("the Sandbox's round mark names %q, want %s", named, loc.Sandbox.PodUID)
	}
}
