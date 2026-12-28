package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const keptSandboxUID = "uid-sandbox-kept"

func volumeResetTaken(r *podUpdateRig, operation, pod string) runtime.TakenPod {
	return runtime.TakenPod{Operation: operation, Claim: r.tokens[claim.RoleImplementer], Issue: podUpdateIssue, PodUID: pod,
		Why: "the launch replaces the issue's Sandbox and the volume it keeps (the volume carries the reset mark)",
		Act: runtime.VolumeAct(keptSandboxUID)}
}

func TestALaunchsVolumeRecordSettlesOnlyOnceItsSandboxIsGone(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.rt.ScriptSuspendedOver(podUpdatePod)
	taken := volumeResetTaken(rig, "launch-reset-1", "")
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
	}

	for range roundSweeps {
		rig.tick()
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records while the Sandbox and its kept volume stand, want the launch's record standing", records)
	}

	rig.rt.ScriptSandboxGone(keptSandboxUID)
	for range roundSweeps {
		rig.tick()
	}
	rig.s.tellLaunchTook(rig.ctx, taken)
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the Sandbox deletion = %d, want none", records)
	}
}

func TestALaunchsVolumeRecordOverASuspendedSandboxStandsAndTellsNothing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.rt.ScriptSuspendedOver(podUpdatePod)
	rig.rt.ScriptSandboxSuspended(keptSandboxUID)
	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "launch-reset-1", "")); err != nil {
		t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
	}
	for range roundSweeps {
		rig.tick()
	}
	if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
		t.Fatalf("the architect was told %+v while the Sandbox stands suspended with its kept volume, want nothing", told)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records while the Sandbox stands suspended with its kept volume, want the launch's record standing", records)
	}
}

func TestALaunchsVolumeRecordWhoseSandboxRunsALivePodIsForgotten(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "launch-reset-1", podUpdatePod)); err != nil {
		t.Fatalf("record the launch's delete of the Sandbox and its volume: %v", err)
	}
	for range roundSweeps {
		rig.tick()
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records while the Sandbox runs its live pod on the volume, want the launch's forgotten", records)
	}
}
