package daemon_test

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

const (
	wfSeedBase  uint64 = 6532
	wfSeedCount        = 48
)

type wfStepFunc func(daemon.Limits, daemon.WorkflowState, daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect)

var (
	wfIssueKeys = []string{"LEG-7", "LEG-8", "LEG-9"}
	wfOwners    = []string{"LEG-1/architect", "LEG-2/architect"}
	wfHeads     = []string{"h1", "h2"}
	wfBodies    = []string{`{"head":"h2"}`, `{"verdict":"pass"}`, `{"note":"é"}`}
)

func wfLineOf(r *rand.Rand, issue string) []workflow.LineStep {
	claim := func(role string) string { return issue + "/" + role }
	step := func(p workflow.Phase, role string, implements bool) workflow.LineStep {
		return workflow.LineStep{Phase: p, Role: role, Claim: claim(role), Implements: implements}
	}
	switch r.IntN(4) {
	case 0:
		return []workflow.LineStep{step(workflow.Planning, workflow.Planner, false),
			step(workflow.Implementing, workflow.Implementer, true), step(workflow.Testing, workflow.Tester, false),
			step(workflow.Reviewing, workflow.Reviewer, false), step(workflow.Retro, workflow.Implementer, false),
			step(workflow.Merging, workflow.Merger, false)}
	case 1:
		return []workflow.LineStep{step(workflow.StepPhase, "auditor", false),
			step(workflow.Implementing, workflow.Implementer, true), step(workflow.Testing, workflow.Tester, false)}
	case 2:
		return []workflow.LineStep{step(workflow.Implementing, workflow.Implementer, true),
			step(workflow.Testing, workflow.Tester, false),
			{Phase: workflow.Accepting, Role: workflow.Architect, Claim: wfOwners[0]}}
	}
	return []workflow.LineStep{step(workflow.StepPhase, "builder", r.IntN(2) == 0),
		step(workflow.StepPhase, "auditor", false)}
}

func wfWriter(p workflow.Phase) string {
	switch p {
	case workflow.Planning:
		return workflow.Planner
	case workflow.Implementing:
		return workflow.Implementer
	case workflow.Testing:
		return workflow.Tester
	case workflow.Reviewing:
		return workflow.Reviewer
	}
	return ""
}

type wfGen struct {
	r    *rand.Rand
	a    *rand.Rand
	l    daemon.Limits
	s    daemon.WorkflowState
	at   core.Time
	keys int
}

func generateWorkflow(seed uint64) (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) {
	r := rand.New(rand.NewPCG(seed, seed^0x6532))
	g := &wfGen{r: r, a: rand.New(rand.NewPCG(seed, seed^0x6533)), at: core.Time(1_700_000_000_000 + r.Int64N(1_000_000))}
	g.l = genLimits(r)
	start := wfOnMain(g.agentWaits(g.start()), rand.New(rand.NewPCG(seed, seed^0x6539)))
	g.s = start
	n := 120 + r.IntN(120)
	evs := make([]daemon.WorkflowEvent, 0, n)
	for range n {
		e := g.event()
		evs = append(evs, e)
		g.s, _ = daemon.StepWorkflow(g.l, g.s, e)
		if e, ok := g.agentEvent(); ok {
			evs = append(evs, e)
			g.s, _ = daemon.StepWorkflow(g.l, g.s, e)
		}
	}
	return g.l, start, evs
}

func wfAgentWaitSubject(issue string, w workflow.AgentWaiter) string {
	return fmt.Sprintf("%s/%s/%d/%s/agent-wait", issue, w.Task, w.Place, w.Role)
}

func wfStartable(is workflow.State, t workflow.Task) (workflow.LineStep, string, bool) {
	if t.ID == "" || t.State != workflow.TaskRunning || t.Wait != "" || t.At < 1 || t.At > int64(len(t.Line)) {
		return workflow.LineStep{}, "", false
	}
	step := t.Line[t.At-1]
	if step.Owner || step.Phase == workflow.Accepting || step.Phase == workflow.Merging {
		return workflow.LineStep{}, "", false
	}
	claim := step.Claim
	if step.Phase == workflow.Retro && t.OwnersRetro {
		claim = is.OwnArchitect
	}
	return step, claim, true
}

