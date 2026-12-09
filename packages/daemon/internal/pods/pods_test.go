package pods

import (
	"slices"
	"testing"
)

// A stop covers the pod it names, and a stop that names no pod yet (Unbound) covers whatever pod
// the issue has. No pod named, the runtime's "" for an issue whose pod it cannot read, is covered
// by nothing: a stop covers a pod, and none is named. The idle view asks it of the issue's live
// pod (IdleView.PauseStopCovers).
func TestAPauseStopCoversThePodItNamesOrAnyPodWhileItNamesNone(t *testing.T) {
	t.Parallel()
	bound := PauseStopPods{Pods: []string{"pod-a", "pod-b"}}
	unbound := PauseStopPods{Pods: []string{"pod-a"}, Unbound: true}
	for _, tc := range []struct {
		name  string
		stops PauseStopPods
		pod   string
		want  bool
	}{
		{name: "no stop, a pod", stops: PauseStopPods{}, pod: "pod-a", want: false},
		{name: "a stop of the pod", stops: bound, pod: "pod-b", want: true},
		{name: "a stop of another pod", stops: bound, pod: "pod-c", want: false},
		{name: "a stop that names no pod, another pod", stops: unbound, pod: "pod-c", want: true},
		{name: "a stop that names no pod, no pod named", stops: unbound, pod: "", want: false},
		{name: "a stop of a pod, no pod named", stops: bound, pod: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.stops.Covers(tc.pod); got != tc.want {
				t.Errorf("%+v.Covers(%q) = %t, want %t", tc.stops, tc.pod, got, tc.want)
			}
			view := IdleView{PodUID: tc.pod, PauseStops: tc.stops}
			if got := view.PauseStopCovers(); got != tc.want {
				t.Errorf("the idle view of pod %q with stops %+v: PauseStopCovers = %t, want %t", tc.pod, tc.stops, got, tc.want)
			}
		})
	}
}

func TestPauseStopPodsAddsAndMergesEachPodOnceInOrderAndKeepsEitherUnbound(t *testing.T) {
	t.Parallel()
	stops := (PauseStopPods{}).With("pod-c").With("pod-a").With("pod-c").With("pod-b")
	if want := []string{"pod-a", "pod-b", "pod-c"}; !slices.Equal(stops.Pods, want) || stops.Unbound {
		t.Fatalf("adding pods = %+v, want %q, bound", stops, want)
	}
	// A value a caller keeps reads the same after With, whatever spare capacity its pods have: an
	// insert in place there would shift the pods of the value kept.
	kept := PauseStopPods{Pods: append(make([]string, 0, 4), "pod-a", "pod-c")}
	grown := kept.With("pod-b")
	if want := []string{"pod-a", "pod-c"}; !slices.Equal(kept.Pods, want) {
		t.Errorf("the kept stops after With(%q) = %+v, want %q: With wrote the kept value's pods", "pod-b", kept, want)
	}
	if want := []string{"pod-a", "pod-b", "pod-c"}; !slices.Equal(grown.Pods, want) || grown.Unbound {
		t.Errorf("With(%q) of the kept stops = %+v, want %q, bound", "pod-b", grown, want)
	}
	for _, unboundLeft := range []bool{false, true} {
		for _, unboundRight := range []bool{false, true} {
			left := (PauseStopPods{}).With("pod-c").With("pod-a")
			right := (PauseStopPods{}).With("pod-d").With("pod-c").With("pod-b")
			if unboundLeft {
				left = left.With("")
			}
			if unboundRight {
				right = right.With("")
			}
			merged := left.Merge(right)
			want := []string{"pod-a", "pod-b", "pod-c", "pod-d"}
			if !slices.Equal(merged.Pods, want) || merged.Unbound != (unboundLeft || unboundRight) {
				t.Errorf("merging with Unbound %t and %t = %+v, want %q and Unbound %t",
					unboundLeft, unboundRight, merged, want, unboundLeft || unboundRight)
			}
		}
	}
}
