package sandbox

import (
	"context"
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodTaskBranches  = (*Runtime)(nil)
	_ runtime.IssuePodMergedHeads   = (*Runtime)(nil)
	_ runtime.IssuePodReviewCommits = (*Runtime)(nil)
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
// BelowTaskBranch), MergedHeads the first whose pods' shim and launcher leave a workspace read's
// merged heads out of the work they count (api.DaemonAPIWorkspaceMergedHeads, BelowMergedHeads),
// and ResumeInCWD the task-branch entry, from which pods' Oh My Pi is known to take --resume-in-cwd
// (api.DaemonAPITaskBranchAdoption, BelowResumeInCWD); zero holds no pod below any of them.
// ReviewRoles is the first contract whose pods' role-init prepares the recorded review commits,
// and tells LEGION_REVIEW_GIT, for every role the runtime tells LEGION_REVIEW_HEAD, not for the
// built-in reviewer alone (api.DaemonAPIReviewRoles, ReviewRolesGap); it gates only each role of
// type review that the deployment or the issue's plan defines (the plan's type decides for a name
// both define), not the project's general floor.
type Contracts struct{ Daemon, Floor, FirstFloor, TaskBranch, MergedHeads, ResumeInCWD, ReviewRoles int }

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

// reviewRolesDrift adds to drifted the reason of each of roles that waits in a pod whose template
// records pod (Contracts.ReviewRolesGap) and that is a review role on issue (launchReviewRole, for
// launch, the launch whose process the drift is read for). The role's definition is asked only for
// a role the pod's record holds below the capability, so a pod at or above it asks nothing. A read
// that fails is the error.
func (r *Runtime) reviewRolesDrift(ctx context.Context, drifted runtime.DriftReasons, pod PodContract, launch launchAt, issue string, roles []claim.Role) (runtime.DriftReasons, error) {
	for _, role := range roles {
		reason, gap := r.contracts.ReviewRolesGap(pod, role)
		if !gap {
			continue
		}
		reviews, err := r.launchReviewRole(ctx, launch, issue, role)
		if err != nil {
			return nil, err
		}
		if reviews {
			drifted = drifted.Union(reason)
		}
	}
	return drifted, nil
}

// launchAt is one launch of a claim: the claim and the generation of the process the launch starts
// (runtime.SpawnSpec.Generation, which the process's locator names, runtime.SandboxLocator). The
// zero value is no launch: a reading by the issue alone (IssuePodDrift).
type launchAt struct {
	claim      claim.Token
	generation uint64
}

// keptReview is what the runtime keeps of one launch of a claim (Runtime.reviewRoles): its
// generation, and whether each role it was asked about is a review role on the claim's issue.
type keptReview struct {
	generation uint64
	roles      map[claim.Role]bool
}

// keepReviewRole keeps reviews, whether role is a review role on the issue of launch's claim, for
// that launch (Runtime.reviewRoles): beside what it keeps of the same launch, and in place of what
// it keeps of any other launch of the claim, so it keeps one launch of each claim.
func (r *Runtime) keepReviewRole(launch launchAt, role claim.Role, reviews bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept, ok := r.reviewRoles[launch.claim]
	if !ok || kept.generation != launch.generation {
		kept = keptReview{generation: launch.generation, roles: map[claim.Role]bool{}}
	}
	kept.roles[role] = reviews
	r.reviewRoles[launch.claim] = kept
}

// launchReviewRole is whether role is a review role on issue for the process of launch: the answer
// the runtime keeps for that launch (keepReviewRole), which the launch recorded for its own role
// (relaunch), else one read (reviewRole) that is then kept, as for a process a restart adopted. So
// the drift, which the sweep asks of every claim at every tick (PodDrift), asks the store at most
// once for each role of a launch. A reading by the issue alone (the zero launch) keeps nothing and
// reads each time. A read that fails is the error, and keeps nothing.
func (r *Runtime) launchReviewRole(ctx context.Context, launch launchAt, issue string, role claim.Role) (bool, error) {
	if launch.claim != "" {
		r.mu.Lock()
		kept, ok := r.reviewRoles[launch.claim]
		reviews, known := kept.roles[role]
		r.mu.Unlock()
		if ok && known && kept.generation == launch.generation {
			return reviews, nil
		}
	}
	reviews, err := r.reviewRole(ctx, issue, role)
	if err != nil || launch.claim == "" {
		return reviews, err
	}
	r.keepReviewRole(launch, role, reviews)
	return reviews, nil
}

// Below is the floor's reason for pod, whose template records its maker's contract, and whether
// the pod was made below c's floor, as the drift read (Runtime.drift) checks for every role.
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
// a step on such a branch waits by (Runtime.PodLacksTaskBranch). It reads the record as every
// capability is read (belowCapability). A zero TaskBranch holds no pod below it.
func (c Contracts) BelowTaskBranch(pod PodContract) bool {
	return c.belowCapability(pod, c.TaskBranch)
}

// BelowMergedHeads is whether pod, whose template records its maker's contract, was made below c's
// MergedHeads, so its shim and launcher ignore a workspace read's merged heads and count a
// squash-merged pull request's final head as work: the rule the daemon's drift read of such a pod
// takes (Runtime.PodLacksMergedHeads). It reads the record as every capability is read
// (belowCapability). A zero MergedHeads holds no pod below it.
func (c Contracts) BelowMergedHeads(pod PodContract) bool {
	return c.belowCapability(pod, c.MergedHeads)
}

// BelowResumeInCWD is whether pod, whose template records its maker's contract, was made below c's
// ResumeInCWD, the task-branch adoption entry. It reads the record as every capability is read
// (belowCapability). That entry's image already pins an Oh My Pi that takes --resume-in-cwd, and
// the image probe requires the image's plugin to declare the daemon's own contract
// (ImageProbe.Contract). Later image pins also take the flag, so a pod alive at rollout recorded at
// or above that entry resumes with it, even on another image. A pod below it, or recording none,
// may run an Oh My Pi without the flag, so an Oh My Pi resume into it is refused unless it runs the
// configured image this daemon's own probe passed (resumeDirectoryUnknown), and the claim starts a
// fresh agent there instead. A zero ResumeInCWD holds no pod below it.
func (c Contracts) BelowResumeInCWD(pod PodContract) bool {
	return c.belowCapability(pod, c.ResumeInCWD)
}

// ReviewRolesGap is the one rule for a review role the deployment or an issue's plan defines in a
// pod made below c's ReviewRoles: the reason a start of role waits by in pod, whose template
// records its maker's contract, and whether it waits. The built-in reviewer never waits here:
// every pod's role-init prepares its recorded review commits. Any other role waits where pod was
// made below ReviewRoles by belowCapability's rule, the one every capability is read by, since that
// pod's role-init cannot be shown to prepare the recorded review commits for it. The reason names
// the role, the capability and the contract the pod records: no record, a record that cannot be
// read, or the number. A launch (reviewRoleAwaitsCommits), the drift read (reviewRolesDrift), the
// targeted read (Runtime.PodLacksReviewCommits) and the daemon's waits (internal/daemon's
// reviewRolePods) each read it for a review role: the launch by its one answer of whether role is
// one (prepare), the drift read by the answer kept for the launch it is read for
// (launchReviewRole), and the targeted read and the daemon's waits by their callers' answers. A
// zero ReviewRoles holds no pod below it.
func (c Contracts) ReviewRolesGap(pod PodContract, role claim.Role) (runtime.DriftReason, bool) {
	if role == claim.RoleReviewer || !c.belowCapability(pod, c.ReviewRoles) {
		return runtime.DriftReason{}, false
	}
	var made string
	if !pod.Present {
		made = fmt.Sprintf("(no record, read as the first floor %d)", c.FirstFloor)
	} else if number, err := strconv.Atoi(pod.Recorded); err != nil {
		made = fmt.Sprintf("%q (cannot be read)", pod.Recorded)
	} else {
		made = strconv.Itoa(number)
	}
	return runtime.DriftReason{Kind: runtime.DriftRoles, Text: fmt.Sprintf("review role %s needs a pod whose role-init prepares its recorded review commits (contract %d), and its pod was made at contract %s",
		role, c.ReviewRoles, made)}, true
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
// (IssuePodContract) whose record of its maker is below
// the first contract whose shim adopts a task's own branch, or records no maker (an older daemon's
// pod), and true (Contracts.BelowTaskBranch); "" and false where the issue has no Sandbox, no live
// pod, or a pod recorded at or above that contract, whatever image it runs. It reads the informers'
// stores and the runtime's clock alone, and makes no API call, as PodLacks does.
func (r *Runtime) PodLacksTaskBranch(issue string) (string, bool) {
	return r.livePodBelow(issue, Contracts.BelowTaskBranch)
}

// PodLacksMergedHeads satisfies runtime.IssuePodMergedHeads: the uid of the issue's live pod
// (IssuePodContract) whose record of its maker is below the first contract whose shim and launcher
// leave a workspace read's merged heads out of the work they count, or records no maker, and true
// (Contracts.BelowMergedHeads); "" and false where the issue has no Sandbox, no live pod, or a pod
// recorded at or above that contract, whatever image it runs. It reads the informers' stores and
// the runtime's clock alone, and makes no API call: the daemon asks it of each issue's pod at each
// sweep.
func (r *Runtime) PodLacksMergedHeads(issue string) (string, bool) {
	return r.livePodBelow(issue, Contracts.BelowMergedHeads)
}

// livePodBelow is the uid of the issue's live pod and true where below, one of the rules that read
// a pod's record of its maker against a capability (Contracts.BelowTaskBranch,
// Contracts.BelowMergedHeads), holds that pod below the capability under this runtime's contracts,
// and "" and false otherwise: the one reading of PodLacksTaskBranch and PodLacksMergedHeads.
func (r *Runtime) livePodBelow(issue string, below func(Contracts, PodContract) bool) (string, bool) {
	pod, live := r.IssuePodContract(issue)
	if !live || !below(r.contracts, pod) {
		return "", false
	}
	return pod.Pod, true
}

// PodLacksReviewCommits satisfies runtime.IssuePodReviewCommits: for role, the uid of the issue's
// live pod (IssuePodContract) in which role would wait for a role-init that prepares its recorded
// review commits were it a review role on issue, the one reason it would wait by, and true
// (Contracts.ReviewRolesGap). It answers "", no reason and false for a role the rule holds no wait
// for, the built-in reviewer among them, and where the issue has no Sandbox, no live pod, or a pod
// recorded at or above the ReviewRoles capability. Whether role is a review role is its caller's to
// read (internal/daemon's readPodPlanRoles), so it reads the informers' stores and the runtime's
// clock alone, as PodLacksTaskBranch does, and no role's definition.
func (r *Runtime) PodLacksReviewCommits(issue string, role claim.Role) (string, runtime.DriftReason, bool) {
	if role == claim.RoleReviewer || r.contracts.ReviewRoles <= 0 {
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
// (contractAnnotation, read from the stored Sandbox's pod template), with that pod's uid and
// whether a live pod is there to read. PodLacksTaskBranch reads it against the first contract whose
// shim adopts a task's own branch (Contracts.BelowTaskBranch), PodLacksMergedHeads against the
// first whose shim and launcher leave a workspace read's merged heads out (Contracts.BelowMergedHeads),
// and PodLacksReviewCommits against the capability whose role-init prepares a review role's recorded
// review commits (Contracts.ReviewRolesGap).
// live is false where the Sandbox holds no pod a launch
// would keep, by the one reading relaunch keeps a pod by (podLiveness): no Sandbox, a suspended
// one, no pod of its own, a pod that ended, whose init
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