func (g *wfGen) agentWaits(s daemon.WorkflowState) daemon.WorkflowState {
	a := g.a
	for i := range s.Issues {
		is := &s.Issues[i]
		for range a.IntN(3) {
			s.Table = g.heldStart(s.Table, is)
		}
		for _, o := range is.Owed {
			if a.IntN(3) != 0 {
				is.OpenRuns = append(is.OpenRuns, workflow.OpenRun{Generation: is.Generation, Task: o.Task, Place: o.Place,
					Role: o.Role, Claim: o.Claim, Entry: o.Entry})
			}
		}
		slices.SortFunc(is.OpenRuns, func(x, y workflow.OpenRun) int {
			return cmp.Or(cmp.Compare(x.Generation, y.Generation), cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place),
				cmp.Compare(x.Role, y.Role), cmp.Compare(x.Entry, y.Entry))
		})
	}
	return s
}

func (g *wfGen) heldStart(t daemon.Table, is *workflow.State) daemon.Table {
	a := g.a
	episode := is.LastEffect + 1
	if episode <= 0 {
		return t
	}
	since := g.at - core.Time(a.Int64N(200_000))
	w := workflow.AgentWaiter{Generation: is.Generation, Since: since, Episode: episode}
	if shape := a.IntN(4); shape == 0 {
		w.Task, w.Place, w.Role, w.Claim = "gone", 1, workflow.Implementer, is.Issue+"/"+workflow.Implementer
		w.ClaimAgent = w.Claim
		w.Start = workflow.Owe{Claim: w.Claim, Role: w.Role, Task: w.Task, Place: w.Place, Phase: workflow.Implementing}
	} else {
		var startable []int
		for ti, task := range is.Tasks {
			if _, _, ok := wfStartable(*is, task); ok {
				startable = append(startable, ti)
			}
		}
		if len(startable) == 0 {
			return t
		}
		ti := startable[a.IntN(len(startable))]
		task := is.Tasks[ti]
		step, claim, _ := wfStartable(*is, task)
		switch shape {
		case 2:
			claim += "-2"
		case 3:
			w.Generation--
		}
		w.Task, w.Place, w.Role, w.Claim, w.Agent, w.ClaimAgent = task.ID, task.At, step.Role, claim, step.Agent, step.ClaimAgent
		if w.ClaimAgent == "" {
			w.ClaimAgent = claim
		}
		w.Start = workflow.Owe{Claim: claim, Role: step.Role, Task: task.ID, Place: task.At, Phase: step.Phase}
		if shape != 3 {
			is.Tasks[ti].Wait = workflow.WaitAgent
			var kept []workflow.Owed
			for _, o := range is.Owed {
				if o.Task != task.ID || o.Place != task.At || o.Role != step.Role {
					kept = append(kept, o)
					continue
				}
				id := daemon.ID{Kind: workflow.ObligationStep, Subject: wfSubject(is.Issue, o.Task, o.Place, o.Role, o.Entry),
					Episode: int64(o.Effect)}
				if _, held := wfFind(t, id); held {
					t, _ = daemon.StepTable(g.l, t, daemon.MootEvent(since, core.Moot{Kind: id.Kind, Subject: id.Subject,
						Episode: id.Episode, By: core.EntrySuperseded}))
				}
			}
			is.Owed = kept
		}
	}
	is.LastEffect = episode
	is.AgentWaiters = append(is.AgentWaiters, w)
	slices.SortFunc(is.AgentWaiters, func(x, y workflow.AgentWaiter) int {
		return cmp.Or(cmp.Compare(x.Since, y.Since), cmp.Compare(x.Task, y.Task), cmp.Compare(x.Episode, y.Episode))
	})
	t, _ = daemon.StepTable(g.l, t, daemon.OpenEvent(since, core.Open{Kind: "start", Subject: wfAgentWaitSubject(is.Issue, w),
		Episode: int64(episode), Owner: is.Owner, WorkLimit: core.StartBound}))
	return t
}

