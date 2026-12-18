package daemon

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// The warm wake live proof (scripts/e2e/warm-wake-kind.sh, whose driver is warm_wake_live_test.go,
// built with -tags e2e) writes its legion.yaml and builds its Sandbox runtime with what is here,
// in issue_pod_start_kind_test.go and in burstable_kind_test.go. They are untagged so `go test`
// holds them to the loader's and the runtime's current contracts on every run.

// warmWakeLiveProject is the proof's project; its one issue is WARM-1 (warmWakeLiveIssue), which
// the proof starts cold, releases and wakes.
const warmWakeLiveProject = "WARM"

const warmWakeLiveIssue = warmWakeLiveProject + "-1"

// warmWakeLiveStorageClass and warmWakeLiveSnapshotClass are the StorageClass and the
// VolumeSnapshotClass of the CSI hostpath driver the proof's script installs
// (scripts/e2e/lib/kind-csi-hostpath.sh): the issue volumes, the repository cache's and the warm
// fill's are on the first, and the warm snapshot names the second.
const (
	warmWakeLiveStorageClass  = "csi-hostpath-sc"
	warmWakeLiveSnapshotClass = "csi-hostpath-snapclass"
)

// warmWakeLiveBlock is the proof's runtime.kubernetes members beside the ones every kind proof
// writes: the issue-pod start proof's reservations (issuePodStartLiveResources), so the cold start
// here is that proof's second pod's, and warm_volumes on, from the first launch, which finds no
// warm snapshot and starts on an empty volume, to the wake, which finds the one the proof made.
const warmWakeLiveBlock = issuePodStartLiveResources + "    warm_volumes: true\n"

// warmWakeLiveSetupDone is the line the proof's setup command prints once its sleep is over
// (warmWakeLiveBlockFor), which the driver reads the end of the setup by.
const warmWakeLiveSetupDone = "legion-e2e-setup-done"

// warmWakeLiveBlockFor is warmWakeLiveBlock with roles_during_fill on where rolesDuringFill is
// set, and, where setupSleep is above 0, a runtime.kubernetes.setup command that sleeps that many
// seconds, a stand-in for a deployment's skills setup, and then prints warmWakeLiveSetupDone.
func warmWakeLiveBlockFor(rolesDuringFill bool, setupSleep int) string {
	block := warmWakeLiveBlock
	if rolesDuringFill {
		block += "    roles_during_fill: true\n"
	}
	if setupSleep > 0 {
		block += "    setup: [/bin/sh, -c, 'sleep " + strconv.Itoa(setupSleep) + "; echo " + warmWakeLiveSetupDone + "']\n"
	}
	return block
}

// The warm wake proof's legion.yaml passes the daemon's loader and builds its runtime as its
// driver does before it reaches the cluster (kindProofOptionsOn), with its issue volumes on the
// CSI class that takes snapshots and warm_volumes on.
func TestTheWarmWakeKindProofBuildsItsRuntimeFromItsConfiguration(t *testing.T) {
	t.Parallel()
	opts := kindProofOptionsOn(t, warmWakeLiveProject, "warm-wake", warmWakeLiveStorageClass, ghrepo.MustParse("rust-lang/crates.io-index"), "master",
		warmWakeLiveBlock, nil, warmWakeLiveIssue)
	if !opts.WarmVolumes || opts.StorageClass != warmWakeLiveStorageClass {
		t.Errorf("the proof's runtime has warm volumes %t on the class %q, want true on %q", opts.WarmVolumes, opts.StorageClass, warmWakeLiveStorageClass)
	}
}

// The block of an overlap run (warmWakeLiveBlockFor) passes the loader and reaches the runtime:
// roles_during_fill on, and the setup command that sleeps and then prints its line.
func TestTheWarmWakeKindProofsOverlapBlockReachesItsRuntime(t *testing.T) {
	t.Parallel()
	opts := kindProofOptionsOn(t, warmWakeLiveProject, "warm-wake", warmWakeLiveStorageClass, ghrepo.MustParse("rust-lang/crates.io-index"), "master",
		warmWakeLiveBlockFor(true, 9), nil, warmWakeLiveIssue)
	if want := []string{"/bin/sh", "-c", "sleep 9; echo " + warmWakeLiveSetupDone}; !opts.RolesDuringFill || !opts.WarmVolumes || !slices.Equal(opts.Setup, want) {
		t.Errorf("the overlap block reaches the runtime as roles_during_fill %t, warm volumes %t and setup %q, want true, true and %q", opts.RolesDuringFill, opts.WarmVolumes, opts.Setup, want)
	}
	if off := kindProofOptionsOn(t, warmWakeLiveProject, "warm-wake", warmWakeLiveStorageClass, ghrepo.MustParse("rust-lang/crates.io-index"), "master",
		warmWakeLiveBlockFor(false, 0), nil, warmWakeLiveIssue); off.RolesDuringFill || len(off.Setup) != 0 {
		t.Errorf("the plain block reaches the runtime as roles_during_fill %t and setup %q, want false and none", off.RolesDuringFill, off.Setup)
	}
}
