package leancopy_test

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// Design row 4 of INFRA-3570 in the seeds: a step that runs again at its place counts the run in
// Task.Reruns, starts a fresh agent where the count reaches the deployment's RerunFreshAfter (H),
// and tells the controller at twice H. The seeds reach it on two streams of their own, so no other
// family changes its draws: generateSteps draws H and the counts a runner may hold at its start
// (withRerunLimit), and generateRerun draws a task whose step fails again and again.

// genRerunLimits are the limits a seed draws: the small ones a run of fails reaches twice over, and
// the default.
var genRerunLimits = []int64{1, 2, 3, 5}

// genRunsAgainAt says whether t stands at a place a return can take it back to (returnPlace): a
// step place with no step that implements before it, which a fail, or a failed head of a task that
// implements, runs again.
func genRunsAgainAt(t workflow.Task) bool {
	if t.State != workflow.TaskRunning || t.At < 1 || t.At > int64(len(t.Line)) {
		return false
	}
	switch t.Line[t.At-1].Phase {
	case workflow.Retro, workflow.Merging, workflow.Accepting:
		return false
	}
	return !slices.ContainsFunc(t.Line[:t.At-1], func(l workflow.LineStep) bool { return l.Implements && genIsStep(l) })
}

// genRerunCount draws the count of runs again a runner may hold for a task at a place it runs again
// at, under the limit h: none, one short of h or of twice h, or any below twice h; under no limit,
// any of 0 to 3.
func genRerunCount(r *rand.Rand, h int64) int64 {
	if h <= 0 {
		return r.Int64N(4)
	}
	return []int64{0, h - 1, 2*h - 1, r.Int64N(2 * h)}[r.IntN(4)]
}

// withRerunLimit gives s, on half the seeds, a limit drawn from genRerunLimits and, by chance, each
// task at a place it runs again at a count of its runs again there (genRerunCount).
func withRerunLimit(r *rand.Rand, s workflow.State) workflow.State {
	if r.IntN(2) == 0 {
		return s
	}
	s.RerunFreshAfter = genRerunLimits[r.IntN(len(genRerunLimits))]
	s.Tasks = slices.Clone(s.Tasks)
	for i, t := range s.Tasks {
		if genRunsAgainAt(t) && r.IntN(2) == 0 {
			s.Tasks[i].Reruns = genRerunCount(r, s.RerunFreshAfter)
		}
	}
	return s
}

