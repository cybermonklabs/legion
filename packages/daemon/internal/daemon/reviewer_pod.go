package daemon

// A reviewer needs the contract floor and a worker image that serves the review reader.
// A wait below the floor is exempt from the round opening limits, not from a project pause.
// These pod checks do not apply to tmux.

import (
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// reviewerPodReplacedLine is the line written once for each pod a reviewer waits on below the
// contract floor.
const reviewerPodReplacedLine = "supervise: the issue pod is replaced before its reviewer starts, because it is below the contract floor"
const reviewerPodImageReplacedLine = "supervise: the issue pod is replaced before its reviewer starts, because it runs an image other than the configured one"

// reviewerPods is the daemon's reviewer pod rule: whether a reviewer's issue pod is below the
// floor or runs another worker image than the configured one, and, by issue, the pod and delivery
// a reviewer waits on to be replaced, which the update-round sweep reads (waitsFor,
// waitingDelivery). It keeps nothing in the store: a restarted daemon holds the reviewer again,
// and records the pod and delivery again.
type reviewerPods struct {
	// pods is the Sandbox runtime's reading of the contract an issue's live pod records its maker
	// at ((*sandbox.Runtime).IssuePodContract), nil under a runtime that runs no issue pods.
	pods      func(issue string) (sandbox.PodContract, bool)
	contracts sandbox.Contracts
	log       *slog.Logger

	mu      sync.Mutex
	waiting map[string]reviewerPodWait
}

type reviewerPodWait struct {
	pod        string
	phase      phase.Phase
	generation uint64
}

func newReviewerPods(rt runtime.Runtime, contracts sandbox.Contracts, log *slog.Logger) *reviewerPods {
	p := &reviewerPods{contracts: contracts, log: log, waiting: map[string]reviewerPodWait{}}
	if sandboxRuntime, ok := rt.(*sandbox.Runtime); ok {
		p.pods = sandboxRuntime.IssuePodContract
	}
	return p
}

// replacement reads the role's live pod. A launch without one makes a fresh pod.
func (p *reviewerPods) replacement(c supervise.Claim) (sandbox.PodContract, runtime.DriftReason, bool) {
	if c.Role != claim.RoleReviewer {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	return p.issueReplacement(c.Issue)
}

// issueReplacement reads issue's live pod and the reason a reviewer's launch into it waits for its
// replacement: the floor's first, where the pod is below it (sandbox.Contracts.Below), else the
// configured worker image's (sandbox.PodContract.ReviewImage).
func (p *reviewerPods) issueReplacement(issue string) (sandbox.PodContract, runtime.DriftReason, bool) {
	if p == nil || p.pods == nil || issue == "" {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	pod, live := p.pods(issue)
	if !live {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	if reason, below := p.contracts.Below(pod); below {
		return pod, reason, true
	}
	return pod, pod.ReviewImage, pod.ReviewImage.Kind != ""
}

// behind keeps a reviewer that needs a replacement out of the stale-plugin lane.
func (p *reviewerPods) behind(c supervise.Claim) bool {
	_, _, blocked := p.replacement(c)
	return blocked
}

// awaitsFloorRound reports a launch with no process that waits on the same live pod
// that cannot start its reviewer. A wait for a different pod cannot change a pause hold.
func (p *reviewerPods) awaitsFloorRound(c supervise.Claim) bool {
	uid := podOf(c.AwaitsPod)
	if c.Locator != nil || uid == "" {
		return false
	}
	live, reason, blocked := p.replacement(c)
	return blocked && reason.Kind == runtime.DriftFloor && live.Pod == uid
}

// waits holds a delivery until a compatible reviewer pod starts.
func (p *reviewerPods) waits(c supervise.Claim, delivery supervise.Delivery) error {
	if p == nil || c.Role != claim.RoleReviewer {
		return nil
	}
	pod, reason, blocked := p.replacement(c)
	if !blocked {
		p.mu.Lock()
		delete(p.waiting, c.Issue)
		p.mu.Unlock()
		return nil
	}
	p.note(c.Issue, pod, delivery)
	if reason.Kind == runtime.DriftReviewerImage {
		return routineWaiting{err: wait.Errorf("the review of %s waits for its pod's update round: %s", c.Issue, reason.Text)}
	}
	return routineWaiting{err: wait.Errorf("the reviewer of %s starts only in a pod at or above the contract floor %d, and its pod %s was made at %s: the pod's update round replaces it first",
		c.Issue, p.contracts.Floor, pod.Pod, reason.Text)}
}

// note records the delivery and pod a reviewer waits on to be replaced, and writes the line the
// first time a reviewer waits on that pod: for a pod below the floor, the issue, the pod, the
// contract the pod records and the floor; for a pod at or above the floor on another image, the
// issue, the pod and the image reason.
func (p *reviewerPods) note(issue string, pod sandbox.PodContract, delivery supervise.Delivery) {
	p.mu.Lock()
	held, found := p.waiting[issue]
	first := !found || held.pod != pod.Pod
	p.waiting[issue] = reviewerPodWait{pod: pod.Pod, phase: delivery.Phase, generation: delivery.Generation}
	p.mu.Unlock()
	if !first {
		return
	}
	if _, below := p.contracts.Below(pod); !below && pod.ReviewImage.Kind != "" {
		p.log.Info(reviewerPodImageReplacedLine, "issue", issue, "pod", pod.Pod, "reason", pod.ReviewImage.Text)
		return
	}
	recorded := pod.Recorded
	if !pod.Present {
		recorded = "none"
	}
	p.log.Info(reviewerPodReplacedLine, "issue", issue, "pod", pod.Pod, "contract", recorded, "floor", p.contracts.Floor)
}

func (p *reviewerPods) waitsFor(issue, pod string) bool {
	_, waiting := p.waitingDelivery(issue, pod)
	return waiting
}

func (p *reviewerPods) waitingDelivery(issue, pod string) (supervise.Delivery, bool) {
	if p == nil {
		return supervise.Delivery{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	held, ok := p.waiting[issue]
	if !ok || held.pod != pod {
		return supervise.Delivery{}, false
	}
	return supervise.Delivery{Phase: held.phase, Generation: held.generation}, true
}

// keepOnly drops what is recorded for every issue but issues, sorted, the issues with a live
// claim: an issue that has none starts no reviewer.
func (p *reviewerPods) keepOnly(issues []string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.waiting, func(issue string, _ reviewerPodWait) bool {
		_, found := slices.BinarySearch(issues, issue)
		return !found
	})
}

// reviewerWaitsOnFloor is whether the round over pod, the pod issue's claims record, opens at once
// and outside the project's two limits (openPodUpdateUnderLimits): reasons, the drift the sweep
// read of that pod, holds the floor's kind, and a reviewer waits on the pod, either a reviewer's
// launch the runtime refused for want of the pod's round (its claim waits on round's own pod,
// awaitsRoundPod), or a reviewer whose task or held message the rule holds (waitsFor). A reviewer
// of the first kind has its pod recorded and the line written here, as waits does for the second.
func (s *supervision) reviewerWaitsOnFloor(issue string, group []supervise.Claim, pod, round string, reasons runtime.DriftReasons) bool {
	if !slices.Contains(reasons.Kinds(), runtime.DriftFloor) {
		return false
	}
	if s.reviewerPods.waitsFor(issue, pod) {
		return true
	}
	if !slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.Role == claim.RoleReviewer && awaitsRoundPod(c, round) }) {
		return false
	}
	recorded := sandbox.PodContract{Pod: pod}
	if s.reviewerPods != nil && s.reviewerPods.pods != nil {
		if live, ok := s.reviewerPods.pods(issue); ok && live.Pod == pod {
			recorded = live
		}
	}
	if s.reviewerPods != nil {
		s.reviewerPods.note(issue, recorded, supervise.Delivery{})
	}
	return true
}
