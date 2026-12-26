package daemon

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type reviewRolePods struct {
	pods runtime.IssuePodReviewCommits
	now  func() time.Time
	log  *slog.Logger

	mu      sync.Mutex
	waiting map[string]reviewPodWait
}

type reviewPodWait struct {
	holds map[reviewHoldKey]reviewPodHold
}

type reviewPodHold struct {
	pod string
	at  time.Time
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
		var name, expected string
		if c.InPodRound() {
			name, expected = c.UpdateSandbox, strings.TrimPrefix(c.UpdateRound, supervise.PodRoundPrefix)
		} else if loc := podLocator(c); loc != nil && loc.Sandbox != nil {
			name, expected = loc.Sandbox.Name, loc.Sandbox.PodUID
		}
		if pod, reason, lacks := podLacksReviewCommits(p.pods, c.Issue, name, c.Role); lacks && (expected == "" || expected == pod) {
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
	if !ok {
		held = reviewPodWait{holds: map[reviewHoldKey]reviewPodHold{}}
		p.waiting[issue] = held
	}
	before, holding := held.holds[key]
	if !holding || before.pod != pod {
		held.holds[key] = reviewPodHold{pod: pod, at: p.now()}
	}
	p.mu.Unlock()
	if ok && (!holding || before.pod == pod) {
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
	if !ok {
		return nil
	}
	var oldest reviewHolds
	for key, hold := range held.holds {
		if hold.pod != pod {
			continue
		}
		if oldest == nil {
			oldest = reviewHolds{}
		}
		if began, seen := oldest[key.token]; !seen || hold.at.Before(began) {
			oldest[key.token] = hold.at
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
		maps.DeleteFunc(held.holds, func(key reviewHoldKey, _ reviewPodHold) bool {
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
