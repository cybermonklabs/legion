package sandbox

import (
	"fmt"
	"slices"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodMergedHeads       = (*Runtime)(nil)
	_ runtime.IssuePodReviewCommits     = (*Runtime)(nil)
	_ runtime.IssuePodSHA256ReviewHeads = (*Runtime)(nil)
)

const contractAnnotation = "legion.dev/daemon-api-version"

type Contracts struct {
	Daemon, Floor, FirstFloor, MergedHeads, ResumeInCWD, ReviewRoles int
	GitHubNarrowed, GitHubInstallationWide                           int
	SHA256ReviewHeads                                                int
}

type PodContract struct {
	Pod      string
	Recorded string
	Present  bool
}

func templateContract(annotations map[string]string) PodContract {
	raw, present := annotations[contractAnnotation]
	return PodContract{Recorded: raw, Present: present}
}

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

func (c Contracts) BelowMergedHeads(pod PodContract) bool {
	return c.belowCapability(pod, c.MergedHeads)
}

func (c Contracts) NarrowedGitHub(pod PodContract) bool {
	if c.GitHubNarrowed == 0 || c.GitHubInstallationWide == 0 || !pod.Present {
		return false
	}
	made, err := strconv.Atoi(pod.Recorded)
	return err == nil && made >= c.GitHubNarrowed && made < c.GitHubInstallationWide
}

func (c Contracts) BelowResumeInCWD(pod PodContract) bool {
	return c.belowCapability(pod, c.ResumeInCWD)
}

func (c Contracts) ReviewRolesGap(pod PodContract, role claim.Role) (runtime.DriftReason, bool) {
	if role == claim.RoleReviewer || !c.belowCapability(pod, c.ReviewRoles) {
		return runtime.DriftReason{}, false
	}
	return runtime.DriftReason{Kind: runtime.DriftRoles, Text: fmt.Sprintf("review role %s needs a pod whose role-init prepares its recorded review commits (contract %d), and its pod was made at contract %s",
		role, c.ReviewRoles, c.madeAt(pod))}, true
}

// SHA256ReviewHeadsGap says whether a pod's role-init refuses a review of a SHA-256 repository's
// 64-digit head: a pod made below the sha256-review-heads entry runs a role-init that takes a
// 40-digit head alone, for every review role, the built-in reviewer included.
func (c Contracts) SHA256ReviewHeadsGap(pod PodContract) (runtime.DriftReason, bool) {
	if !c.belowCapability(pod, c.SHA256ReviewHeads) {
		return runtime.DriftReason{}, false
	}
	return runtime.DriftReason{Kind: runtime.DriftRoles, Text: fmt.Sprintf("a review of a SHA-256 repository's 64-digit head needs a pod whose role-init prepares such a head (contract %d), and its pod was made at contract %s",
		c.SHA256ReviewHeads, c.madeAt(pod))}, true
}

func (c Contracts) madeAt(pod PodContract) string {
	if !pod.Present {
		return fmt.Sprintf("(no record, read as the first floor %d)", c.FirstFloor)
	}
	if number, err := strconv.Atoi(pod.Recorded); err == nil {
		return strconv.Itoa(number)
	}
	return fmt.Sprintf("%q (cannot be read)", pod.Recorded)
}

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

func (r *Runtime) PodLacksMergedHeads(issue string) (string, bool) {
	pod, live := r.IssuePodContract(issue)
	if !live || !r.contracts.BelowMergedHeads(pod) {
		return "", false
	}
	return pod.Pod, true
}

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

// PodLacksSHA256ReviewHeads names the issue's live pod where it was made below the
// sha256-review-heads entry, so its role-init refuses a review launch at a 64-digit head.
func (r *Runtime) PodLacksSHA256ReviewHeads(issue string) (string, runtime.DriftReason, bool) {
	if r.contracts.SHA256ReviewHeads <= 0 {
		return "", runtime.DriftReason{}, false
	}
	pod, live := r.IssuePodContract(issue)
	if !live {
		return "", runtime.DriftReason{}, false
	}
	reason, lacks := r.contracts.SHA256ReviewHeadsGap(pod)
	if !lacks {
		return "", runtime.DriftReason{}, false
	}
	return pod.Pod, reason, true
}

// mergedHeadsFor gives the merged heads that a first read of the issue's pod sends: the record's
// merged heads, of 40 or 64 digits. The shim of a pod made below the sha256-review-heads entry
// refuses a request that carries a 64-digit merged head as malformed, so such a pod, or a pod
// whose contract the runtime cannot read, is sent the 40-digit heads alone, as before 64-digit
// merged heads. pod names the pod read; "" is the issue's live pod. A read again adds the commits
// origin holds itself (leaveOutOriginHeld), and an older pod's refusal of those is handled there.
func (r *Runtime) mergedHeadsFor(issue, pod string, heads []string) []string {
	if !slices.ContainsFunc(heads, isSHA256CommitID) {
		return heads
	}
	contract, live := r.IssuePodContract(issue)
	if live && (pod == "" || contract.Pod == pod) && !r.contracts.belowCapability(contract, r.contracts.SHA256ReviewHeads) {
		return heads
	}
	return slices.DeleteFunc(slices.Clone(heads), isSHA256CommitID)
}

func isSHA256CommitID(head string) bool { return len(head) == 64 }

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
