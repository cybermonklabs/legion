package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// ownershipRow is one issue's claims and the hold of its pod, and how walkOwnsPod answers that the
// walk owns the pod: the ownership, and the pod the claims record.
type ownershipRow struct {
	name  string
	group []supervise.Claim
	held  bool
	want  podOwnership
	pod   string
}

// walkOwnsPod answers each way the walk owns a pod (podOwnership) for the claims and the hold that
// make it, and that the walk does not own it where no claim records a pod, no round is open over
// one and no pause's hold keeps one. The walk's switch on the answer (reconcileIssuePodUpdate) has
// a case of each, and its default refuses an answer it has no case for, so an ownership added to
// walkOwnsPod alone is an error of the walk rather than another case's handling.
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
		{name: "the claims record two pods", group: []supervise.Claim{inPod("pod-a"), inPod("pod-b")}, held: true, want: walkOwnsSplitPods},
		{name: "a claim records a process in the pod", group: []supervise.Claim{{}, inPod("pod-a")}, held: true,
			want: walkOwnsRecordedPod, pod: "pod-a"},
		{name: "a claim's launch waits on the pod", group: []supervise.Claim{{AwaitsPod: locator("pod-a")}},
			want: walkOwnsRecordedPod, pod: "pod-a"},
		{name: "a round is open over a pod no claim records", group: []supervise.Claim{{UpdateRound: supervise.PodRound("pod-gone")}},
			held: true, want: walkOwnsPodlessRound},
		{name: "a pause's hold keeps a pod no claim records", group: []supervise.Claim{{}}, held: true, want: walkOwnsHeldPod},
		{name: "a pause's hold keeps a pod with no live claim", held: true, want: walkOwnsHeldPod},
	}
	for _, row := range rows {
		if got, pod := walkOwnsPod(row.group, row.held); got != row.want || pod != row.pod {
			t.Errorf("%s: walkOwnsPod answers %d with the pod %q, want %d with the pod %q", row.name, got, pod, row.want, row.pod)
		}
	}
}
