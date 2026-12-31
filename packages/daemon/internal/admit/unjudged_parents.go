package admit

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	unjudgedRestFirst = 2 * time.Second
	unjudgedRestCap   = 5 * time.Minute
)

type childWaitJudgement struct {
	revision  int64
	stepBased bool
}

type unjudgedParent struct {
	tries   int
	resting bool
	rest    uint64
	capped  bool
}

type parentRest struct {
	key    string
	tries  int
	rest   uint64
	wait   time.Duration
	capped bool
}

func judgedChildWait(ctx context.Context, issue record.Issue, remembered map[string]childWaitJudgement) (childWaitJudgement, bool) {
	if read, found := taskAdmissionReadOf(ctx, issue.Key); found {
		switch {
		case dispatch.NoRouteAtV2(read.err):
			return childWaitJudgement{revision: issue.LastDispatchSeq, stepBased: true}, true
		case read.err == nil && read.revision >= issue.LastDispatchSeq:
			return childWaitJudgement{revision: read.revision, stepBased: read.positionalPlan}, true
		}
	}
	judged, found := remembered[issue.Key]
	return judged, found && judged.revision >= issue.LastDispatchSeq
}

func leavesChildWaitUnjudged(issue record.Issue, facts record.LineFacts, judged childWaitJudgement, known bool) bool {
	_, first := record.ChildWaitsOf(facts)[issue.Key]
	_, started := facts.StartedParentWaits[issue.Key]
	if issue.WaitsOnChildren() || !first && !started {
		return false
	}
	return !known || judged.stepBased && started
}

func (a *Admission) rebuildUnjudged(set map[string]struct{}, judged map[string]childWaitJudgement) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.childWaitsJudged = judged
	for key := range a.unjudged {
		if _, kept := set[key]; !kept {
			delete(a.unjudged, key)
		}
	}
	if a.unjudged == nil {
		a.unjudged = make(map[string]*unjudgedParent, len(set))
	}
	for key := range set {
		if a.unjudged[key] == nil {
			a.unjudged[key] = &unjudgedParent{}
		}
	}
}

func (a *Admission) unjudgedDue() bool {
	for _, parent := range a.unjudged {
		if !parent.resting {
			return true
		}
	}
	return false
}

func unjudgedRest(tries int) time.Duration {
	return min(unjudgedRestFirst<<min(tries-1, 20), unjudgedRestCap)
}

func (a *Admission) restUnjudged() []parentRest {
	rests := make([]parentRest, 0, len(a.unjudged))
	for key, parent := range a.unjudged {
		parent.tries++
		parent.resting = true
		parent.rest++
		wait := unjudgedRest(parent.tries)
		capped := wait == unjudgedRestCap && !parent.capped
		parent.capped = parent.capped || capped
		rests = append(rests, parentRest{key: key, tries: parent.tries, rest: parent.rest, wait: wait, capped: capped})
	}
	return rests
}

func (a *Admission) startRests(rests []parentRest, after func(time.Duration, func())) {
	if after == nil {
		after = afterFunc
	}
	for _, rest := range rests {
		if rest.capped {
			a.log.Warn("admission: the owed pass still leaves the child wait of a parent unjudged; it gives up waiting longer and tries it again every rest",
				"issue", rest.key, "tries", rest.tries, "rest", rest.wait)
		}
		after(rest.wait, func() { a.restEnded(rest.key, rest.rest) })
	}
}

func (a *Admission) restEnded(key string, rest uint64) {
	a.mu.Lock()
	parent := a.unjudged[key]
	if parent == nil || parent.rest != rest {
		a.mu.Unlock()
		return
	}
	parent.resting = false
	owe := a.owed <= a.paid
	a.mu.Unlock()
	if owe {
		a.owe(false)
	}
}
