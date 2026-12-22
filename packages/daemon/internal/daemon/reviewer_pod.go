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
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// reviewRolePods holds the tasks and held messages of a review role the deployment or the issue's
// plan defines whose issue's live pod lacks the role-init that prepares its recorded review
// commits. For each issue it records the pod its review roles await and, for each delivery held
// there, the claim it is held for and when that hold began: a claim's machine names its pending
// task by its one source (supervise.PendingTaskHold), and the outbox names each row by its own id
// (outboxHoldSource), so one held thing is one hold. It logs the pod when a delivery of the issue
// is first held on it, and again only after every hold there has ended; the pod-update walk dates
// and names the wait of a review role whose process runs in the pod from its oldest hold
// (held, waitBegan, waitingRoles), which records no wait of its own. A hold ends with the thing it
// was taken for: the delivery gets through (waits), the machine retires its held task
// (supervise.Deps.DeliveryHoldEnds), the held row ends undelivered (outbox.releaseReviewHold), or
// the claim fails or retires (keepOnly). This map is memory-only: a restarted daemon checks and
// records each hold again, as a claim's machine begins its own wait on a pod again
// (supervise.Claim.AwaitsPodSince).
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

// reviewPodWait is the pod an issue's review roles await, and the moment each delivery held there
// began to wait.
type reviewPodWait struct {
	pod   string
	holds map[reviewHoldKey]time.Time
}

// reviewHoldKey is one held delivery of an issue's pod: the claim it is held for, and the name its
// holder gives it (supervise.Deps.DeliveryWaits's source).
type reviewHoldKey struct {
	token  claim.Token
	source string
}

// reviewHolds is, for each claim a delivery is held for on an issue's pod, the moment its oldest
// hold began (reviewRolePods.held). Nil holds nothing.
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
// reads no role's definition. source names the held thing, so each hold ends with its own
// (release). The plugin's contract does not exempt it. With no live pod, the next launch creates
// one at this daemon's contract, so nothing waits. A delivery that does not wait ends its own
// hold: its role is no review role now (a later version of the plan can change its type), its pod
// prepares the commits, or it has no pod, and either way that delivery waits no longer.
func (p *reviewRolePods) waits(c supervise.Claim, reviews bool, source string) error {
	if p == nil {
		return nil
	}
	if c.Role == claim.RoleReviewer || !reviews {
		p.release(c.Issue, c.Token, source)
		return nil
	}
	if p.pods != nil && c.Issue != "" {
		if pod, reason, lacks := p.pods.PodLacksReviewCommits(c.Issue, c.Role); lacks {
			p.hold(c.Issue, pod, reviewHoldKey{token: c.Token, source: source}, reason)
			return routineWaiting{err: wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
				c.Role, c.Issue, pod, reason.Text)}
		}
	}
	p.release(c.Issue, c.Token, source)
	return nil
}

// hold records that the delivery key names is held on pod, issue's live pod, from now where that
// delivery holds nothing there yet, and logs the pod where no delivery of the issue was held on it,
// with the reason the runtime gives (sandbox.Contracts.ReviewRolesGap: the contract the pod records
// and the capability it needs).
func (p *reviewRolePods) hold(issue, pod string, key reviewHoldKey, reason runtime.DriftReason) {
	p.mu.Lock()
	held, ok := p.waiting[issue]
	first := !ok || held.pod != pod
	if first {
		held = reviewPodWait{pod: pod, holds: map[reviewHoldKey]time.Time{}}
		p.waiting[issue] = held
	}
	if _, holding := held.holds[key]; !holding {
		held.holds[key] = p.now()
	}
	p.mu.Unlock()
	if !first {
		return
	}
	p.log.Info("supervise: the issue pod is replaced before a review role the deployment or the issue's plan defines starts, because its role-init prepares no recorded review commits for that role",
		"issue", issue, "pod", pod, "reason", reason.Text)
}

// release ends the hold of the delivery source names for token's claim on issue's pod: that
// delivery got past the wait (waits), was retired by the claim's machine
// (supervise.Deps.DeliveryHoldEnds), or ended undelivered (outbox.releaseReviewHold). Every other
// hold of the claim stands. The issue's record goes with its last hold.
func (p *reviewRolePods) release(issue string, token claim.Token, source string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	held, ok := p.waiting[issue]
	if !ok {
		return
	}
	delete(held.holds, reviewHoldKey{token: token, source: source})
	if len(held.holds) == 0 {
		delete(p.waiting, issue)
	}
}

// held is, for each claim a delivery is held for on pod, issue's pod, the moment its oldest hold
// began, and nil where none is held on that pod: what dates and names the wait of a review role
// whose process runs in the pod (waitBegan, waitingRoles), which records no wait of its own. The
// walk reads it once for each issue in each sweep, so the date and the names agree.
func (p *reviewRolePods) held(issue, pod string) reviewHolds {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	held, ok := p.waiting[issue]
	if !ok || held.pod != pod || len(held.holds) == 0 {
		return nil
	}
	oldest := reviewHolds{}
	for key, at := range held.holds {
		if began, seen := oldest[key.token]; !seen || at.Before(began) {
			oldest[key.token] = at
		}
	}
	return oldest
}

// keepOnly ends every hold of a claim that is not among groups, the sweep's claims by issue
// (podUpdateGroups, which leaves out over claims), or that runs nothing (supervise.RunsNothingState:
// queued or failed), and forgets each issue left with no hold: such a claim holds nothing, whatever
// was held for it.
func (p *reviewRolePods) keepOnly(groups map[string][]supervise.Claim) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.waiting, func(issue string, held reviewPodWait) bool {
		maps.DeleteFunc(held.holds, func(key reviewHoldKey, _ time.Time) bool {
			return !slices.ContainsFunc(groups[issue], func(c supervise.Claim) bool {
				return c.Token == key.token && !supervise.RunsNothingState(c.State)
			})
		})
		return len(held.holds) == 0
	})
}

// releaseReviewHold ends the hold of the row id names for token's claim on the pod of issue
// (reviewRolePods.release), where the outbox's held row ended undelivered: deliverHeld's end for a
// claim that failed, and a conflict notice or a merge-forward message the workflow no
// longer owes. A supervisor with no review holds holds nothing.
func (r *outbox) releaseReviewHold(issue string, token claim.Token, id int64) {
	if r.supervisor != nil {
		r.supervisor.reviewHolds.release(issue, token, outboxHoldSource(id))
	}
}

// outboxHoldSource names an outbox row as the holder of a review hold (reviewHoldKey.source), apart
// from the source a claim's machine names its pending task by (supervise.PendingTaskHold).
func outboxHoldSource(id int64) string { return "outbox row " + strconv.FormatInt(id, 10) }