func (g *wfGen) agentEvent() (daemon.WorkflowEvent, bool) {
	a := g.a
	if a.IntN(4) != 0 {
		return daemon.WorkflowEvent{}, false
	}
	g.at += core.Time(1 + a.Int64N(2_000))
	is := g.s.Issues[a.IntN(len(g.s.Issues))]
	t := is.Tasks[a.IntN(len(is.Tasks))]
	switch k := a.IntN(10); {
	case k < 3:
		if step, claim, ok := wfStartable(is, t); ok {
			start := workflow.Owe{Claim: claim, Role: step.Role, Task: t.ID, Place: t.At, Phase: step.Phase,
				MovedBack: a.IntN(4) == 0}
			if a.IntN(8) == 0 {
				start.Place = 1 + a.Int64N(int64(len(t.Line)))
			}
			return daemon.WorkflowCoreEvent(is.Issue, workflow.NewAwaitAgent(g.at, start)), true
		}
		fallthrough
	case k < 6:
		generation := is.Generation
		if a.IntN(8) == 0 {
			generation--
		}
		return daemon.WorkflowCoreEvent(is.Issue, workflow.NewAgentAvailable(g.at, generation)), true
	case k < 9:
		return daemon.WorkflowCoreEvent(is.Issue, workflow.NewSettle(g.at)), true
	}
	place := t.At
	if a.IntN(4) == 0 {
		place = 1 + a.Int64N(int64(len(t.Line)))
	}
	return daemon.WorkflowCoreEvent(is.Issue, workflow.NewSettleStartAgain(g.at, t.ID, place, 0, "")), true
}

func (g *wfGen) start() daemon.WorkflowState {
	r := g.r
	var s daemon.WorkflowState
	for _, key := range wfIssueKeys {
		if len(s.Issues) > 0 && r.IntN(3) == 0 {
			continue
		}
		s.Issues = append(s.Issues, g.issue(key))
	}
	for _, is := range s.Issues {
		for _, o := range is.Owed {
			if r.IntN(8) == 0 {
				continue
			}
			s.Table, _ = daemon.StepTable(g.l, s.Table, daemon.OpenEvent(g.at-core.Time(r.Int64N(200_000)),
				core.Open{Kind: workflow.ObligationStep, Subject: wfSubject(is.Issue, o.Task, o.Place, o.Role, o.Entry),
					Episode: int64(o.Effect), Owner: is.Owner, WorkLimit: core.DeliverBound}))
		}
	}
	if r.IntN(3) == 0 {
		s.Table, _ = daemon.StepTable(g.l, s.Table, daemon.OpenEvent(g.at, core.Open{Kind: "wait", Subject: "w1",
			Episode: 1, Owner: wfOwners[0], Until: g.at + core.Time(r.Int64N(50_000))}))
	}
	if r.IntN(3) == 0 {
		s.Table, _ = daemon.StepTable(g.l, s.Table, daemon.OpenEvent(g.at, core.Open{Kind: workflow.ObligationStep,
			Subject: "LEG-404/a/1/tester/1", Episode: 3, Owner: wfOwners[1], WorkLimit: core.DeliverBound}))
	}
	return s
}

func (g *wfGen) issue(key string) workflow.State {
	r := g.r
	s := workflow.State{Issue: key, Tree: "LEG-1", Generation: 1 + r.Int64N(2), Owner: wfOwners[r.IntN(len(wfOwners))],
		Lingers: r.IntN(16) == 0, Attests: r.IntN(3) == 0}
	switch r.IntN(8) {
	case 0:
	case 1:
		s.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h2"}
	case 2:
		s.PullRequest = workflow.PullRequest{State: workflow.PullRequestClosed, Head: "h1"}
	default:
		s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}
	}
	high := map[string]int64{}
	var last core.EffectID
	owe := func(u workflow.Run) {
		last += 2
		s.Owed = append(s.Owed, workflow.Owed{Effect: last - 1, Claim: u.Claim, Task: u.Task, Place: u.Place,
			Role: u.Role, Entry: u.Entry})
	}
	ids := []string{"a", "b"}
	if r.IntN(3) == 0 {
		ids = []string{""}
	}
	for _, id := range ids[:1+r.IntN(len(ids))] {
		line := wfLineOf(r, key)
		t := workflow.Task{ID: id, Line: line, At: 1, State: workflow.TaskRunning}
		if r.IntN(2) == 0 {
			t.At = 1 + r.Int64N(int64(len(line)))
		}
		var runs []workflow.Run
		for p := int64(1); p <= t.At; p++ {
			step := line[p-1]
			if step.Phase == workflow.Accepting {
				runs = append(runs, workflow.Run{Task: id, Place: p, Role: step.Role, Claim: step.Claim})
				continue
			}
			high[step.Role]++
			u := workflow.Run{Task: id, Place: p, Role: step.Role, Claim: step.Claim, Entry: high[step.Role], Given: true}
			if r.IntN(2) == 0 {
				u.Phase = step.Phase
			}
			runs = append(runs, u)
		}
		s.Runs = append(s.Runs, runs...)
		cur := runs[len(runs)-1]
		if t.At > 1 && runs[0].Given && (!line[0].Implements || r.IntN(2) == 0) {
			owe(runs[0])
		}
		if cur.Given && r.IntN(4) != 0 {
			owe(cur)
		}
		switch r.IntN(10) {
		case 0:
			t.State = workflow.TaskHeld
		case 1:
			t.State = workflow.TaskPassed
		}
		if line[t.At-1].Phase == workflow.Reviewing {
			s.Rows = append(s.Rows, workflow.Row{Task: id, Place: t.At, Role: workflow.Reviewer, Claim: cur.Claim,
				Decision: workflow.ReviewDecision{
					State: []string{"", workflow.DecisionApproved, workflow.DecisionChangesRequested}[r.IntN(3)],
					Head:  "h2"}})
		}
		if step := line[t.At-1]; step.Phase == workflow.Implementing && r.IntN(2) == 0 {
			s.Rows = append(s.Rows, workflow.Row{Task: id, Place: t.At, Role: step.Role, Claim: step.Claim, Commit: "h3",
				Summary: "implemented", Record: "rec-impl-" + id, Version: 1, Report: `{"head":"h3"}`, Session: "s-impl"})
		}
		s.Tasks = append(s.Tasks, t)
	}
	slices.SortFunc(s.Runs, func(x, y workflow.Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role),
			cmp.Compare(x.Entry, y.Entry))
	})
	slices.SortFunc(s.Owed, func(x, y workflow.Owed) int { return cmp.Compare(x.Effect, y.Effect) })
	s.LastEffect = last + core.EffectID(r.IntN(3))
	if r.IntN(12) == 0 {
		s.LastEffect = math.MaxInt64 - core.EffectID(r.IntN(3))
	}
	return s
}

