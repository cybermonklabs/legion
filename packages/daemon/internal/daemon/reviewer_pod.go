package daemon

// Every isolated review role needs a pod that can create its role-private clone and harden Git.
// The built-in reviewer requires the contract floor. Custom TypeReview roles also require the
// separate ReviewRoles capability (sandbox.Contracts.BelowReviewRoles). A plugin contract or
// successful image probe does not prove that an already-running process uses a private clone.
//
// An incompatible pod is replaced through its normal update round (podupdate.go). The runtime
// refuses new review launches there (sandbox.reviewerAwaitsFloor, runtime.AwaitingPodRound).
// Existing review processes receive no new task or held message there (waits).
// A floor wait can open that round outside the opening limits, but never outside a project pause
// (reviewerWaitsOnFloor). Custom capability waits use the separate role-drift path.
//
// Tmux runs no issue pods. The daemon provisions each review role's clone on its own host
// (specs.reviewerGit), so this pod gate holds nothing there.

import (
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// reviewerPodReplacedLine is the line written once for each pod a reviewer waits on below the
// contract floor.
const reviewerPodReplacedLine = "supervise: the issue pod is replaced before its reviewer starts, because it is below the contract floor"

// reviewerPods checks both the built-in contract floor and the custom review-clone capability.
// It records which pod each issue's review roles await, for the update-round sweep (waitsFor).
// This map is memory-only. A restarted daemon checks and records the wait again.
type reviewerPods struct {
	// pods is the Sandbox runtime's reading of the contract an issue's live pod records its maker
	// at ((*sandbox.Runtime).IssuePodContract), nil under a runtime that runs no issue pods.
	pods      func(issue string) (sandbox.PodContract, bool)
	contracts sandbox.Contracts
	owns      func(claim.Role) bool
	log       *slog.Logger

	mu      sync.Mutex
	waiting map[string]string
}

func newReviewerPods(rt runtime.Runtime, contracts sandbox.Contracts, owns func(claim.Role) bool, log *slog.Logger) *reviewerPods {
	if owns == nil {
		owns = (stepplan.Deployment{}).ReviewsInOwnClone
	}
	p := &reviewerPods{contracts: contracts, owns: owns, log: log, waiting: map[string]string{}}
	if sandboxRuntime, ok := rt.(*sandbox.Runtime); ok {
		p.pods = sandboxRuntime.IssuePodContract
	}
	return p
}

// belowFloor returns a live pod that cannot safely start c's isolated review role.
// It checks the contract floor and, for custom roles, the separate clone capability.
// With no live pod, the next launch creates one at this daemon's contract.
func (p *reviewerPods) belowFloor(c supervise.Claim) (sandbox.PodContract, runtime.DriftReason, bool) {
	if p == nil || p.pods == nil || !p.owns(c.Role) || c.Issue == "" {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	pod, live := p.pods(c.Issue)
	if !live {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	reason, below := p.contracts.Below(pod)
	if !below && c.Role != claim.RoleReviewer && p.contracts.BelowReviewRoles(pod) {
		reason, below = runtime.DriftReason{Kind: runtime.DriftRoles, Text: "the pod lacks deployment review roles' isolated-clone support"}, true
	}
	return pod, reason, below
}

// behind leaves a review role in an incompatible pod to that pod's update round.
// It records nothing, because the state's count also reads this predicate.
func (p *reviewerPods) behind(c supervise.Claim) bool {
	_, _, below := p.belowFloor(c)
	return below
}

// awaitsFloorRound identifies a launch with no process waiting on its incompatible live pod.
// A wait for another pod cannot change a pause hold.
func (p *reviewerPods) awaitsFloorRound(c supervise.Claim) bool {
	uid := podOf(c.AwaitsPod)
	if c.Locator != nil || uid == "" {
		return false
	}
	live, _, below := p.belowFloor(c)
	return below && live.Pod == uid
}

// waits holds new tasks and held messages for any isolated review role in an incompatible pod
// (supervise.Deps.DeliveryWaits, outbox.deliverHeld). The plugin's contract does not exempt it.
// The delivery stays queued until the replacement can run the role. note records the pod.
// The outbox reports this routine wait at debug level. A compatible pod clears the record.
func (p *reviewerPods) waits(c supervise.Claim) error {
	if p == nil || !p.owns(c.Role) {
		return nil
	}
	pod, reason, below := p.belowFloor(c)
	if !below {
		p.mu.Lock()
		delete(p.waiting, c.Issue)
		p.mu.Unlock()
		return nil
	}
	p.note(c.Issue, pod)
	if reason.Kind == runtime.DriftFloor {
		if c.Role == claim.RoleReviewer {
			return routineWaiting{err: wait.Errorf("the reviewer of %s starts only in a pod at or above the contract floor %d, and its pod %s was made at %s: the pod's update round replaces it first",
				c.Issue, p.contracts.Floor, pod.Pod, reason.Text)}
		}
		return routineWaiting{err: wait.Errorf("the review role %s of %s waits for pod %s to meet the contract floor %d: %s. Its update round replaces it first",
			c.Role, c.Issue, pod.Pod, p.contracts.Floor, reason.Text)}
	}
	return routineWaiting{err: wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
		c.Role, c.Issue, pod.Pod, reason.Text)}
}

// note records the pod an issue's review roles await. It logs once per pod, with the recorded
// contract and the required floor or targeted capability.
func (p *reviewerPods) note(issue string, pod sandbox.PodContract) {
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
	if _, below := p.contracts.Below(pod); below {
		p.log.Info(reviewerPodReplacedLine, "issue", issue, "pod", pod.Pod, "contract", recorded, "floor", p.contracts.Floor)
	} else {
		p.log.Info("supervise: the issue pod is replaced before a deployment review role starts, because it lacks isolated-clone support",
			"issue", issue, "pod", pod.Pod, "contract", recorded, "reviewRoles", p.contracts.ReviewRoles)
	}
}

// waitsFor reports whether a review role of issue awaits replacement of pod.
// It reads and changes nothing else.
func (p *reviewerPods) waitsFor(issue, pod string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	held, ok := p.waiting[issue]
	return ok && held == pod
}

// keepOnly forgets issues outside the sorted list of issues with live claims.
func (p *reviewerPods) keepOnly(issues []string) {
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

// reviewerWaitsOnFloor lets a floor-drift round open outside the project's two opening limits.
// A review role must await this pod through a refused launch (awaitsRoundPod) or held delivery
// (waitsFor). A custom capability wait uses role drift, not this floor exception.
func (s *supervision) reviewerWaitsOnFloor(issue string, group []supervise.Claim, pod, round string, reasons runtime.DriftReasons) bool {
	if !slices.Contains(reasons.Kinds(), runtime.DriftFloor) {
		return false
	}
	if s.reviewerPods.waitsFor(issue, pod) {
		return true
	}
	reviewsInOwnClone := s.cfg.Deployment().ReviewsInOwnClone
	if !slices.ContainsFunc(group, func(c supervise.Claim) bool {
		return reviewsInOwnClone(c.Role) && awaitsRoundPod(c, round)
	}) {
		return false
	}
	recorded := sandbox.PodContract{Pod: pod}
	if s.reviewerPods != nil && s.reviewerPods.pods != nil {
		if live, ok := s.reviewerPods.pods(issue); ok && live.Pod == pod {
			recorded = live
		}
	}
	if s.reviewerPods != nil {
		s.reviewerPods.note(issue, recorded)
	}
	return true
}
