package daemon

// A reviewer starts only in an issue pod at or above the contract floor. The reviewer works in a
// git clone of its own, with a git that runs no program a configuration names
// (internal/workspace's ProvisionReviewClone and ReviewGitEnv), and only a pod a daemon at or
// above the floor made serves that: an older pod's role-init makes no clone and its launcher works
// the wrong path, so a reviewer started in such a pod would review in the issue's shared
// workspace. Each issue pod records the contract of the daemon that made it
// (internal/runtime/sandbox's contractAnnotation), and the floor rule reads it
// (sandbox.Contracts.Below).
//
// The replacement is the pod's own update round (podupdate.go): the floor's drift breaks the pod
// (runtime.DriftFloor), so its round asks every role in the pod to push its work and answer, and
// replaces the pod once they have, or at its bound. A reviewer's launch into such a pod is refused
// by the Sandbox runtime until that round replaces it (sandbox's reviewerAwaitsFloor,
// runtime.AwaitingPodRound), and its claim waits on the pod (supervise.Claim.AwaitsPod). A
// reviewer whose process already runs in such a pod is handed no task and no held message there
// (waits). Either way the round opens at once, outside the project's two limits on openings,
// because a reviewer waits on it (reviewerWaitsOnFloor); a round already open is joined as it
// stands. The reviewer starts in the pod the first launch after the replacement makes.
//
// Under a runtime that runs no issue pods (tmux) nothing here holds anything: a pane runs on the
// daemon's own host, whose reviewer clone the daemon makes itself (specs.reviewerGit).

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

// reviewerPodReplacedLine is the line written once for each pod a reviewer waits on below the
// contract floor.
const reviewerPodReplacedLine = "supervise: the issue pod is replaced before its reviewer starts, because it is below the contract floor"

// issuePodContracts is what a runtime that runs issue pods answers of the contract an issue's live
// pod records its maker at (sandbox.Runtime.IssuePodContract). A runtime that runs no pods
// implements none of it.
type issuePodContracts interface {
	IssuePodContract(issue string) (sandbox.PodContract, bool)
}

// The Sandbox runtime is the one that answers it: a signature that drifted would leave the rule
// holding nothing in production while every test, which hands the reading in, still passed.
var _ issuePodContracts = (*sandbox.Runtime)(nil)

// reviewerPods is the daemon's reviewer floor rule: whether a reviewer's issue pod is below the
// floor, and, by issue, the pod a reviewer waits on to be replaced, which the update-round sweep
// reads (waitsFor). It keeps nothing in the store: a restarted daemon holds the reviewer again,
// and records the pod again.
type reviewerPods struct {
	// pods is the runtime's reading, nil under a runtime that runs no issue pods.
	pods      issuePodContracts
	contracts sandbox.Contracts
	log       *slog.Logger

	mu      sync.Mutex
	waiting map[string]string
}

func newReviewerPods(rt runtime.Runtime, contracts sandbox.Contracts, log *slog.Logger) *reviewerPods {
	pods, _ := rt.(issuePodContracts)
	return &reviewerPods{pods: pods, contracts: contracts, log: log, waiting: map[string]string{}}
}

// belowFloor is the live pod of c's issue, the contract it records and the floor's reason, where c
// is a reviewer's claim and that pod is below the floor (sandbox.Contracts.Below). A pod the
// runtime does not answer live (no Sandbox, a suspended one, a pod that ended) is none: the launch
// makes a fresh pod, which records this daemon's contract.
func (p *reviewerPods) belowFloor(c supervise.Claim) (sandbox.PodContract, runtime.DriftReason, bool) {
	if p == nil || p.pods == nil || c.Role != claim.RoleReviewer || c.Issue == "" {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	pod, live := p.pods.IssuePodContract(c.Issue)
	if !live {
		return sandbox.PodContract{}, runtime.DriftReason{}, false
	}
	reason, below := p.contracts.Below(pod)
	return pod, reason, below
}

// behind is the stale-plugin lane's term (staleForTheLane): c is a reviewer whose issue pod is
// below the floor, which the lane leaves to that pod's round. It records nothing, since the
// state's count reads it too.
func (p *reviewerPods) behind(c supervise.Claim) bool {
	_, _, below := p.belowFloor(c)
	return below
}

// waits is the rule at a task's send and a held message's (supervise.Deps.DeliveryWaits,
// outbox.deliverHeld): a reviewer process already running in an issue pod below the floor is
// handed nothing there, whichever backend runs it and whatever contract its plugin records. What
// waits stays pending, the pod is recorded as the one the issue's reviewer waits for (note), so
// the sweep opens its round at once, and the reviewer is handed it once it runs in the pod that
// replaces this one. The wait is routine (routineWaiting): the daemon opens the round itself and
// the round's bound ends it, so an outbox row that retries it stays at debug however long the
// round runs. A reviewer the rule lets through drops what was recorded for its issue.
func (p *reviewerPods) waits(c supervise.Claim) error {
	if p == nil || c.Role != claim.RoleReviewer {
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
	return routineWaiting{err: wait.Errorf("the reviewer of %s starts only in a pod at or above the contract floor %d, and its pod %s was made at %s: the pod's update round replaces it first",
		c.Issue, p.contracts.Floor, pod.Pod, reason.Text)}
}

// note records pod as the one issue's reviewer waits on to be replaced, and writes the line the
// first time a reviewer waits on that pod: the issue, the pod, the contract the pod records and
// the floor.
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
	p.log.Info(reviewerPodReplacedLine, "issue", issue, "pod", pod.Pod, "contract", recorded, "floor", p.contracts.Floor)
}

// waitsFor is whether a reviewer of issue waits for pod, the pod the issue's claims record, to be
// replaced. It reads and changes nothing.
func (p *reviewerPods) waitsFor(issue, pod string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	held, ok := p.waiting[issue]
	return ok && held == pod
}

// keepOnly drops what is recorded for every issue but issues, sorted, the issues with a live
// claim: an issue that has none starts no reviewer.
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
		if live, ok := s.reviewerPods.pods.IssuePodContract(issue); ok && live.Pod == pod {
			recorded = live
		}
	}
	if s.reviewerPods != nil {
		s.reviewerPods.note(issue, recorded)
	}
	return true
}