func wfOnMain(s daemon.WorkflowState, p *rand.Rand) daemon.WorkflowState {
	gate := wfMergeIssue()
	if p.IntN(2) == 0 {
		gate.Tasks[0].State = workflow.TaskPassed
	}
	s.Issues = append([]workflow.State{gate}, s.Issues...)
	for i := range s.Issues {
		is := &s.Issues[i]
		is.Tasks = slices.Clone(is.Tasks)
		for j := range is.Tasks {
			t := &is.Tasks[j]
			if p.IntN(3) != 0 {
				t.PullState = []string{workflow.PullRequestOpen, workflow.PullRequestMerged, workflow.PullRequestClosed}[p.IntN(3)]
				t.PullHead = []string{is.PullRequest.Head, "h1", "h2"}[p.IntN(3)]
				t.PullMergedIntoIssueBase = t.PullState == workflow.PullRequestMerged && p.IntN(3) == 0
			}
			if t.PullState != "" {
				t.PullRepo, t.PullNumber = []string{"acme/widgets", "o/r"}[p.IntN(2)], []int64{7, 42}[p.IntN(2)]
			}
			t.PassedHeadOnMain = p.IntN(4) == 0
		}
	}
	return s
}

func wfMergeIssue() workflow.State {
	const key = "LEG-6"
	claim := func(role string) string { return key + "/" + role }
	impl := func(c string) workflow.LineStep {
		return workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: c, Implements: true,
			Type: workflow.TypeImplementation}
	}
	return workflow.State{Issue: key, Tree: "LEG-1", Generation: 3, Owner: wfOwners[0], Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h1", Repo: "o/r", Number: 31, Task: "x"},
		Tasks: []workflow.Task{
			{ID: "x", Line: []workflow.LineStep{impl(claim("impl-x"))}, At: 1, State: workflow.TaskRunning, PassedHead: "h1",
				JoinedHead: "h1", JoinedInputs: []workflow.Input{{Key: "head:x", Head: "h1"}}, ReadComparedKnown: true,
				PullState: workflow.PullRequestOpen, PullHead: "h1", PullRepo: "o/r", PullNumber: 31},
			{ID: "m", Line: []workflow.LineStep{impl(claim("impl-m")), {Phase: workflow.Merging, Role: workflow.Merger, Claim: claim("merger")}},
				At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation, Needs: []string{"x"}, PassedHead: "h2",
				JoinedHead: "h2", JoinedInputs: []workflow.Input{{Key: "head:m", Head: "h2"}, {Key: "x", Head: "h1"}}, JoinAttempt: 1,
				ReadCompared: []workflow.Input{{Key: "x", Head: "h1"}}, ReadComparedKnown: true,
				PullState: workflow.PullRequestOpen, PullHead: "h2", PullRepo: "o/r", PullNumber: 32},
		},
		Runs: []workflow.Run{{Task: "m", Place: 1, Role: workflow.Implementer, Claim: claim("impl-m"), Entry: 1, Given: true},
			{Task: "x", Place: 1, Role: workflow.Implementer, Claim: claim("impl-x"), Entry: 1, Given: true}},
		Rows: []workflow.Row{{Task: "m", Place: 1, Role: workflow.Implementer, Claim: claim("impl-m"), Commit: "h2", Completed: 90,
			Record: "rec-m", Version: 1}},
	}
}

