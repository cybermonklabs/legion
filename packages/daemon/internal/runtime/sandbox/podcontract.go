package sandbox

import (
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodMergedHeads   = (*Runtime)(nil)
	_ runtime.IssuePodReviewCommits = (*Runtime)(nil)
)

const contractAnnotation = "legion.dev/daemon-api-version"

type Contracts struct {
	Daemon, Floor, FirstFloor, MergedHeads, ResumeInCWD, ReviewRoles int
	GitHubNarrowed, GitHubInstallationWide                           int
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

func (r *Runtime) anotherContract(s *sandbox, key podShapeKey) bool {
	raw, recorded := s.Spec.PodTemplate.Metadata.Annotations[contractAnnotation]
	if !recorded {
		return podImageDrift(s, r.podShapes[key])
	}
	made, err := strconv.Atoi(raw)
	return err != nil || made != r.contracts.Daemon
}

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
	return r.PodLacksMergedHeadsOf(issue, "")
}

func (r *Runtime) PodLacksMergedHeadsOf(issue, name string) (string, bool) {
	pod, live := r.podContractOf(issue, name)
	if !live || !r.contracts.BelowMergedHeads(pod) {
		return "", false
	}
	return pod.Pod, true
}

func (r *Runtime) PodLacksReviewCommits(issue string, role claim.Role) (string, runtime.DriftReason, bool) {
	return r.PodLacksReviewCommitsOf(issue, "", role)
}

func (r *Runtime) PodLacksReviewCommitsOf(issue, name string, role claim.Role) (string, runtime.DriftReason, bool) {
	if role == claim.RoleReviewer || r.contracts.ReviewRoles <= 0 {
		return "", runtime.DriftReason{}, false
	}
	pod, live := r.podContractOf(issue, name)
	if !live {
		return "", runtime.DriftReason{}, false
	}
	reason, lacks := r.contracts.ReviewRolesGap(pod, role)
	if !lacks {
		return "", runtime.DriftReason{}, false
	}
	return pod.Pod, reason, true
}

func (r *Runtime) IssuePodContract(issue string) (PodContract, bool) {
	return r.podContractOf(issue, "")
}

func (r *Runtime) podContractOf(issue, name string) (PodContract, bool) {
	name, err := r.roundSandbox(issue, name)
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