// generateRerun draws, on a stream of its own, task a at a step a fail runs again (design row 4 of
// INFRA-3570): an outliner before the implementer, worked by its agent or by the owner; a tester
// alone, so a task that implements nothing; an outliner after the planner, whose fail may name the
// planner; or the implementer before the tester, which only a failed head runs again at its place.
// By chance the outliner's agent is one task b works too, or a child of the issue is open. The
// limit is 0 (never), 1, 2, 3 or 5, and a's count starts as genRerunCount draws it, mostly one short
// of the limit where a child is open, since the first return holds a's start on it. The events, each
// drawn against Go's state after the ones before it, are mostly a's fails, with its passes, failed
// heads at the head of its pull request (a first return, then repeats) or at a stale one, b's
// completions, the runner's word that the agent is free, and deliveries of the starts owed.
func generateRerun(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6539))
	outliner := workflow.LineStep{Phase: workflow.StepPhase, Role: "outliner", Claim: genClaim("outliner"), Type: workflow.TypePlanning}
	implementer := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer),
		Implements: true, Type: workflow.TypeImplementation}
	tester := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Type: workflow.TypeTesting}
	planner := workflow.LineStep{Phase: workflow.Planning, Role: workflow.Planner, Claim: genClaim(workflow.Planner),
		Type: workflow.TypePlanning}
	a := workflow.Task{ID: "a", At: 1, State: workflow.TaskRunning, PullState: workflow.PullRequestOpen, PullHead: "a1"}
	switch r.IntN(6) {
	case 0, 1:
		a.Line = []workflow.LineStep{outliner, implementer}
	case 2:
		owned := outliner
		owned.Owner = true
		a.Line = []workflow.LineStep{owned, implementer}
	case 3:
		a.Line = []workflow.LineStep{tester}
	case 4:
		a.Line, a.At = []workflow.LineStep{planner, outliner, implementer}, 2
	case 5:
		a.Line, a.At = []workflow.LineStep{implementer, tester}, 1+r.Int64N(2)
	}
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		RerunFreshAfter: []int64{0, 1, 1, 2, 2, 3, 3, 5}[r.IntN(8)]}
	h := s.RerunFreshAfter
	if genRunsAgainAt(a) {
		a.Reruns = genRerunCount(r, h)
	}
	for p := int64(1); p <= a.At; p++ {
		step := a.Line[p-1]
		s.Runs = append(s.Runs, workflow.Run{Task: "a", Place: p, Role: step.Role, Claim: step.Claim, Entry: 1, Given: true})
		if p < a.At {
			s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: p, Role: step.Role, Claim: step.Claim, Commit: "h2",
				Summary: "done", Completed: core.Time(50 + p)})
		}
	}
	switch working := a.Line[a.At-1]; {
	case working.Role == "outliner" && !working.Owner && r.IntN(3) == 0:
		// Task b works the agent of a's step under a claim of its own, so a's start waits for it.
		a.Line = slices.Clone(a.Line)
		a.Line[a.At-1].Agent = "worker"
		drafter := workflow.LineStep{Phase: workflow.StepPhase, Role: "drafter", Claim: genClaim("drafter"), Agent: "worker",
			Type: workflow.TypePlanning}
		s.Tasks = append(s.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{drafter}})
		s.Runs = append(s.Runs, workflow.Run{Task: "b", Place: 1, Role: "drafter", Claim: drafter.Claim, Entry: 1, Given: true})
		if r.IntN(2) == 0 {
			s.RunningAgentsKnown = true
			s.RunningAgents = []workflow.AgentOccupant{{Task: "b", Agent: "worker", ClaimAgent: drafter.Claim}}
		}
	case r.IntN(5) == 0:
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "todo"}}
		if h > 0 && genRunsAgainAt(a) && r.IntN(4) != 0 {
			a.Reruns = h - 1
		}
	}
	s.Tasks = append([]workflow.Task{a}, s.Tasks...)
	slices.SortFunc(s.Runs, func(x, y workflow.Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	})
	start := s
	at := core.Time(200)
	var events []workflow.Event
	for n, key := 10+r.IntN(16), 0; len(events) < n; key++ {
		at += core.Time(1 + r.IntN(20))
		e, ok := rerunEvent(r, s, at, key)
		if !ok {
			break
		}
		events = append(events, e)
		s, _ = workflow.Step(s, e)
	}
	return start, events
}

// genReportable says whether t runs at a step whose run its report may end.
func genReportable(t workflow.Task) bool {
	return t.State == workflow.TaskRunning && t.Wait == "" && t.At >= 1 && t.At <= int64(len(t.Line)) && genIsStep(t.Line[t.At-1])
}