func (g *wfGen) key() string {
	g.keys++
	return "k-" + strconv.Itoa(g.keys)
}

func (g *wfGen) event() daemon.WorkflowEvent {
	r := g.r
	g.at += core.Time(1 + r.Int64N(2_000))
	is := g.s.Issues[r.IntN(len(g.s.Issues))]
	switch k := r.IntN(100); {
	case k < 34:
		return daemon.WorkflowCoreEvent(is.Issue, workflow.NewReport(g.at, g.report(is)))
	case k < 40:
		return daemon.WorkflowCoreEvent(is.Issue, g.pullRequest(is))
	case k < 52:
		effect := is.LastEffect + 1
		if len(is.Owed) > 0 && r.IntN(4) != 0 {
			effect = is.Owed[r.IntN(len(is.Owed))].Effect
		}
		return daemon.WorkflowCoreEvent(is.Issue, workflow.NewDelivered(g.at, effect))
	case k < 72:
		return g.point()
	case k < 77:
		id, _ := g.ref()
		return daemon.WorkflowTableEvent(daemon.TableEvent{Kind: "notice_carried", At: g.at, Ref: id})
	case k < 80:
		if r.IntN(3) == 0 {
			g.at += core.Time(r.Int64N(10_000_000))
		}
		return daemon.WorkflowTableEvent(daemon.TableEvent{Kind: "restart", At: g.at})
	case k < 85:
		id, _ := g.ref()
		return daemon.WorkflowCoreEvent(is.Issue, workflow.NewWorkPoint(g.at, id.Kind, id.Subject, id.Episode))
	case k < 90:
		return daemon.WorkflowTableEvent(g.unsent())
	case k < 92:
		return daemon.WorkflowEvent{Part: "a part no rule names", Issue: is.Issue, Workflow: workflow.NewDelivered(g.at, is.LastEffect+1)}
	case k < 94:
		return daemon.WorkflowCoreEvent("LEG-404", workflow.NewReport(g.at, g.report(is)))
	}
	return daemon.WorkflowCoreEvent(is.Issue, workflow.NewReport(g.at, g.report(is)))
}

func (g *wfGen) pullRequest(is workflow.State) workflow.Event {
	r := g.r
	task := is.Tasks[r.IntN(len(is.Tasks))].ID
	pr := is.PullRequest
	pr.Head = wfHeads[r.IntN(len(wfHeads))]
	for _, row := range is.Rows {
		if row.Role == workflow.Implementer && row.Commit != "" && r.IntN(4) != 0 {
			task, pr.Head = row.Task, row.Commit
			break
		}
	}
	pr.State = []string{workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestOpen,
		workflow.PullRequestMerged, workflow.PullRequestClosed}[r.IntN(5)]
	pr.MergedIntoIssueBase = pr.State == workflow.PullRequestMerged && r.IntN(3) == 0
	if r.IntN(5) == 0 {
		pr.Number++
	}
	return workflow.NewPullRequest(g.at, workflow.PullRequestEvent{Task: task, PullRequest: pr, Tells: r.IntN(2) == 0})
}

