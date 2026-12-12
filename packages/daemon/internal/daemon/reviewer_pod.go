package daemon

// A review role a deployment defines needs a pod whose role-init prepares its recorded review
// commits and tells it LEGION_REVIEW_GIT for it, as every role-init does for the built-in reviewer
// (sandbox.Contracts.ReviewRolesGap): a pod made below that capability prepares them for the
// built-in reviewer alone. Such a pod is replaced through its normal update round, which the role's
// drift opens (podupdate.go). The runtime refuses new launches of the role there (sandbox's
// reviewRoleAwaitsCommits, runtime.AwaitingPodRound), and the role's live process there receives
// no new task or held message (waits). The built-in reviewer waits on nothing here, and no role
// waits on the contract floor here: the general update round replaces a pod below the floor.
//
// Tmux runs no issue pods. The daemon prepares each review role's commits on its own host
// (specs.reviewerEnvironment), so this gate holds nothing there.

import (
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// reviewRolePods holds the tasks and held messages of a review role a deployment defines whose
// issue's live pod lacks the role-init that prepares its recorded review commits. It records which
// pod each issue's review roles await, so it logs that pod once. This map is memory-only: a
// restarted daemon checks and records the wait again.
type reviewRolePods struct {
	// pods is the Sandbox runtime's reading of the contract an issue's live pod records its maker
	// at ((*sandbox.Runtime).IssuePodContract), nil under a runtime that runs no issue pods.
	pods      func(issue string) (sandbox.PodContract, bool)
	contracts sandbox.Contracts
	// reviews selects the review roles (plan.Deployment.ReviewsRecordedHead).
	reviews func(claim.Role) bool
	log     *slog.Logger

	mu      sync.Mutex
	waiting map[string]string
}

func newReviewRolePods(rt runtime.Runtime, contracts sandbox.Contracts, reviews func(claim.Role) bool, log *slog.Logger) *reviewRolePods {
	p := &reviewRolePods{contracts: contracts, reviews: reviews, log: log, waiting: map[string]string{}}
	if sandboxRuntime, ok := rt.(*sandbox.Runtime); ok {
		p.pods = sandboxRuntime.IssuePodContract
	}
	return p
}

// waits holds new tasks and held messages for a review role a deployment defines whose issue's
// live pod lacks the role-init that prepares its recorded review commits
// (supervise.Deps.DeliveryWaits, outbox.deliverHeld). It checks c's role first: the built-in
// reviewer and every role that is not a review role pass. It then reads the live pod of c's issue
// and asks sandbox.Contracts.ReviewRolesGap whether that pod's role-init prepares the role's
// commits; the plugin's contract does not exempt it. With no live pod, the next launch creates one
// at this daemon's contract, so nothing waits. Where the pod lacks the capability, the delivery
// stays queued until the replacement can prepare the role's recorded review commits, note records
// the pod, and the outbox reports this routine wait at debug level. Past the role check, a
// delivery that does not wait clears the issue's record.
func (p *reviewRolePods) waits(c supervise.Claim) error {
	if p == nil || c.Role == claim.RoleReviewer || !p.reviews(c.Role) {
		return nil
	}
	if p.pods != nil && c.Issue != "" {
		if pod, live := p.pods(c.Issue); live {
			if reason, lacks := p.contracts.ReviewRolesGap(pod, c.Role); lacks {
				p.note(c.Issue, pod)
				return routineWaiting{err: wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
					c.Role, c.Issue, pod.Pod, reason.Text)}
			}
		}
	}
	p.mu.Lock()
	delete(p.waiting, c.Issue)
	p.mu.Unlock()
	return nil
}

// note records the pod an issue's review roles await, and logs it once per pod, with the recorded
// contract and the capability it needs.
func (p *reviewRolePods) note(issue string, pod sandbox.PodContract) {
	p.mu.Lock()
	first := p.waiting[issue] != pod.Pod
	p.waiting[issue] = pod.Pod
	p.mu.Unlock()
	if !first {
		return
	}
	recorded := pod.Recorded
	if !pod.Present {
		recorded = "none"
	}
	p.log.Info("supervise: the issue pod is replaced before a deployment review role starts, because its role-init prepares no recorded review commits for that role",
		"issue", issue, "pod", pod.Pod, "contract", recorded, "reviewRoles", p.contracts.ReviewRoles)
}

// keepOnly forgets issues outside the sorted list of issues with live claims.
func (p *reviewRolePods) keepOnly(issues []string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.waiting, func(issue, _ string) bool {
		_, found := slices.BinarySearch(issues, issue)
		return !found
	})
}
