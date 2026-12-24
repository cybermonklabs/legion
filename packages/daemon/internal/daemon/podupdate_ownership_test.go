package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type ownershipRow struct {
	name  string
	group []supervise.Claim
	want  podOwnership
	pod   string
}

// The sweep owns a pod only when a claim records it or an update round is open.
//
// The control is walkOwnsPod with its case of a round open over a pod no claim records taken out.
func TestEachWayTheWalkOwnsAPodIsWalkOwnsPodsAnswer(t *testing.T) {
	t.Parallel()
	locator := func(pod string) *runtime.Locator {
		return &runtime.Locator{Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-legion-1", PodUID: pod}}
	}
	inPod := func(pod string) supervise.Claim { return supervise.Claim{Locator: locator(pod)} }
	rows := []ownershipRow{
		{name: "no claim records a pod", group: []supervise.Claim{{}}, want: walkOwnsNoPod},
		{name: "the claims record two pods", group: []supervise.Claim{inPod("pod-a"), inPod("pod-b")}, want: walkOwnsSplitPods},
		{name: "a claim records a process in the pod", group: []supervise.Claim{{}, inPod("pod-a")},
			want: walkOwnsRecordedPod, pod: "pod-a"},
		{name: "a claim's launch waits on the pod", group: []supervise.Claim{{AwaitsPod: locator("pod-a")}},
			want: walkOwnsRecordedPod, pod: "pod-a"},
		{name: "a round is open over a pod no claim records", group: []supervise.Claim{{UpdateRound: supervise.PodRound("pod-gone")}},
			want: walkOwnsPodlessRound},
	}
	for _, row := range rows {
		if got, pod := walkOwnsPod(row.group); got != row.want || pod != row.pod {
			t.Errorf("%s: walkOwnsPod answers %d with the pod %q, want %d with the pod %q", row.name, got, pod, row.want, row.pod)
		}
	}
}