// rerunEvent draws generateRerun's next event against s, false once no task can report and no
// start waits for its agent.
func rerunEvent(r *rand.Rand, s workflow.State, at core.Time, key int) (workflow.Event, bool) {
	a, _ := genTask(s.Tasks, "a")
	b, sharing := genTask(s.Tasks, "b")
	if !genReportable(a) && !(sharing && genReportable(b)) && len(s.AgentWaiters) == 0 {
		return workflow.Event{}, false
	}
	switch k := r.IntN(16); {
	case k < 2:
		failing := [][]string{nil, {"lint"}, {"lint", "unit"}}[r.IntN(3)]
		head := []string{"a1", "a1", "a1", "a0"}[r.IntN(4)]
		kind := []string{workflow.HeadFailedCI, workflow.HeadFailedMerge}[r.IntN(2)]
		return workflow.NewHeadFailed(at, workflow.HeadFailed{Task: "a", Head: head, Kind: kind, Failing: failing}), true
	case k < 4 && sharing && genReportable(b):
		return workflow.NewReport(at, rerunReport(r, s, b, key, 3)), true
	case k < 7 && len(s.AgentWaiters) > 0:
		w := s.AgentWaiters[r.IntN(len(s.AgentWaiters))]
		if r.IntN(3) == 0 {
			return workflow.NewWorkPoint(at, "start", fmt.Sprintf("%s/%s/%d/%s/agent-wait", s.Issue, w.Task, w.Place, w.Role),
				int64(w.Episode)), true
		}
		return workflow.NewAgentAvailable(at, s.Generation), true
	case k < 8 && len(s.Owed) > 0:
		return workflow.NewDelivered(at, s.Owed[r.IntN(len(s.Owed))].Effect), true
	case genReportable(a):
		return workflow.NewReport(at, rerunReport(r, s, a, key, 6)), true
	case len(s.AgentWaiters) > 0:
		return workflow.NewAgentAvailable(at, s.Generation), true
	}
	// Neither a reports nor a start waits, so b does.
	return workflow.NewReport(at, rerunReport(r, s, b, key, 3)), true
}

// rerunReport is a report of the latest run of t at its place: at a step of testing or step, a pass
// one time in passes, else a fail, which at a later place names an earlier step to return to one
// time in four; at any other step, the completion that moves the task on.
func rerunReport(r *rand.Rand, s workflow.State, t workflow.Task, key, passes int) workflow.Report {
	step := t.Line[t.At-1]
	rep := workflow.Report{Key: fmt.Sprintf("rerun-%d", key), Claim: step.Claim, Role: step.Role, Task: t.ID,
		Generation: s.Generation, Serving: s.Generation, Commit: "h2", Summary: "done"}
	if i, ok := genLatest(s.Runs, t.ID, t.At, step.Role); ok {
		rep.Claim, rep.Entry = s.Runs[i].Claim, s.Runs[i].Entry
	}
	if step.Phase == workflow.Testing || step.Phase == workflow.StepPhase {
		rep.Verdict = workflow.VerdictPass
		if r.IntN(passes) != 0 {
			rep.Verdict, rep.Summary = workflow.VerdictFail, "fails again"
			if t.At > 1 && r.IntN(4) == 0 {
				rep.ReturnTo = 1 + r.Int64N(t.At-1)
			}
		}
	}
	if genWriter(step.Phase) == step.Role {
		rep.Body = `{"head":"h2"}`
		rep.Write, rep.Record, rep.Version, rep.Session = workflow.WriteWritten, "rec-"+rep.Key, 1, "s-"+rep.Role
	}
	return rep
}

// genStarts counts the starts of task among effects (owe_task, await_agent and await_children) that
// begin a new session of its claim, and those that do not.
func genStarts(effects []workflow.Effect, task string) (fresh, stale int) {
	for _, f := range effects {
		switch {
		case f.Owe.Task != task || f.Kind != workflow.EffectOweTask && f.Kind != workflow.EffectAwaitAgent &&
			f.Kind != workflow.EffectAwaitChildren:
		case f.Owe.Fresh:
			fresh++
		default:
			stale++
		}
	}
	return fresh, stale
}

// genNoticesOf counts the notices of kind about task among effects addressed to to.
func genNoticesOf(effects []workflow.Effect, task, kind, to string) int {
	n := 0
	for _, f := range effects {
		if f.Kind == workflow.EffectNotice && f.Notice.Kind == kind && f.Notice.Task == task && f.Notice.To == to {
			n++
		}
	}
	return n
}

