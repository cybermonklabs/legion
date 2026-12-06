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
// roles' isolated clones; it gates only those roles, not the project's general floor.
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

// reviewCloneDrift adds to drifted a reason for each of roles that needs the ReviewRoles capability
// (needsReviewRolesCapability) of a pod whose template records pod (reviewRolesGap). The built-in
// reviewer uses the floor alone.
func (r *Runtime) reviewCloneDrift(drifted runtime.DriftReasons, pod PodContract, roles []claim.Role) runtime.DriftReasons {
	for _, role := range roles {
		if r.needsReviewRolesCapability(role) && r.contracts.BelowReviewRoles(pod) {
			drifted = drifted.Union(r.reviewRolesGap(role))
		}
	}
	return drifted
}

// needsReviewRolesCapability is whether a launch of role needs the ReviewRoles capability of the
// pod it runs in: a deployment role of type review that this runtime gives its own clone
// (reviewClone), and never the built-in reviewer, whose own clone every pod at or above the floor
// makes (Contracts.Below). A launch of such a role (reviewerAwaitsFloor), the drift read
// (reviewCloneDrift) and the targeted read (PodLacksReviewClone) each ask it.
func (r *Runtime) needsReviewRolesCapability(role claim.Role) bool {
	return role != claim.RoleReviewer && r.reviewClone(role)
}

// reviewRolesGap is the one reason for role, which needs the ReviewRoles capability
// (needsReviewRolesCapability), in a pod made below it (Contracts.BelowReviewRoles): the reason a
// launch of role into that pod waits by (reviewerAwaitsFloor) and the reason the drift read gives
// (reviewCloneDrift).
func (r *Runtime) reviewRolesGap(role claim.Role) runtime.DriftReason {
	return runtime.DriftReason{Kind: runtime.DriftRoles,
		Text: fmt.Sprintf("review role %s needs clone capability %d", role, r.contracts.ReviewRoles)}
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

// BelowReviewRoles is whether pod, whose template records its maker's contract, was made below c's
// ReviewRoles, so its role-init and launcher cannot be shown to give a deployment review role its
// own clone: the rule a launch of such a role waits by (reviewerAwaitsFloor,
// Runtime.PodLacksReviewClone) and the drift read gives that role's reason by (reviewCloneDrift).
// It reads the record as every capability is read (belowCapability). A zero ReviewRoles holds no
// pod below it.
func (c Contracts) BelowReviewRoles(pod PodContract) bool {
	return c.belowCapability(pod, c.ReviewRoles)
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

// PodLacksReviewClone satisfies runtime.IssuePodReviewClones: the uid of the issue's live pod
// (IssuePodContract) whose record of its maker is below the ReviewRoles capability that a launch of
// role needs (needsReviewRolesCapability, Contracts.BelowReviewRoles), and true; "" and false for a
// role that needs no such capability, the built-in reviewer among them, and where the issue has no
// Sandbox, no live pod, or a pod recorded at or above that capability. It reads the informers'
// stores and the runtime's clock alone, as PodLacksTaskBranch does.
func (r *Runtime) PodLacksReviewClone(issue string, role claim.Role) (string, bool) {
	if !r.needsReviewRolesCapability(role) {
		return "", false
	}
	pod, live := r.IssuePodContract(issue)
	if !live || !r.contracts.BelowReviewRoles(pod) {
		return "", false
	}
	return pod.Pod, true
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
