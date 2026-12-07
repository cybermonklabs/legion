package sandbox

import (
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodTaskBranches = (*Runtime)(nil)
	_ runtime.IssuePodReviewClones = (*Runtime)(nil)
)

// contractAnnotation records on a pod template's metadata the daemon API contract of the daemon
// that made the pod (Contracts.Daemon, api.DaemonAPIVersion()). It is written where the template is
// built (podTemplate), so every pod this release makes carries it, and read against the floor
// (Contracts.Below). A template that carries none was made by a daemon before the record existed.
const contractAnnotation = "legion.dev/daemon-api-version"

// Contracts is what a pod's record of its maker is read against (Contracts.Below). Daemon is the
// contract this daemon speaks (api.DaemonAPIVersion()), which each pod it makes records
// (contractAnnotation). Floor is the oldest contract whose pods it can still run roles in
// (api.DaemonAPIFloor). FirstFloor is the contract a pod that records none counts as made at
// (api.DaemonAPIFirstFloor): it stands for every daemon before the record existed. TaskBranch is
// the first contract whose pods' shim adopts a task's own branch (api.DaemonAPITaskBranchAdoption,
// BelowTaskBranch); zero holds no pod below it. ReviewRoles is the capability for deployment review
// roles' isolated clones (ReviewRolesGap); it gates only those roles, not the project's general
// floor.
type Contracts struct{ Daemon, Floor, FirstFloor, TaskBranch, ReviewRoles int }

// PodContract is the contract a pod's template records its maker at (contractAnnotation): Pod is
// the pod's uid, where the reading names one; Recorded is the value as the template holds it, and
// Present whether the template holds one at all.
type PodContract struct {
	Pod      string
	Recorded string
	Present  bool
}

// templateContract is the contract a pod template whose annotations are annotations records its
// maker at (contractAnnotation), naming no pod.
func templateContract(annotations map[string]string) PodContract {
	raw, present := annotations[contractAnnotation]
	return PodContract{Recorded: raw, Present: present}
}

// reviewCloneDrift adds to drifted the reason of each of roles that this runtime gives its own
// clone (reviewClone) and that waits in a pod whose template records pod (Contracts.ReviewRolesGap).
func (r *Runtime) reviewCloneDrift(drifted runtime.DriftReasons, pod PodContract, roles []claim.Role) runtime.DriftReasons {
	for _, role := range roles {
		if !r.reviewClone(role) {
			continue
		}
		if reason, gap := r.contracts.ReviewRolesGap(pod, role); gap {
			drifted = drifted.Union(reason)
		}
	}
	return drifted
}

// Below is the floor's reason for pod, whose template records its maker's contract, and whether
// the pod was made below c's floor: the one floor rule, which the drift read (Runtime.drift), a
// reviewer's launch (reviewerAwaitsFloor) and the daemon's reviewer rule (internal/daemon's
// reviewerPods) each read. A pod that records no contract counts as made at the first floor, so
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
// a step on such a branch waits by (Runtime.PodLacksTaskBranch). It reads the record as every
// capability is read (belowCapability). A zero TaskBranch holds no pod below it.
func (c Contracts) BelowTaskBranch(pod PodContract) bool {
	return c.belowCapability(pod, c.TaskBranch)
}

// ReviewRolesGap is the one rule for a review role's own clone in a pod made below c's ReviewRoles:
// the reason a start of role waits by in pod, whose template records its maker's contract, and
// whether it waits. The built-in reviewer never waits here: the floor alone governs it (Below),
// since every pod at or above the floor makes its clone. Any other role waits where pod was made
// below ReviewRoles, read as every capability is read (belowCapability), so its role-init and
// launcher cannot be shown to give that role its own clone. The reason names the role, the
// capability and the contract the pod records: no record, a record that cannot be read, or the
// number. A launch (reviewerAwaitsFloor), the drift read (reviewCloneDrift), the targeted read
// (Runtime.PodLacksReviewClone) and the daemon's waits (internal/daemon's reviewerPods) each read
// it. Each of them first checks that role works in its own clone. A zero ReviewRoles holds no pod
// below it.
func (c Contracts) ReviewRolesGap(pod PodContract, role claim.Role) (runtime.DriftReason, bool) {
	minimum := c.ReviewRoles
	if role == claim.RoleReviewer || minimum <= 0 {
		return runtime.DriftReason{}, false
	}
	if !pod.Present {
		if c.FirstFloor >= minimum {
			return runtime.DriftReason{}, false
		}
		return runtime.DriftReason{Kind: runtime.DriftRoles, Text: fmt.Sprintf("review role %s needs clone capability %d, and its pod was made at contract (no record, read as the first floor %d)",
			role, minimum, c.FirstFloor)}, true
	}
	made, err := strconv.Atoi(pod.Recorded)
	if err != nil {
		return runtime.DriftReason{Kind: runtime.DriftRoles, Text: fmt.Sprintf("review role %s needs clone capability %d, and its pod was made at contract %q (cannot be read)",
			role, minimum, pod.Recorded)}, true
	}
	if made >= minimum {
		return runtime.DriftReason{}, false
	}
	return runtime.DriftReason{Kind: runtime.DriftRoles, Text: fmt.Sprintf("review role %s needs clone capability %d, and its pod was made at contract %d",
		role, minimum, made)}, true
}

