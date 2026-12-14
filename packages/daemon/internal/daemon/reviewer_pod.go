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
// commits. For each issue it records the pod its review roles await, each claim a delivery is held
// for there and the moment that claim's hold began, so it logs that pod once for each wait and the
// pod-update walk dates and names the wait of a review role whose process runs in the pod (held,
// waitBegan, waitingRoles), which records no wait of its own. A claim's hold ends where a delivery
// gets through (waits), where a delivery held for it ends undelivered (release), and where the
// claim fails or retires (keepOnly); a later hold of it begins a wait of its own. This map is
// memory-only: a restarted daemon checks and records the wait again, as a claim's machine begins
// its own wait on a pod again (supervise.Claim.AwaitsPodSince).
type reviewRolePods struct {
	// pods is the runtime's reading of whether an issue's live pod lacks a role's recorded review
	// commits (runtime.IssuePodReviewCommits), the one the pod-update walk reads too
	// (reviewCommitsLack); nil under a runtime that runs no issue pods.
	pods runtime.IssuePodReviewCommits
	// now is the daemon's clock, the one the walk reads a decline of the pod against
	// (podKeepStands).
	now func() time.Time
	log *slog.Logger

	mu      sync.Mutex
	waiting map[string]reviewPodWait
}

// reviewPodWait is the pod an issue's review roles await, and the moment the hold of each claim a
// delivery is held for on that pod began.
type reviewPodWait struct {
	pod   string
	holds reviewHolds
}

// reviewHolds is, for each claim a delivery is held for on an issue's pod (reviewRolePods), the
// moment its hold began. Nil holds nothing.
type reviewHolds map[claim.Token]time.Time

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
// role check and does not wait ends every hold of the issue: its pod prepares the commits, or it
// has no pod.
func (p *reviewRolePods) waits(c supervise.Claim, reviews bool) error {
	if p == nil || c.Role == claim.RoleReviewer || !reviews {
		return nil
	}
	if p.pods != nil && c.Issue != "" {
		if pod, reason, lacks := p.pods.PodLacksReviewCommits(c.Issue, c.Role); lacks {
			p.hold(c.Issue, pod, c.Token, reason)
			return routineWaiting{err: wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
				c.Role, c.Issue, pod, reason.Text)}
		}
	}
	p.mu.Lock()
	delete(p.waiting, c.Issue)
	p.mu.Unlock()
	return nil
}

// hold records that a delivery to token's claim is held on pod, issue's live pod, from now where
// the claim holds nothing there yet, and logs the pod where no claim of the issue was held on it,
// with the reason the runtime gives (sandbox.Contracts.ReviewRolesGap: the contract the pod records
// and the capability it needs).
func (p *reviewRolePods) hold(issue, pod string, token claim.Token, reason runtime.DriftReason) {
	p.mu.Lock()
	held, ok := p.waiting[issue]
	first := !ok || held.pod != pod
	if first {
		held = reviewPodWait{pod: pod, holds: reviewHolds{}}
		p.waiting[issue] = held
	}
	if _, holding := held.holds[token]; !holding {
		held.holds[token] = p.now()
	}
	p.mu.Unlock()
	if !first {
		return
	}
	p.log.Info("supervise: the issue pod is replaced before a review role the deployment or the issue's plan defines starts, because its role-init prepares no recorded review commits for that role",
		"issue", issue, "pod", pod, "reason", reason.Text)
}

// release ends the hold of token's claim on issue's pod, where a delivery held for it ended
// undelivered (outbox.deliverHeld, and a conflict notice or a merge-forward message the workflow no
// longer owes): nothing of it waits on the pod now, and a later hold of it dates a wait of its own.
// The issue's record goes with its last hold.
func (p *reviewRolePods) release(issue string, token claim.Token) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	held, ok := p.waiting[issue]
	if !ok {
		return
	}
	delete(held.holds, token)
	if len(held.holds) == 0 {
		delete(p.waiting, issue)
	}
}

// held is a copy of the holds of the claims a delivery is held for on pod, issue's pod, each with
// the moment its hold began, and nil where none is held on that pod: what dates and names the wait
// of a review role whose process runs in the pod (waitBegan, waitingRoles), which records no wait
// of its own. The walk reads it once for each issue at each sweep, so the date and the names agree.
func (p *reviewRolePods) held(issue, pod string) reviewHolds {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if held := p.waiting[issue]; held.pod == pod && len(held.holds) > 0 {
		return maps.Clone(held.holds)
	}
	return nil
}

// keepOnly ends the hold of each claim that is not among groups, the sweep's claims by issue, which
// hold no failed or retired claim (podUpdateGroups), and forgets each issue left with no hold.
func (p *reviewRolePods) keepOnly(groups map[string][]supervise.Claim) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.waiting, func(issue string, held reviewPodWait) bool {
		maps.DeleteFunc(held.holds, func(token claim.Token, _ time.Time) bool {
			return !slices.ContainsFunc(groups[issue], func(c supervise.Claim) bool {
				return c.Token == token && !supervise.FailedOrRetired(c.State)
			})
		})
		return len(held.holds) == 0
	})
}

// releaseReviewHold ends the hold of token's claim on the pod of issue (reviewRolePods.release),
// where a delivery the outbox held for it ended undelivered: deliverHeld's ends for a claim that
// failed or retired and for a launch told already, and a conflict notice or a merge-forward
// message the workflow no longer owes. A supervisor with no review holds holds nothing.
func (r *outbox) releaseReviewHold(issue string, token claim.Token) {
	if r.supervisor != nil {
		r.supervisor.reviewHolds.release(issue, token)
	}
}
