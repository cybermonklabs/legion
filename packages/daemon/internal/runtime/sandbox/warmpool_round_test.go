package sandbox

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// TestARoundReplacesTheWarmPodAnIssueAdopted holds the line the controller guard must not cross: a
// warm pod an issue adopted is that issue's own worker, so a round decides it as it decides any
// issue pod. Nothing else runs a round over an adopted guest, so a guard that read the pool's
// marker rather than the pod's kind would strand every adopted pod with no test to say so.
func TestARoundReplacesTheWarmPodAnIssueAdopted(t *testing.T) {
	t.Parallel()
	for name, checked := range map[string]bool{"a round by issue": false, "a checked round": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newWarmRig(t, 1)
			warm := g.awaitReadyGuests(1)[0]
			loc := g.spawn(rootSpec(t))
			if loc.Sandbox.Name != warm.Name {
				t.Fatalf("the root's launch runs in %s, want the warm pod %s it adopts", loc.Sandbox.Name, warm.Name)
			}
			if s := g.sandbox(warm.Name); s.Labels[labelPool] != poolGuest || s.Labels[labelIssue] != testTree {
				t.Fatalf("the adopted Sandbox carries pool %q and issue %q, want the pool's marker and %s: this case proves nothing otherwise",
					s.Labels[labelPool], s.Labels[labelIssue], testTree)
			}
			recorded := loc.Sandbox.PodUID
			g.connectEveryRole(warm.Name)
			asked := 0
			due := func(context.Context) error {
				asked++
				return nil
			}
			var mark runtime.RoundMark
			var err error
			if checked {
				mark, err = g.r.ReplaceCheckedIssuePod(g.ctx, testTree, recorded, firstOperation,
					func(ctx context.Context, write func() error, replay bool) error {
						if replay {
							t.Error("the first round over the adopted pod replayed a mark, want it to write its own")
						}
						if err := due(ctx); err != nil {
							return err
						}
						return write()
					})
			} else {
				mark, err = g.r.ReplaceIssuePod(g.ctx, testTree, recorded, due)
			}
			if err != nil || mark != runtime.Marked {
				t.Fatalf("the round over the pod the issue adopted = %s, %v; want %s: an adopted warm pod is the issue's own worker",
					mark, err, runtime.Marked)
			}
			if asked != 1 {
				t.Fatalf("the round asked %d times whether it was still due, want once", asked)
			}
			s := g.sandbox(warm.Name)
			if s.Annotations[roundDisplacedAnnotation] != recorded || s.Annotations[displacedAnnotation] != recorded {
				t.Fatalf("the adopted Sandbox names %q for its round and %q displaced, want %s for both",
					s.Annotations[roundDisplacedAnnotation], s.Annotations[displacedAnnotation], recorded)
			}
			if operation := s.Annotations[roundOperationAnnotation]; checked != (operation == string(firstOperation)) {
				t.Fatalf("the adopted Sandbox records operation %q, want %t that it names %s", operation, checked, firstOperation)
			}
			if pod := g.pod(warm.Name); pod == nil || string(pod.UID) != recorded {
				t.Fatalf("the round left the adopted pod %v, want %s standing until the next launch evicts it", pod, recorded)
			}
		})
	}
}
