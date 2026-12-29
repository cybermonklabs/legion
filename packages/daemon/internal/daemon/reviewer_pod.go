package daemon

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

type reviewRolePods struct {
	pods runtime.IssuePodReviewCommits
	now  func() time.Time
	log  *slog.Logger

	mu      sync.Mutex
	waiting map[string]reviewPodWait
}

type reviewPodWait struct {
	pod   string
	holds map[reviewHoldKey]time.Time
}

type reviewHoldKey struct {
	token  claim.Token
	source string
}

type reviewHolds map[claim.Token]time.Time

func newReviewRolePods(rt runtime.Runtime, now func() time.Time, log *slog.Logger) *reviewRolePods {
	p := &reviewRolePods{now: now, log: log, waiting: map[string]reviewPodWait{}}
	p.pods, _ = rt.(runtime.IssuePodReviewCommits)
	return p
}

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
			return wait.Routine(wait.Errorf("the review role %s of %s waits for its pod %s to be replaced: %s",
				c.Role, c.Issue, pod, reason.Text))
		}
	}
	p.release(c.Issue, c.Token, source)
	return nil
}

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
	p.log.Info("supervise: the issue pod is replaced before a review role the issue's plan defines starts, because its role-init prepares no recorded review commits for that role",
		"issue", issue, "pod", pod, "reason", reason.Text)
}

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

func (r *outbox) releaseReviewHold(issue string, token claim.Token, id int64) {
	if r.supervisor != nil {
		r.supervisor.reviewHolds.release(issue, token, outboxHoldSource(id))
	}
}

func outboxHoldSource(id int64) string { return "outbox row " + strconv.FormatInt(id, 10) }