// reachedRerun marks the outcomes of design row 4 that e reaches, each read from Go's answer to it:
// a count that reaches the limit or twice it, on a step its agent works or the owner does; a count
// set to 0 as its task leaves the place; a failed head that runs the task's own place again, and one
// repeated at the head of the last return; and the fresh start held on a busy agent, released from
// that wait, or held on open children.
func reachedRerun(seen map[string]bool, before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect) {
	h := before.RerunFreshAfter
	for _, u := range after.Tasks {
		t, ok := genTask(before.Tasks, u.ID)
		if !ok || u.At < 1 || u.At > int64(len(u.Line)) {
			continue
		}
		owner := u.Line[u.At-1].Owner
		fresh, stale := genStarts(effects, u.ID)
		toOwner := genNoticesOf(effects, u.ID, workflow.NoticeRerunFresh, before.Owner)
		toController := genNoticesOf(effects, u.ID, workflow.NoticeRerunController, "")
		counted := h > 0 && u.Reruns == t.Reruns+1
		switch {
		case counted && u.Reruns == h && !owner && fresh == 1 && stale == 0 && toOwner == 1 && toController == 0:
			seen["rerun at the limit starts fresh and tells the owner"] = true
		case counted && u.Reruns == h && owner && fresh == 1 && stale == 0 && toOwner == 0 && toController == 1:
			seen["rerun of an owner-worked step at the limit starts fresh and tells the controller"] = true
		case counted && u.Reruns == 2*h && !owner && fresh == 0 && stale == 1 && toOwner == 0 && toController == 1:
			seen["rerun at twice the limit tells the controller"] = true
		case counted && u.Reruns == 2*h && owner && fresh == 0 && stale == 1 && toOwner == 0 && toController == 0:
			seen["rerun of an owner-worked step at twice the limit tells no one"] = true
		}
		if t.Reruns > 0 && u.Reruns == 0 {
			switch {
			case slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectEndStep && f.Step.Task == u.ID && f.Step.Result == workflow.ResultPassed
			}):
				seen["rerun count set to 0 by a pass that moves the task on"] = true
			case u.At < t.At && u.Pass > t.Pass:
				seen["rerun count set to 0 by a return to another place"] = true
			}
		}
		if hf := e.HeadFailed; e.Kind == workflow.EventHeadFailed && hf.Task == u.ID {
			if u.At == t.At && u.Pass == t.Pass+1 && u.Reruns == t.Reruns+1 {
				seen["head_failed return to the task's own place counted"] = true
			}
			if hf.Head != "" && hf.Head == t.PullHead && hf.Head == t.LastReturn.Head && t.Reruns > 0 && u.Reruns == t.Reruns &&
				fresh+stale == 0 {
				seen["head_failed repeated at the head of the last return keeps the count"] = true
			}
		}
	}
	for _, f := range effects {
		switch {
		case f.Kind == workflow.EffectAwaitAgent && f.Owe.Fresh &&
			slices.ContainsFunc(after.AgentWaiters, func(w workflow.AgentWaiter) bool { return w.Episode == f.ID && w.Start.Fresh }):
			seen["fresh start held on a busy agent"] = true
		case f.Kind == workflow.EffectAwaitChildren && f.Owe.Fresh && after.ChildrenWait.Owner == f.Owe.Task && after.ChildrenWait.Fresh:
			seen["fresh start held on open children"] = true
		}
	}
	if e.Kind != workflow.EventAgentAvailable && !(e.Kind == workflow.EventWorkPoint && e.Point.Kind == "start") {
		return
	}
	for _, w := range before.AgentWaiters {
		released := slices.ContainsFunc(effects, func(f workflow.Effect) bool { return isStartedClose(f) && f.Close.Episode == int64(w.Episode) })
		if w.Start.Fresh && released && slices.ContainsFunc(effects, func(f workflow.Effect) bool {
			return f.Kind == workflow.EffectOweTask && f.Owe.Task == w.Task && f.Owe.FromAgentWait && f.Owe.Fresh
		}) {
			seen["fresh agent wait released as a fresh start"] = true
		}
	}
}
