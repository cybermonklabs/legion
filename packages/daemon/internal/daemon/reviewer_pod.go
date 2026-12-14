package daemon

// A review role the deployment or an issue's plan defines needs a pod whose role-init prepares its
// recorded review commits and tells it LEGION_REVIEW_GIT for it, as every role-init does for the
// built-in reviewer (sandbox.Contracts.ReviewRolesGap): a pod made below that capability prepares
// them for the built-in reviewer alone. Such a pod is replaced through its normal update round,
// which the pod-update sweep opens for the role's claim or start, by the claim's role and the plan
// in force (podupdate.go's groupDrift). The runtime refuses new launches of the role there
// (sandbox's reviewRoleAwaitsCommits, runtime.AwaitingPodRound), and the role's live process there
// receives no new task or held message (waits). The built-in reviewer waits on nothing here, and no
// role waits on the contract floor here: the general update round replaces a pod below the floor.
//
// Tmux runs no issue pods. The daemon prepares each review role's commits on its own host
// (specs.reviewerEnvironment), so this gate holds nothing there.

import (
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// reviewRolePods holds the tasks and held messages of a review role the deployment or the issue's
// plan defines whose issue's live pod lacks the role-init that prepares its recorded review
// commits. It records which pod each issue's review roles await and when a delivery first waited on
// it, so it logs that pod once and the pod-update walk dates that wait (heldSince). This map is
// memory-only: a restarted daemon checks and records the wait again, as a claim's machine begins
// its own wait on a pod again (supervise.Claim.AwaitsPodSince).
type reviewRolePods struct {
	// pods is the runtime's reading of whether an issue's live pod lacks a role's recorded review
	// commits (runtime.IssuePodReviewCommits), the one the pod-update walk reads too
	// (reviewCommitsLack); nil under a runtime that runs no issue pods.
	pods runtime.IssuePodReviewCommits
	// now is the daemon's clock, which dates a decline of the pod too (podKeepStands).
	now func() time.Time
	log *slog.Logger

	mu      sync.Mutex
	waiting map[string]reviewPodWait
}

// reviewPodWait is the pod an issue's review roles await, and the moment a delivery first waited
// on that pod.
type reviewPodWait struct {
	pod   string
	since time.Time
}

func newReviewRolePods(rt runtime.Runtime, now func() time.Time, log *slog.Logger) *reviewRolePods {
	p := &reviewRolePods{now: now, log: log, waiting: map[string]reviewPodWait{}}
	p.pods, _ = rt.(runtime.IssuePodReviewCommits)
	return p
}

// waits holds new tasks and held messages for a review role the deployment or c's issue's plan
// defines whose live pod's role-init prepares no recorded review commits
// (supervise.Deps.DeliveryWaits, outbox.deliverHeld). reviews is the caller's answer to whether
// c's role is a review role on its issue (supervise's sendPending takes it from the claim's
// machine, deliverHeld from the outbox's one read of the attempt, by the claim's role), so this
// reads no role's definition. The plugin's contract does not exempt it. With no live pod, the next
// launch creates one at this daemon's contract, so nothing waits. A delivery that gets past the
// role check and does not wait clears the issue's recorded pod wait.
func (p *reviewRolePods) waits(c supervise.Claim, reviews bool) error {
	if p == nil || c.Role == claim.RoleReviewer || !reviews {
		return nil
	}
	if p.pods != nil && c.Issue != "" {
		if pod, reason, lacks := p.pods.PodLacksReviewCommits(c.Issue, c.Role); lacks {
			p.note(c.Issue, pod, reason)
			return routineWaiting{err: wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
				c.Role, c.Issue, pod, reason.Text)}
		}
	}
	p.mu.Lock()
	delete(p.waiting, c.Issue)
	p.mu.Unlock()
	return nil
}

// note records the pod an issue's review roles await, with the moment a delivery first waited on
// it, and logs it once per pod, with the reason the runtime gives (sandbox.Contracts.ReviewRolesGap:
// the contract the pod records and the capability it needs).
func (p *reviewRolePods) note(issue, pod string, reason runtime.DriftReason) {
	p.mu.Lock()
	first := p.waiting[issue].pod != pod
	if first {
		p.waiting[issue] = reviewPodWait{pod: pod, since: p.now()}
	}
	p.mu.Unlock()
	if !first {
		return
	}
	p.log.Info("supervise: the issue pod is replaced before a review role the deployment or the issue's plan defines starts, because its role-init prepares no recorded review commits for that role",
		"issue", issue, "pod", pod, "reason", reason.Text)
}

// heldSince is the moment a delivery to a review role of issue first waited on pod for its
// recorded review commits (waits), and the zero time where none waits on that pod: what dates the
// wait of a review role whose process runs in the pod (waitBegan), which records no wait of its own.
func (p *reviewRolePods) heldSince(issue, pod string) time.Time {
	if p == nil {
		return time.Time{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if held := p.waiting[issue]; held.pod == pod {
		return held.since
	}
	return time.Time{}
}

// keepOnly forgets issues outside the sorted list of issues with live claims.
func (p *reviewRolePods) keepOnly(issues []string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.waiting, func(issue string, _ reviewPodWait) bool {
		_, found := slices.BinarySearch(issues, issue)
		return !found
	})
}