// belowCapability is whether pod was made below minimum, the first contract whose pods carry a
// capability, read as Below reads the floor: a pod that records no contract counts as made at the
// first floor, which stands below every entry since the record began, and a record this daemon
// cannot read as a number is below, since nothing shows the pod carries the capability. A pod
// recorded at or above minimum is not below, whatever image it runs. A minimum of zero or less holds
// no pod below it.
func (c Contracts) belowCapability(pod PodContract, minimum int) bool {
	if minimum <= 0 {
		return false
	}
	if !pod.Present {
		return c.FirstFloor < minimum
	}
	made, err := strconv.Atoi(pod.Recorded)
	return err != nil || made < minimum
}

// PodLacksTaskBranch satisfies runtime.IssuePodTaskBranches: the uid of the issue's live pod
// (IssuePodContract, the reading the reviewer's floor rule takes) whose record of its maker is below
// the first contract whose shim adopts a task's own branch, or records no maker (an older daemon's
// pod), and true (Contracts.BelowTaskBranch); "" and false where the issue has no Sandbox, no live
// pod, or a pod recorded at or above that contract, whatever image it runs. It reads the informers'
// stores and the runtime's clock alone, and makes no API call, as PodLacks does.
func (r *Runtime) PodLacksTaskBranch(issue string) (string, bool) {
	pod, live := r.IssuePodContract(issue)
	if !live || !r.contracts.BelowTaskBranch(pod) {
		return "", false
	}
	return pod.Pod, true
}

// PodLacksReviewClone satisfies runtime.IssuePodReviewClones: for role, which this runtime gives
// its own clone (reviewClone), the uid of the issue's live pod (IssuePodContract) in which role
// waits for that clone, the one reason it waits by, and true (Contracts.ReviewRolesGap). It answers
// "", no reason and false for a role with no clone of its own, for a role the rule holds no wait
// for, the built-in reviewer among them, and where the issue has no Sandbox, no live pod, or a pod
// recorded at or above the ReviewRoles capability. It reads the informers' stores and the
// runtime's clock alone, as PodLacksTaskBranch does.
func (r *Runtime) PodLacksReviewClone(issue string, role claim.Role) (string, runtime.DriftReason, bool) {
	if !r.reviewClone(role) {
		return "", runtime.DriftReason{}, false
	}
	pod, live := r.IssuePodContract(issue)
	if !live {
		return "", runtime.DriftReason{}, false
	}
	reason, lacks := r.contracts.ReviewRolesGap(pod, role)
	if !lacks {
		return "", runtime.DriftReason{}, false
	}
	return pod.Pod, reason, true
}

// IssuePodContract is the contract the live pod of issue's Sandbox records its maker at
// (contractAnnotation, read from the stored Sandbox's pod template), with that pod's uid, and
// whether a live pod is there to read: the daemon reads it before it hands a reviewer a task, and
// at each sweep, against its own floor (Contracts.Below), since a reviewer works only in a pod at
// or above the floor (internal/daemon's reviewerPods), and PodLacksTaskBranch reads it against
// the first contract whose shim adopts a task's own branch (Contracts.BelowTaskBranch). live is
// false where the Sandbox holds no pod a launch would keep, by the one reading relaunch keeps a pod
// by (podLiveness): no Sandbox, a suspended one, no pod of its own, a pod that ended, whose init
// container failed, or that its node has not started past its start bound, the longer one of a
// Sandbox that owns a kept volume (startBoundFor). A launch then makes a fresh pod, which records
// this daemon's contract. It is the informer's store and no decode (storedObject), as IssuePod is.
func (r *Runtime) IssuePodContract(issue string) (PodContract, bool) {
	name, err := issueSandboxName(r.project, issue)
	if err != nil {
		return PodContract{}, false
	}
	u, err := r.storedObject(name)
	if err != nil || u == nil {
		return PodContract{}, false
	}
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
	pod := r.storedPod(name)
	if liveness := r.podLiveness(pod, u.GetUID(), mode == modeSuspended, storedOwnsKeptVolume(u)); !liveness.live || liveness.stuck {
		return PodContract{}, false
	}
	recorded, present, _ := unstructured.NestedString(u.Object, "spec", "podTemplate", "metadata", "annotations", contractAnnotation)
	return PodContract{Pod: string(pod.UID), Recorded: recorded, Present: present}, true
}
