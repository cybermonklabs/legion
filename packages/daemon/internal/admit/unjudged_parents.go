package admit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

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

type childWaitLineKey struct{}

type childWaitLine struct {
	read     bool
	unjudged map[string]struct{}
	judged   map[string]childWaitJudgement
}

type childWaitJudging struct {
	admission  *Admission
	line       *childWaitLine
	remembered map[string]childWaitJudgement
	running    map[string]struct{}
	unjudged   map[string]struct{}
	judged     map[string]childWaitJudgement
}

type unjudgedParent struct {
	tries   int
	resting bool
}

type parentRest struct {
	key    string
	parent *unjudgedParent
	tries  int
	wait   time.Duration
}

func withChildWaitLine(ctx context.Context) context.Context {
	return context.WithValue(ctx, childWaitLineKey{}, &childWaitLine{})
}

func (a *Admission) childWaitJudging(ctx context.Context, issues []record.Issue, facts record.LineFacts) *childWaitJudging {
	line, ok := ctx.Value(childWaitLineKey{}).(*childWaitLine)
	if !ok {
		return nil
	}
	a.mu.Lock()
	remembered := a.childWaitsJudged
	a.mu.Unlock()
	return &childWaitJudging{admission: a, line: line, remembered: remembered, running: record.RunningRoots(issues, facts),
		unjudged: make(map[string]struct{}), judged: make(map[string]childWaitJudgement)}
}

func (j *childWaitJudging) judge(ctx context.Context, tx pgx.Tx, issue record.Issue, facts record.LineFacts) {
	if j == nil {
		return
	}
	judgement, known, readNow := judgedChildWait(ctx, issue, j.remembered)
	if known {
		j.judged[issue.Key] = judgement
	}
	if leavesChildWaitUnjudged(issue, facts, judgement, known, readNow) && j.admission.settlesChildWait(ctx, tx, issue, facts, j.running) {
		j.unjudged[issue.Key] = struct{}{}
	}
}

func (j *childWaitJudging) end() {
	if j != nil {
		*j.line = childWaitLine{read: true, unjudged: j.unjudged, judged: j.judged}
	}
}

func judgedChildWait(ctx context.Context, issue record.Issue, remembered map[string]childWaitJudgement) (judged childWaitJudgement, known, readNow bool) {
	if read, found := taskAdmissionReadOf(ctx, issue.Key); found {
		switch {
		case dispatch.NoRouteAtV2(read.err):
			return childWaitJudgement{revision: issue.LastDispatchSeq, stepBased: true}, true, true
		case read.err == nil && read.revision >= issue.LastDispatchSeq:
			return childWaitJudgement{revision: read.revision, stepBased: read.positionalPlan}, true, true
		}
	}
	judged, found := remembered[issue.Key]
	return judged, found && judged.revision >= issue.LastDispatchSeq, false
}

func leavesChildWaitUnjudged(issue record.Issue, facts record.LineFacts, judged childWaitJudgement, known, readNow bool) bool {
	_, first := record.ChildWaitsOf(facts)[issue.Key]
	_, started := facts.StartedParentWaits[issue.Key]
	if issue.WaitsOnChildren() || !first && !started {
		return false
	}
	return !known || judged.stepBased && (started || !readNow && issue.ReleasedForWaitAt == nil)
}

func (a *Admission) settlesChildWait(ctx context.Context, tx pgx.Tx, issue record.Issue, facts record.LineFacts, running map[string]struct{}) bool {
	wait, started := facts.StartedParentWaits[issue.Key]
	if !started {
		return true
	}
	if _, runs := running[issue.Tree]; !runs || issue.Project != a.project || !record.InWorkflow(issue) {
		return false
	}
	holds, err := a.engine.HoldsForChildren(ctx, tx, issue, wait.Open)
	return err != nil || holds
}

func (a *Admission) rebuildUnjudged(line childWaitLine) {
	a.childWaitsJudged = line.judged
	for key := range a.unjudged {
		if _, kept := line.unjudged[key]; !kept {
			delete(a.unjudged, key)
		}
	}
	if a.unjudged == nil {
		a.unjudged = make(map[string]*unjudgedParent, len(line.unjudged))
	}
	for key := range line.unjudged {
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
	return min(unjudgedRestFirst<<min(max(tries-1, 0), 20), unjudgedRestCap)
}

func (a *Admission) restUnjudged() []parentRest {
	var rests []parentRest
	for key, parent := range a.unjudged {
		if parent.resting {
			continue
		}
		parent.tries++
		parent.resting = true
		rests = append(rests, parentRest{key: key, parent: parent, tries: parent.tries, wait: unjudgedRest(parent.tries)})
	}
	return rests
}

func (a *Admission) startRests(rests []parentRest, after func(time.Duration, func())) {
	if after == nil {
		after = afterFunc
	}
	for _, rest := range rests {
		if rest.wait == unjudgedRestCap && unjudgedRest(rest.tries-1) < unjudgedRestCap {
			a.log.Warn("admission: the owed pass still leaves the child wait of a parent unjudged; it tries again every 5 minutes",
				"issue", rest.key, "tries", rest.tries)
		}
		after(rest.wait, func() { a.restEnded(rest.key, rest.parent, rest.tries) })
	}
}

func (a *Admission) restEnded(key string, parent *unjudgedParent, tries int) {
	a.mu.Lock()
	if a.unjudged[key] != parent || parent.tries != tries {
		a.mu.Unlock()
		return
	}
	parent.resting = false
	owe := !a.unjudgedPaused && a.owed <= a.paid
	a.mu.Unlock()
	if owe {
		a.owe(false)
	}
}
