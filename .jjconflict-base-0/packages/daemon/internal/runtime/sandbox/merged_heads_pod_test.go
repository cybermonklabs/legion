package sandbox

import "testing"

var mergedHeadsContracts = Contracts{Daemon: 250, Floor: 230, FirstFloor: 219, ResumeInCWD: 235, MergedHeads: 245}

func TestBelowMergedHeadsReadsThePodsRecordOfItsMaker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pod   PodContract
		below bool
	}{
		{name: "recorded below the entry, above the resume entry", pod: PodContract{Present: true, Recorded: "240"}, below: true},
		{name: "recorded at the entry", pod: PodContract{Present: true, Recorded: "245"}},
		{name: "recorded above the entry", pod: PodContract{Present: true, Recorded: "246"}},
		{name: "recording no maker", pod: PodContract{}, below: true},
		{name: "an unreadable record", pod: PodContract{Present: true, Recorded: "not-a-number"}, below: true},
		{name: "an empty record", pod: PodContract{Present: true, Recorded: ""}, below: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mergedHeadsContracts.BelowMergedHeads(tc.pod); got != tc.below {
				t.Errorf("Contracts%+v.BelowMergedHeads(%+v) = %t, want %t", mergedHeadsContracts, tc.pod, got, tc.below)
			}
		})
	}

	zero := mergedHeadsContracts
	zero.MergedHeads = 0
	for _, pod := range []PodContract{
		{Present: true, Recorded: "1"},
		{Present: true, Recorded: "not-a-number"},
		{},
	} {
		if zero.BelowMergedHeads(pod) {
			t.Errorf("Contracts%+v.BelowMergedHeads(%+v) = true, want false: a zero entry holds no pod below it", zero, pod)
		}
	}
}

func TestAPodBelowTheWorkspaceMergedHeadsEntryLacksIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recorded, image string
		lacks                 bool
	}{
		{name: "recorded below the entry", recorded: "244", lacks: true},
		{name: "recording no maker", recorded: "", lacks: true},
		{name: "recorded at the entry", recorded: "245"},
		{name: "recorded at the entry, on another image than the configured one", recorded: "245", image: nextImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			r2 := restartedOver(t, g, loc, func(o *Options) {
				o.Contracts = mergedHeadsContracts
				if tc.image != "" {
					o.Image = tc.image
				}
			})
			holdContract(t, g, r2, loc.Sandbox.Name, tc.recorded)
			if _, drifted := imageDrift(r2.storedPod(loc.Sandbox.Name), r2.image); drifted != (tc.image != "") {
				t.Fatalf("the pod's image drifted %t, want %t, or this row proves nothing of the image", drifted, tc.image != "")
			}
			uid, lacks := r2.PodLacksMergedHeads(testTree)
			if lacks != tc.lacks || (lacks && uid != loc.Sandbox.PodUID) || (!lacks && uid != "") {
				t.Errorf("PodLacksMergedHeads of a pod recorded at %q under %+v = %q, %t; want %t, naming the pod %s where true",
					tc.recorded, mergedHeadsContracts, uid, lacks, tc.lacks, loc.Sandbox.PodUID)
			}
		})
	}
}