func (g *wfGen) ref() (daemon.ID, *daemon.Entry) {
	t := g.s.Table
	if len(t.Entries) == 0 || g.r.IntN(6) == 0 {
		return daemon.ID{Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/implementer/1", Episode: g.r.Int64N(4)}, nil
	}
	e := t.Entries[g.r.IntN(len(t.Entries))]
	return e.ID, &e
}

func (g *wfGen) point() daemon.WorkflowEvent {
	id, e := g.ref()
	p := []daemon.Point{daemon.PointWork, daemon.PointWork, daemon.PointWork, daemon.PointAlert,
		daemon.PointOutage, "a point no entry has", "controller"}[g.r.IntN(7)]
	if e != nil {
		if when := pointTime(g.r, *e, p); when > g.at && when-g.at < 100_000_000 {
			g.at = when
		}
	}
	return daemon.WorkflowTableEvent(daemon.PointEvent(g.at, id, p))
}

func (g *wfGen) unsent() daemon.TableEvent {
	id, _ := g.ref()
	switch g.r.IntN(4) {
	case 0:
		return daemon.OpenEvent(g.at, core.Open{Kind: id.Kind, Subject: id.Subject + "/x", Episode: id.Episode + 1,
			Owner: wfOwners[0], WorkLimit: core.DeliverBound})
	case 1:
		return daemon.CloseEvent(g.at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Outcome: core.Delivered})
	case 2:
		return daemon.MootEvent(g.at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			By: core.Backlog})
	}
	return daemon.OwnerCheckEvent(g.at, id)
}

func (g *wfGen) report(is workflow.State) workflow.Report {
	r := g.r
	t := is.Tasks[r.IntN(len(is.Tasks))]
	n := int64(len(t.Line))
	place := t.At
	if place < 1 || place > n || r.IntN(6) == 0 {
		place = 1 + r.Int64N(n)
	}
	step := t.Line[place-1]
	rep := workflow.Report{Key: g.key(), Claim: step.Claim, Role: step.Role, Task: t.ID, Generation: is.Generation,
		Serving: is.Generation, Summary: "done", Commit: is.PullRequest.Head}
	for _, u := range is.Runs {
		if u.Task == t.ID && u.Place == place && u.Role == step.Role && u.Entry >= rep.Entry {
			rep.Claim, rep.Entry = u.Claim, u.Entry
		}
	}
	if rep.Commit == "" || r.IntN(6) == 0 {
		rep.Commit = wfHeads[r.IntN(len(wfHeads))]
	}
	switch step.Phase {
	case workflow.Testing, workflow.StepPhase:
		rep.Verdict = workflow.VerdictPass
		if r.IntN(5) < 2 {
			rep.Verdict = workflow.VerdictFail
			if place > 1 && r.IntN(3) == 0 {
				rep.ReturnTo = 1 + r.Int64N(place-1)
			}
		}
	case workflow.Retro:
		if r.IntN(2) == 0 {
			rep.Rating, rep.Reason = 1+r.Int64N(5), "fit"
		}
	}
	if wfWriter(step.Phase) == step.Role {
		rep.Body = wfBodies[r.IntN(len(wfBodies))]
		rep.Record, rep.Version, rep.Session = "rec-"+rep.Key, 1, "s-"+step.Role
	}
	if r.IntN(5) == 0 {
		switch r.IntN(6) {
		case 0:
			rep.Serving++
		case 1:
			rep.Claim += "-2"
		case 2:
			rep.Entry++
		case 3:
			rep.Entry = max(rep.Entry-1, 0)
		case 4:
			rep.Role, rep.Claim = workflow.Architect, is.Owner
		default:
			rep.FailedTasks = []string{"b"}
		}
	}
	return rep
}

func wfFaultRun() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) {
	l := daemon.DefaultLimits()
	start := wfOpened(l, wfAt(1, wfLine()))
	tester := daemon.ID{Kind: workflow.ObligationStep, Subject: wfSubject(wfIssue, "a", 2, workflow.Tester, 1),
		Episode: 4}
	return l, start, []daemon.WorkflowEvent{
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5_000, wfReport(workflow.Implementer, "", `{"head":"h2"}`))),
		daemon.WorkflowTableEvent(daemon.PointEvent(5_000+l.WorkDeliver, tester, daemon.PointWork)),
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewDelivered(5_000+l.WorkDeliver+1, 4)),
	}
}

func wfRunAgainRun() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) {
	l := daemon.DefaultLimits()
	issue := wfAt(2, []workflow.LineStep{{Phase: workflow.StepPhase, Role: "builder", Claim: wfClaim("builder")},
		{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")}})
	issue.Runs = append([]workflow.Run{{Task: "a", Place: 1, Role: "builder", Claim: wfClaim("builder"), Entry: 1,
		Given: true}}, issue.Runs...)
	issue.Owed = append([]workflow.Owed{{Effect: 1, Claim: wfClaim("builder"), Task: "a", Place: 1, Role: "builder",
		Entry: 1}}, issue.Owed...)
	return l, wfOpened(l, issue), []daemon.WorkflowEvent{
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5_000, wfReport("auditor", workflow.VerdictFail, ""))),
	}
}
