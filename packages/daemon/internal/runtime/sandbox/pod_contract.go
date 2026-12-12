package sandbox

import (
	"fmt"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// contractAnnotation records on a pod template's metadata the daemon API contract of the daemon
// that made the pod (Contracts.Daemon, api.DaemonAPIVersion()). It is written where the template is
// built (podTemplate), so every pod this release makes carries it, and read against the floor
// (floorDrift). A template that carries none was made by a daemon before the record existed.
const contractAnnotation = "legion.dev/daemon-api-version"

// Contracts is what a pod's record of its maker is read against (floorDrift). Daemon is the
// contract this daemon speaks (api.DaemonAPIVersion()), which each pod it makes records
// (contractAnnotation). Floor is the oldest contract whose pods it can still run roles in
// (api.DaemonAPIFloor). FirstFloor is the contract a pod that records none counts as made at
// (api.DaemonAPIFirstFloor): it stands for every daemon before the record existed. TaskBranch is
// the first contract whose pods' shim adopts a task's own branch (api.DaemonAPITaskBranchAdoption,
// BelowTaskBranch), MergedHeads the first whose pods' shim and launcher leave a workspace read's
// merged heads out of the work they count (api.DaemonAPIWorkspaceMergedHeads, BelowMergedHeads),
// and ResumeInCWD the task-branch entry, from which pods' Oh My Pi is known to take --resume-in-cwd
// (api.DaemonAPITaskBranchAdoption, BelowResumeInCWD); zero holds no pod below any of them.
type Contracts struct{ Daemon, Floor, FirstFloor, TaskBranch, MergedHeads, ResumeInCWD int }

// floorDrift is the floor's reason for a pod whose template's annotations are annotations, and
// whether the pod was made below the floor, by the floor rule (Contracts.Below) under this
// runtime's contracts.
func (r *Runtime) floorDrift(annotations map[string]string) (runtime.DriftReason, bool) {
	raw, recorded := annotations[contractAnnotation]
	return r.contracts.Below(PodContract{Recorded: raw, Present: recorded})
}

// PodContract is the contract a pod's template records its maker at (contractAnnotation): Pod is
// the pod's uid, where the reading names one; Recorded is the value as the template holds it, and
// Present whether the template holds one at all.
type PodContract struct {
	Pod      string
	Recorded string
	Present  bool
}

// Below is the floor's reason for pod, whose template records its maker's contract, and whether
// the pod was made below c's floor, as the drift read (floorDrift) checks for every role.
// A pod that records no contract counts as made at the first floor, so
// the move onto the release that began the record replaces no pod, and a later floor above the
// first replaces such a pod. A pod recorded above this daemon's own contract, after a pin moved
// back, is above the floor and gets no reason: a newer daemon's pod is no pod this one has
// declared it cannot serve. A record this daemon cannot read as a number is read as below the
// floor, since nothing shows the pod's maker is one this daemon can serve.
func (c Contracts) Below(pod PodContract) (runtime.DriftReason, bool) {
	floor := c.Floor
	if !pod.Present {
		if c.FirstFloor >= floor {
			return runtime.DriftReason{}, false
		}
		return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract (no record, read as the first floor %d), below the floor %d",
			c.FirstFloor, floor)}, true
	}
	made, err := strconv.Atoi(pod.Recorded)
	if err != nil {
		return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract %q (cannot be read), below the floor %d", pod.Recorded, floor)}, true
	}
	if made >= floor {
		return runtime.DriftReason{}, false
	}
	return runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract %d, below the floor %d", made, floor)}, true
}

// BelowTaskBranch is whether pod, whose template records its maker's contract, was made below c's
// TaskBranch, so its shim cannot adopt the working copy of a task's own branch: the rule a start of
// a step on such a branch waits by (Runtime.PodLacksTaskBranch), read by belowEntry.
func (c Contracts) BelowTaskBranch(pod PodContract) bool {
	return c.belowEntry(c.TaskBranch, pod)
}

// BelowMergedHeads is whether pod, whose template records its maker's contract, was made below c's
// MergedHeads, so its shim and launcher ignore a workspace read's merged heads and count a
// squash-merged pull request's final head as work: the rule the daemon's drift read of such a pod
// takes (Runtime.PodLacksMergedHeads), read by belowEntry.
func (c Contracts) BelowMergedHeads(pod PodContract) bool {
	return c.belowEntry(c.MergedHeads, pod)
}

// BelowResumeInCWD is whether pod, whose template records its maker's contract, was made below c's
// ResumeInCWD, the task-branch adoption entry, read by belowEntry. That entry's image already pins
// an Oh My Pi that takes --resume-in-cwd, and the image probe requires the image's plugin to declare
// the daemon's own contract (ImageProbe.Contract). Later image pins also take the flag, so a pod
// alive at rollout recorded at or above that entry resumes with it, even on another image.
// A pod below it, or recording none, may run an Oh My Pi without the flag, so an Oh My Pi resume
// into it is refused unless it runs the configured image this daemon's own probe passed
// (resumeDirectoryUnknown), and the claim starts a fresh agent there instead.
func (c Contracts) BelowResumeInCWD(pod PodContract) bool {
	return c.belowEntry(c.ResumeInCWD, pod)
}

// belowEntry is whether pod was made below entry, the number of a contract entry from which a
// pod's own binaries do something an older pod's cannot. It reads the record as Below does: a pod
// that records no contract counts as made at the first floor, which stands below every entry since
// the record began, and a record this daemon cannot read as a number is below, since nothing shows
// the pod's maker is at the entry. A pod recorded at or above entry is not below, whatever image
// it runs. A zero entry holds no pod below it.
func (c Contracts) belowEntry(entry int, pod PodContract) bool {
	if entry <= 0 {
		return false
	}
	if !pod.Present {
		return c.FirstFloor < entry
	}
	made, err := strconv.Atoi(pod.Recorded)
	return err != nil || made < entry
}
