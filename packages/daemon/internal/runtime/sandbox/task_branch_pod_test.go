package sandbox

import (
	"testing"
	"time"
)

// workingCopyContracts are the contracts the tests below read a pod's record of its maker against:
// the first contract whose `legion` runs `legion working-copy` at 235, above the floor 230 and
// below this daemon's 240.
var workingCopyContracts = Contracts{Daemon: 240, Floor: 230, FirstFloor: 219, WorkingCopy: 235}

// A start whose role runs `legion working-copy` waits for a live issue pod whose record of its
// maker is below the first contract whose `legion` runs it (PodLacksWorkingCopy,
// Contracts.BelowWorkingCopy, read through IssuePodContract): such a pod
// answers its uid and true, and so does a pod that records no maker, which counts as made at the
// first floor. A pod recorded at that contract answers false on the configured image and on
// another image alike, since the image decides nothing. Each row is a fresh rig over the tester's
// pod, read by a daemon restarted under workingCopyContracts, with the image of the row.
func TestAPodBelowTheWorkingCopyCommandEntryLacksTheCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recorded, image string
		lacks                 bool
	}{
		{name: "recorded below the entry", recorded: "234", lacks: true},
		{name: "recording no maker", recorded: "", lacks: true},
		{name: "recorded at the entry", recorded: "235"},
		{name: "recorded at the entry, on another image than the configured one", recorded: "235", image: nextImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			r2 := restartedOver(t, g, loc, func(o *Options) {
				o.Contracts = workingCopyContracts
				if tc.image != "" {
					o.Image = tc.image
				}
			})
			holdContract(t, g, r2, loc.Sandbox.Name, tc.recorded)
			if _, drifted := imageDrift(r2.storedPod(loc.Sandbox.Name), r2.image); drifted != (tc.image != "") {
				t.Fatalf("the pod's image drifted %t, want %t, or this row proves nothing of the image", drifted, tc.image != "")
			}
			uid, lacks := r2.PodLacksWorkingCopy(testTree)
			if lacks != tc.lacks || (lacks && uid != loc.Sandbox.PodUID) || (!lacks && uid != "") {
				t.Errorf("PodLacksWorkingCopy of a pod recorded at %q under %+v = %q, %t; want %t, naming the pod %s where true",
					tc.recorded, workingCopyContracts, uid, lacks, tc.lacks, loc.Sandbox.PodUID)
			}
		})
	}
}

// A pod its node never started, past its start bound (neverStarted, startBound), is not live
// (IssuePodContract): a launch would replace it rather than keep it, so PodLacksWorkingCopy answers
// false for it although it records a maker below the working-copy-command entry, and no start
// whose role runs that command waits on it. Within its start bound the same pod is live and lacks
// the command.
func TestAPodItsNodeNeverStartedPastItsBoundLacksNoWorkingCopyCommand(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Contracts = workingCopyContracts })
	name := loc.Sandbox.Name
	holdContract(t, g, r2, name, "234")
	unstarted := g.pod(name)
	g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
	g.eventually("the pod store to see the pod on its node", func() bool {
		pod := r2.storedPod(name)
		return pod != nil && pod.Spec.NodeName == unstartedNode
	})
	if uid, lacks := r2.PodLacksWorkingCopy(testTree); !lacks || uid != loc.Sandbox.PodUID {
		t.Fatalf("PodLacksWorkingCopy within the start bound = %q, %t; want %q, true", uid, lacks, loc.Sandbox.PodUID)
	}

	g.advance(r2.startBound(g.sandbox(name)) + time.Minute)
	if uid, lacks := r2.PodLacksWorkingCopy(testTree); lacks || uid != "" {
		t.Errorf("PodLacksWorkingCopy of a pod its node never started, past its start bound = %q, %t; want \"\", false: a launch replaces that pod", uid, lacks)
	}
}

// A zero WorkingCopy entry holds no pod below it (Contracts.WorkingCopy, Contracts.BelowWorkingCopy),
// including a pod whose recorded contract is empty or unreadable, a negative record, and a pod
// that records no maker.
func TestAZeroWorkingCopyEntryHoldsNoPodBelowIt(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 240, Floor: 230, FirstFloor: 219, WorkingCopy: 0}
	for _, tc := range []struct {
		name string
		pod  PodContract
	}{
		{name: "unreadable contract", pod: PodContract{Present: true, Recorded: "not-a-number"}},
		{name: "empty recorded contract", pod: PodContract{Present: true, Recorded: ""}},
		{name: "negative recorded contract", pod: PodContract{Present: true, Recorded: "-1"}},
		{name: "recording no maker", pod: PodContract{Present: false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := contracts.BelowWorkingCopy(tc.pod); got {
				t.Errorf("Contracts%+v.BelowWorkingCopy(%+v) = true, want false: zero holds no pod below it", contracts, tc.pod)
			}
		})
	}
}
