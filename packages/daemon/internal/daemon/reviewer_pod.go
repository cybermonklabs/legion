package daemon

// A review role the deployment or an issue's plan defines needs a pod whose role-init prepares its
// recorded review commits and tells it LEGION_REVIEW_GIT for it, as every role-init does for the
// built-in reviewer (sandbox.Contracts.ReviewRolesGap): a pod made below that capability prepares
// them for the built-in reviewer alone. Such a pod is replaced through its normal update round,
// which the role's drift opens (podupdate.go). The runtime refuses new launches of the role there
// (sandbox's reviewRoleAwaitsCommits, runtime.AwaitingPodRound), and the role's live process there
// receives no new task or held message (waits). The built-in reviewer waits on nothing here, and no
// role waits on the contract floor here: the general update round replaces a pod below the floor.
//
// Tmux runs no issue pods. The daemon prepares each review role's commits on its own host
// (specs.reviewerEnvironment), so this gate holds nothing there.

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// reviewRolePods holds the tasks and held messages of a review role the deployment or the issue's
// plan defines whose issue's live pod lacks the role-init that prepares its recorded review
// commits. It records which pod each issue's review roles await, so it logs that pod once. This map
// is memory-only: a restarted daemon checks and records the wait again.
type reviewRolePods struct {
	// pods is the Sandbox runtime's reading of the contract an issue's live pod records its maker
	// at ((*sandbox.Runtime).IssuePodContract), nil under a runtime that runs no issue pods.
	pods      func(issue string) (sandbox.PodContract, bool)
	contracts sandbox.Contracts
	// commits says whether a role commits in its phase on an issue (roleCommits), by which the
	// review roles are read (plan.RoleCommits.ReviewsRecordedHead).
	commits stepplan.RoleCommits
	log     *slog.Logger

	mu      sync.Mutex
	waiting map[string]string
}

func newReviewRolePods(rt runtime.Runtime, contracts sandbox.Contracts, commits stepplan.RoleCommits, log *slog.Logger) *reviewRolePods {
	p := &reviewRolePods{contracts: contracts, commits: commits, log: log, waiting: map[string]string{}}
	if sandboxRuntime, ok := rt.(*sandbox.Runtime); ok {
		p.pods = sandboxRuntime.IssuePodContract
	}
	return p
}

// waits holds new tasks and held messages for a review role whose live pod's role-init prepares
// no recorded review commits (supervise.Deps.DeliveryWaits, outbox.deliverHeld): the reviewer
// never, and a role of type review the deployment or c's issue's plan defines. Whether c's role is
// one is read only where the pod lacks the capability, so a pod at or above it, no live pod and a
// runtime with no issue pods read nothing; a read that fails is the error, which holds the delivery
// as the wait does. The plugin's contract does not exempt it. With no live pod, the next launch
// creates one at this daemon's contract, so nothing waits. A delivery that does not wait clears the
// issue's recorded pod wait: its pod is one the role-init of which prepares the commits of every
// role, or there is none.
func (p *reviewRolePods) waits(ctx context.Context, c supervise.Claim) error {
	if p == nil || c.Role == claim.RoleReviewer || p.pods == nil || c.Issue == "" {
		return nil
	}
	if pod, live := p.pods(c.Issue); live {
		if reason, lacks := p.contracts.ReviewRolesGap(pod, c.Role); lacks {
			reviews, err := p.commits.ReviewsRecordedHead(ctx, c.Issue, c.Role)
			if err != nil {
				return fmt.Errorf("read whether the %s of %s reviews a recorded head: %w", c.Role, c.Issue, err)
			}
			if !reviews {
				return nil
			}
			p.note(c.Issue, pod)
			return routineWaiting{err: wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
				c.Role, c.Issue, pod.Pod, reason.Text)}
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
