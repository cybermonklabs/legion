package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestALaunchRecordsItsReplacementBeforeActingAndSettlesItAfterward(t *testing.T) {
	t.Parallel()
	for _, withPod := range []bool{false, true} {
		name := "pod"
		if withPod {
			name = "sandbox-and-pod"
		}
		t.Run(name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			holder := &launchRounds{}
			holder.bind(rig.s.roundPodEndsAtLaunch, rig.s.roundPodLastWordAtLaunch, rig.s.recordLaunchTakes, rig.s.tellLaunchTook)
			taken := movedFacetTaken(rig, "launch-op-"+name)
			if withPod {
				taken.Act, taken.WithPod = runtime.VolumeAct(keptSandboxUID), true
			}
			invalid := taken
			invalid.Operation = ""
			if err := holder.takes(rig.ctx, invalid); err == nil {
				t.Fatal("launch without an operation identity was recorded")
			}
			if err := holder.takes(rig.ctx, taken); err != nil {
				t.Fatalf("record the launch's replacement: %v", err)
			}
			rows, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
			if err != nil || len(rows) != 1 {
				t.Fatalf("pending replacements = %+v, %v, want one", rows, err)
			}
			row := rows[0]
			if row.Operation != taken.Operation || row.Issue != taken.Issue || row.PodUID != taken.PodUID ||
				row.Act != taken.Act || row.WithPod != taken.WithPod {
				t.Fatalf("pending replacement = %+v, want identity of %+v", row, taken)
			}
			holder.took(rig.ctx, taken)
			holder.took(rig.ctx, taken)
			if records := rig.replacementRecords(); records != 0 {
				t.Fatalf("pending replacements after duplicate completion = %d, want none", records)
			}
		})
	}
}

func (r *podUpdateRig) replacementRecords() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from pod_replacements`).Scan(&n); err != nil {
		r.t.Fatalf("count the records of pod replacements: %v", err)
	}
	return n
}

func movedFacetTaken(r *podUpdateRig, operation string) runtime.TakenPod {
	return runtime.TakenPod{Operation: operation, Claim: r.tokens[claim.RoleImplementer], Issue: podUpdateIssue, PodUID: podUpdatePod,
		Why: "a facet of the pod that is fixed for its life moved, so the launching role cannot start in that pod",
		Act: runtime.PodAct(podUpdatePod)}
}
