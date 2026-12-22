package daemon_test

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// The fixed seeds of the routed step's comparison: the ci depth compares the same events on every
// run, and FuzzWorkflowStepAgreesWithLean starts from them.
const (
	wfSeedBase  uint64 = 6532
	wfSeedCount        = 48
)

type wfStepFunc func(daemon.Limits, daemon.WorkflowState, daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect)

// wfDisagreement is the first event after which Go and the copy answer differently, and the first
// field of the next state, or else of an effect, where they do.
type wfDisagreement struct {
	event     int
	part      daemon.Part
	kind      string
	field     string
	goValue   string
	leanValue string
}

func (d *wfDisagreement) String() string {
	return fmt.Sprintf("events[%d] (%s %s): %s is %s in Go and %s in the copy", d.event, d.part, d.kind, d.field,
		d.goValue, d.leanValue)
}

func wfEventKind(e daemon.WorkflowEvent) string {
	if e.Part == daemon.PartTable {
		return string(e.Table.Kind)
	}
	return string(e.Workflow.Kind)
}

// wfCompare applies evs from start to step and to lean under l, and answers the first event after
// which their encodings differ, or nil. answered, where not nil, is given each event both agree on with
// Go's answer. The whole comparison runs as one leanlink.Batch: a hand-off to the Lean thread per
// event made the fixed-seed tests wait on the scheduler for most of their time under load.
func wfCompare(lean leanlink.Module, step wfStepFunc, l daemon.Limits, start daemon.WorkflowState,
	evs []daemon.WorkflowEvent,
	answered func(before daemon.WorkflowState, e daemon.WorkflowEvent, after daemon.WorkflowState, effects []daemon.WorkflowEffect),
) (d *wfDisagreement, err error) {
	leanlink.Batch(lean.Name+" comparison", func() { d, err = wfCompareInPlace(lean, step, l, start, evs, answered) })
	return d, err
}

func wfCompareInPlace(lean leanlink.Module, step wfStepFunc, l daemon.Limits, start daemon.WorkflowState,
	evs []daemon.WorkflowEvent,
	answered func(before daemon.WorkflowState, e daemon.WorkflowEvent, after daemon.WorkflowState, effects []daemon.WorkflowEffect),
) (*wfDisagreement, error) {
	h, err := lean.Load(leancopy.EncodeWorkflowRun(l, start))
	if err != nil {
		return nil, err
	}
	defer h.Close()
	s := start
	for i, e := range evs {
		next, effects := step(l, s, e)
		got, err := h.Step(leancopy.EncodeWorkflowEvent(e))
		if err != nil {
			return nil, fmt.Errorf("events[%d] (%s %s): %w", i, e.Part, wfEventKind(e), err)
		}
		if want := leancopy.EncodeWorkflowStep(next, effects); !bytes.Equal(got, want) {
			d, err := stepDiffer(leancopy.DecodeWorkflowStep, "State", want, got)
			if err != nil {
				return nil, fmt.Errorf("events[%d] (%s %s): %w", i, e.Part, wfEventKind(e), err)
			}
			d.event, d.part, d.kind = i, e.Part, wfEventKind(e)
			return &d, nil
		}
		if answered != nil {
			answered(s, e, next, effects)
		}
		s = next
	}
	return nil, nil
}

// wfSeedsPerBatch is how many seeds the seed loop compares in one leanlink.Batch: enough that the
// hand-off to the Lean thread costs little beside the comparisons, few enough that another test's
// Lean call waits on one batch for a fraction of a second.
const wfSeedsPerBatch = 32

// stepDiffer decodes Go's answer and the copy's with decode and walks the two, the next state as state
// and then the effects, to the first field where they differ.
func stepDiffer[S, E any](decode func([]byte) (S, []E, error), state string, goBytes, leanBytes []byte) (wfDisagreement, error) {
	goState, goEffects, err := decode(goBytes)
	if err != nil {
		return wfDisagreement{}, fmt.Errorf("Go's encoding of its own answer does not decode: %w", err)
	}
	leanState, leanEffects, err := decode(leanBytes)
	if err != nil {
		return wfDisagreement{field: "the copy's encoding", goValue: "a step", leanValue: err.Error()}, nil
	}
	if d, ok := wfFirstDifference(state, reflect.ValueOf(goState), reflect.ValueOf(leanState)); ok {
		return d, nil
	}
	if d, ok := wfFirstDifference("effects", reflect.ValueOf(goEffects), reflect.ValueOf(leanEffects)); ok {
		return d, nil
	}
	return wfDisagreement{field: "the encoding", goValue: fmt.Sprintf("%x", goBytes), leanValue: fmt.Sprintf("%x", leanBytes)}, nil
}

// wfFirstDifference walks two decoded values field by field, so a list Go answers nil and the copy
// empty differs in no element, as their encodings do not.
func wfFirstDifference(path string, g, l reflect.Value) (wfDisagreement, bool) {
	switch g.Kind() {
	case reflect.Struct:
		for i := range g.NumField() {
			if d, ok := wfFirstDifference(path+"."+g.Type().Field(i).Name, g.Field(i), l.Field(i)); ok {
				return d, true
			}
		}
	case reflect.Slice:
		for i := range max(g.Len(), l.Len()) {
			at := fmt.Sprintf("%s[%d]", path, i)
			switch {
			case i >= l.Len():
				return wfDisagreement{field: at, goValue: fmt.Sprintf("%+v", g.Index(i)), leanValue: "absent"}, true
			case i >= g.Len():
				return wfDisagreement{field: at, goValue: "absent", leanValue: fmt.Sprintf("%+v", l.Index(i))}, true
			}
			if d, ok := wfFirstDifference(at, g.Index(i), l.Index(i)); ok {
				return d, true
			}
		}
	default:
		if !g.Equal(l) {
			return wfDisagreement{field: path, goValue: fmt.Sprintf("%#v", g), leanValue: fmt.Sprintf("%#v", l)}, true
		}
	}
	return wfDisagreement{}, false
}

// The generator of the routed step's sequences. Each draws limits, a start of up to three issues whose
// tasks stand at a place they reached, with the table holding the obligation of each task they owe,
// and events drawn against the state Go's step leaves: reports of the steps' workers (most of them
// taken, some broken in one field), deliveries, point events of the table's entries at and around
// their points, restarts of a core, and the events the route refuses or holds no part for, the words
// of a carried notice and of a table restart among them. On a stream of its own, so those draws stay
// as they were, it draws what the runner loads of a busy agent's held start and of the runs the
// record holds open (wfGen.agentWaits), and the core events of both: the engine's hand-off of a
// start its busy agent holds, the agent's word that it may be free, and the settles after a fact
// and before a start (wfGen.agentEvent). On a third stream it draws what the loader reads of work on
// main: each task's own pull request and passed head on main, and an issue whose one merge waits at
// its gate for a task whose work may be on main (wfOnMain).

var (
	wfIssueKeys = []string{"LEG-7", "LEG-8", "LEG-9"}
	wfOwners    = []string{"LEG-1/architect", "LEG-2/architect"}
	wfHeads     = []string{"h1", "h2"}
	wfBodies    = []string{`{"head":"h2"}`, `{"verdict":"pass"}`, `{"note":"é"}`}
)

// wfLineOf is one of the lines a task runs, its claims the issue's: the default steps; a first step
// that implements nothing, so its fail runs it again; one ending in the owner's acceptance; and two
// steps of the type step, the first implementing half the time, so that the second's fail either
// returns the work to the first or runs the second again, the first's task still owed.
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
	r *rand.Rand
	// a draws the held starts, the open runs and their events, so the draws of r stay as they were.
	a    *rand.Rand
	l    daemon.Limits
	s    daemon.WorkflowState
	at   core.Time
	keys int
}

// generateWorkflow draws seed's limits, start and events.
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

// wfAgentWaitSubject is the subject of the start obligation of w, a wait of issue for its agent.
func wfAgentWaitSubject(issue string, w workflow.AgentWaiter) string {
	return fmt.Sprintf("%s/%s/%d/%s/agent-wait", issue, w.Task, w.Place, w.Role)
}

// wfStartable is the step t's start would make, where the engine may find its agent busy: a running
// task of the plan, its step waiting for nothing, at a step place neither the owner's nor the merge.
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

// agentWaits draws, on the stream a, what the runner loads of each issue of s beside its tasks: now
// and then a busy agent's held start the core keeps, with its start obligation in the table, and the
// runs the record holds open, one for most tasks still owed. A held start is of a task that waits at
// its place for its agent, its task owed there withdrawn as the core's wait withdraws it; or one a
// plan change left, of a task gone from the plan or of a step whose claim changed while its task
// waits; or one of an earlier generation of the issue.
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

// heldStart adds to is one held start the core keeps, of a shape drawn on the stream a, and opens its
// start obligation in t at the time it began, as the core's await_agent and its open do.
func (g *wfGen) heldStart(t daemon.Table, is *workflow.State) daemon.Table {
	a := g.a
	episode := is.LastEffect + 1
	if episode <= 0 {
		return t
	}
	since := g.at - core.Time(a.Int64N(200_000))
	w := workflow.AgentWaiter{Generation: is.Generation, Since: since, Episode: episode}
	if shape := a.IntN(4); shape == 0 {
		// The plan no longer holds the task.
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
			// The plan moved the step to another claim while the task waited.
			claim += "-2"
		case 3:
			// A wait of an earlier run of the issue, which the runner keeps until it ends.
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

// agentEvent draws on the stream a, after one in four events, a core event of an issue's held starts
// and open runs: the engine's hand-off of the start of a task's step it found the agent busy for,
// now and then at a place the task does not stand at; the agent's word after a run ends or a task
// changes, now and then of an earlier generation; the settle after a fact; and the settle before a
// start of a task, most often at the place it stands at.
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
			// A task the runner loaded owed before the table held its obligation: its close is refused.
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

// issue draws one issue: each task stands at a place it climbed to, each place's role entered once on
// the way, the step it stands at owed most of the time, and now and then a task of an earlier place
// still owed, which the next entry of that place withdraws.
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
				// A run the runner started with its phase recorded: the report's phase is read from it.
				u.Phase = step.Phase
			}
			runs = append(runs, u)
		}
		s.Runs = append(s.Runs, runs...)
		cur := runs[len(runs)-1]
		// A first step that implements nothing gives a later fail no step before it to return to: the
		// fail then runs its own step again, which keeps the first place's task owed, so it is owed there
		// every time.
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
			// The implementer's completion at h3 was taken while the pull request stood at another head,
			// and held: a pull request event at h3 moves the task on.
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
		// The next ids pass the largest int64 and wrap, as Go's and the copy's Int64 do.
		s.LastEffect = math.MaxInt64 - core.EffectID(r.IntN(3))
	}
	return s
}

// wfOnMain draws, on p, what the loader reads of work on main: issue LEG-6 (wfMergeIssue), whose task x
// has passed or still runs, and for each task of every issue its own pull request and on-main facts.
// Two tasks in three get a pull request open, merged (into another issue's branch one time in three) or
// closed, at one of the heads; each task with a pull request names one of two repositories and numbers;
// and one task in four has its passed head on main by another route (PassedHeadOnMain).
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

// wfMergeIssue is issue LEG-6, which attests, as the step comparison's one merge
// (Faults/MergeTakenOffMain.lean): m, its one task that merges, needs x and waits at its merge's gate,
// and x runs at its implementation step; the state holds x's own pull request, as the loader gives it
// for x's event.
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

// pullRequest is a pull request event of a task of is: most often at the commit its implementer's
// held completion reports, so that it moves the task on, else at another head, open, merged or
// closed, of the issue's own or not (another number). The core derives whether it is the task's own
// from is.PullRequest, by Repo and Number (State.OwnsPullRequest).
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

// ref is an entry of the table, or now and then an identity it holds no entry of.
func (g *wfGen) ref() (daemon.ID, *daemon.Entry) {
	t := g.s.Table
	if len(t.Entries) == 0 || g.r.IntN(6) == 0 {
		return daemon.ID{Kind: workflow.ObligationStep, Subject: "LEG-7/a/1/implementer/1", Episode: g.r.Int64N(4)}, nil
	}
	e := t.Entries[g.r.IntN(len(t.Entries))]
	return e.ID, &e
}

// point is a point event of an entry near one of its points, most often its work point, moving runner
// time on to it.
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

// unsent is a table event of a kind the runner does not send: the route answers it with nothing.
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

// report is a report of a step of a task of is, most often the step the task stands at by its own
// worker at its own entry, so that it is taken; one in five is broken in one field.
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

// wfRules are what the fixed seeds must reach, as Go answers them: each way an effect of the core
// reaches the table, each way a point event goes, each event the route refuses or holds no part for,
// and the core's rules of work on main (wfOnMainReached). A rule no seed reaches is a route the copy is
// not compared on.
var wfRules = []string{
	"open step makes its entry",
	"close delivered ends its entry", "close advanced ends its entry", "close of no entry",
	"moot entry_superseded ends its entry",
	"table refuse_end", "table ask_point", "table owner_notice", "table issue_alert", "table outage_join",
	"table outage_end",
	"work point of a step obligation",
	"work point of another core's obligation", "work point of an issue not held",
	"work point whose owner is told", "a carried notice's word of a held entry, which the runner does not send",
	"a restart's word, which the runner does not send",
	"work point sent to a core", "table event the runner does not send",
	"event of an issue not held", "event of no part", "core effect passed",
	"pull request event whose open makes its entry",
	"a failure that names only work on main is refused", "a merged input stands", "the merged gate takes the merge",
}

// wfStandingOnMain says whether t passed and its work is on main, by its own pull request merged to
// main or its passed head on main (the core's standsOnMain short of done).
func wfStandingOnMain(t workflow.Task) bool {
	return t.State == workflow.TaskPassed &&
		(t.PullState == workflow.PullRequestMerged && !t.PullMergedIntoIssueBase || t.PassedHeadOnMain)
}

// wfOnMainReached marks the rules of work on main that a core event of one issue reaches, from the
// issue's state before and after it and the core's effects: a failure that names only work on main
// refused; an input whose work stands on main kept where one whose work does not would move, a taken
// failure naming it and leaving it as it was (revocable), or a task at its merge's gate moving on past
// it while it stands undone (inputDone); and the merge already made taken at the merge's gate.
func wfOnMainReached(seen map[string]bool, before workflow.State, e workflow.Event, after workflow.State,
	effects []workflow.Effect) {
	refused := ""
	for _, f := range effects {
		switch f.Kind {
		case workflow.EffectRefuse:
			refused = f.Refuse.Code
		case workflow.EffectTakeMerge:
			if i := slices.IndexFunc(before.Tasks, func(t workflow.Task) bool { return t.ID == f.Step.Task }); i >= 0 &&
				workflow.WaitsAtMergeGate(before.Tasks[i]) {
				seen["the merged gate takes the merge"] = true
			}
		}
	}
	if refused == "FAILED_INPUTS_ON_MAIN" {
		seen["a failure that names only work on main is refused"] = true
	}
	if len(after.Tasks) != len(before.Tasks) {
		return
	}
	for i, u := range before.Tasks {
		if !wfStandingOnMain(u) {
			continue
		}
		if v := after.Tasks[i]; e.Kind == workflow.EventReport && refused == "" && len(effects) > 0 &&
			slices.Contains(e.Report.FailedTasks, u.ID) && v.State == u.State && v.At == u.At && v.Pass == u.Pass {
			seen["a merged input stands"] = true
		}
		for j, t := range before.Tasks {
			if j != i && workflow.WaitsAtMergeGate(t) && after.Tasks[j].At > t.At {
				seen["a merged input stands"] = true
			}
		}
	}
}

func wfReached(seen map[string]bool) func(daemon.WorkflowState, daemon.WorkflowEvent, daemon.WorkflowState, []daemon.WorkflowEffect) {
	return func(before daemon.WorkflowState, e daemon.WorkflowEvent, after daemon.WorkflowState, effects []daemon.WorkflowEffect) {
		for _, f := range effects {
			switch f.Part {
			case daemon.PartTable:
				seen["table "+string(f.Table.Kind)] = true
				if f.Table.Kind == daemon.OwnerNotice {
					seen["work point whose owner is told"] = true
				}
			case daemon.PartWorkflow:
				seen["core effect passed"] = true
			}
		}
		_, beforeHeld := slices.BinarySearchFunc(before.Issues, e.Issue, func(s workflow.State, k string) int {
			return cmp.Compare(s.Issue, k)
		})
		switch e.Part {
		case daemon.PartWorkflow:
			if !beforeHeld {
				seen["event of an issue not held"] = true
				return
			}
			if e.Workflow.Kind == workflow.EventWorkPoint {
				seen["work point sent to a core"] = true
			}
			i, _ := slices.BinarySearchFunc(before.Issues, e.Issue, func(s workflow.State, k string) int {
				return cmp.Compare(s.Issue, k)
			})
			next, coreEffects := workflow.Step(before.Issues[i], e.Workflow)
			wfOnMainReached(seen, before.Issues[i], e.Workflow, next, coreEffects)
			for _, f := range coreEffects {
				var id daemon.ID
				var name string
				switch f.Kind {
				case workflow.EffectOpen:
					id, name = daemon.ID{Kind: f.Open.Kind, Subject: f.Open.Subject, Episode: f.Open.Episode}, "open "+f.Open.Kind
					if _, made := wfFind(after.Table, id); made {
						seen[name+" makes its entry"] = true
						if e.Workflow.Kind == workflow.EventPullRequest {
							seen["pull request event whose open makes its entry"] = true
						}
					}
					continue
				case workflow.EffectClose:
					id, name = daemon.ID{Kind: f.Close.Kind, Subject: f.Close.Subject, Episode: f.Close.Episode}, "close "+string(f.Close.Outcome)
				case workflow.EffectMoot:
					id, name = daemon.ID{Kind: f.Moot.Kind, Subject: f.Moot.Subject, Episode: f.Moot.Episode}, "moot "+string(f.Moot.By)
				default:
					continue
				}
				if _, held := wfFind(before.Table, id); held {
					seen[name+" ends its entry"] = true
				} else if f.Kind == workflow.EffectClose {
					seen["close of no entry"] = true
				}
			}
		case daemon.PartTable:
			switch e.Table.Kind {
			case daemon.TablePoint:
				entry, held := wfFind(before.Table, e.Table.Ref)
				if !held || e.Table.Point != daemon.PointWork || entry.WorkDue || e.Table.At < entry.WorkPoint {
					return
				}
				switch issue, _, _ := strings.Cut(e.Table.Ref.Subject, "/"); {
				case e.Table.Ref.Kind != workflow.ObligationStep && e.Table.Ref.Kind != "start":
					seen["work point of another core's obligation"] = true
				case !slices.ContainsFunc(before.Issues, func(s workflow.State) bool { return s.Issue == issue }):
					seen["work point of an issue not held"] = true
				default:
					seen["work point of a "+e.Table.Ref.Kind+" obligation"] = true
				}
			default:
				seen["table event the runner does not send"] = true
				if _, held := wfFind(before.Table, e.Table.Ref); held && e.Table.Kind == "notice_carried" {
					seen["a carried notice's word of a held entry, which the runner does not send"] = true
				}
				if e.Table.Kind == "restart" {
					seen["a restart's word, which the runner does not send"] = true
				}
			}
		default:
			seen["event of no part"] = true
		}
	}
}

type wfSeedPlan struct {
	base     uint64
	count    int
	duration time.Duration
	fixed    bool
	plant    bool
}

// wfSeeds is the fixed seeds, or the ones LEANCOPY_SEED, LEANCOPY_COUNT and LEANCOPY_DURATION name:
// cores.bzl's fixed-seed test sets a base and a count, and its fresh-seed run target a base from its
// run's clock and a time to run for (a count, where one is given, reproduces such a run). A run
// compares a count of seeds or runs for a time, so LEANCOPY_COUNT and LEANCOPY_DURATION together are
// an error, as is a duration of zero or less: zero would read as no duration, and a negative one
// would never end the run.
// LEANCOMPARE_PLANT=1 compares the first seed against wfPlantedStep, so a run that plants it must
// report that seed.
func wfSeeds() (wfSeedPlan, error) {
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	plan := wfSeedPlan{base: wfSeedBase, count: wfSeedCount, fixed: !plant, plant: plant}
	if v := os.Getenv("LEANCOPY_SEED"); v != "" {
		base, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return plan, fmt.Errorf("LEANCOPY_SEED: %w", err)
		}
		plan.base, plan.fixed = base, false
	}
	if v := os.Getenv("LEANCOPY_COUNT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return plan, fmt.Errorf("LEANCOPY_COUNT: %q is no count of seeds", v)
		}
		plan.count, plan.fixed = n, false
	}
	if v := os.Getenv("LEANCOPY_DURATION"); v != "" {
		if os.Getenv("LEANCOPY_COUNT") != "" {
			return plan, fmt.Errorf("LEANCOPY_COUNT and LEANCOPY_DURATION are both set: give a count of seeds or a time to run for")
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			return plan, fmt.Errorf("LEANCOPY_DURATION: %w", err)
		}
		if d <= 0 {
			return plan, fmt.Errorf("LEANCOPY_DURATION: %q is no time to run for", v)
		}
		plan.duration, plan.fixed = d, false
	}
	return plan, nil
}

// wfPlantedStep is daemon.StepWorkflow with one difference planted in its first answer: the first
// issue's generation one past the step's (or an issue the step never holds, where it holds none),
// which the copy never answers. It is the control of a run that sets LEANCOMPARE_PLANT=1: that run
// must report the seed it planted it at, or the comparison could not see a difference.
func wfPlantedStep() wfStepFunc {
	planted := false
	return func(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
		next, effects := daemon.StepWorkflow(l, s, e)
		if !planted {
			planted = true
			next.Issues = slices.Clone(next.Issues)
			if len(next.Issues) > 0 {
				next.Issues[0].Generation++
			} else {
				next.Issues = append(next.Issues, workflow.State{Issue: "planted"})
			}
		}
		return next, effects
	}
}

func wfRecordFailure(path string, seed uint64) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, seed)
	return cmp.Or(err, f.Close())
}

func wfRequireLean(tb testing.TB) {
	tb.Helper()
	if !leanlink.Available {
		tb.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
}

// The routed step (workflow.go) and its Lean copy (Cores/Daemon/Workflow.lean) agree on the whole
// next state and every effect after each event of the fixed cases and the fixed seeds, and together
// they reach every route of wfRules.
func TestWorkflowStepAgreesWithLean(t *testing.T) {
	t.Parallel()
	wfRequireLean(t)
	plan, err := wfSeeds()
	if err != nil {
		t.Fatal(err)
	}
	failures := os.Getenv("LEANCOPY_FAILURES")
	seen := map[string]bool{}
	witness := wfReached(seen)
	seeds, events := 0, 0
	agreed := func(before daemon.WorkflowState, e daemon.WorkflowEvent, after daemon.WorkflowState, effects []daemon.WorkflowEffect) {
		events++
		witness(before, e, after, effects)
	}
	for name, run := range map[string]func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent){
		"the planted faults' run": wfFaultRun, "a fail with no step before it runs again": wfRunAgainRun,
		"busy start work point": func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) { return wfStartPointRun(false) },
		"free start work point": func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) { return wfStartPointRun(true) },
	} {
		l, start, evs := run()
		d, err := wfCompare(leancopy.Workflow, daemon.StepWorkflow, l, start, evs, agreed)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d != nil {
			t.Fatalf("%s: %v", name, d)
		}
	}
	began := time.Now()
	stop := func() bool {
		return plan.duration > 0 && time.Since(began) >= plan.duration || plan.duration == 0 && seeds == plan.count
	}
	compareSeed := func(seed uint64) {
		step := wfStepFunc(daemon.StepWorkflow)
		if plan.plant && seeds == 0 {
			step = wfPlantedStep()
		}
		l, start, evs := generateWorkflow(seed)
		d, err := wfCompare(leancopy.Workflow, step, l, start, evs, agreed)
		if err == nil && d == nil {
			return
		}
		if d != nil {
			t.Errorf("seed %d: %v", seed, d)
		} else {
			t.Errorf("seed %d: %v", seed, err)
		}
		if err := wfRecordFailure(failures, seed); err != nil {
			t.Errorf("LEANCOPY_FAILURES: %v", err)
		}
	}
	for seed := plan.base; !stop(); {
		// wfSeedsPerBatch seeds share one hand-off to the Lean thread (leanlink.Batch).
		leanlink.Batch("workflow seed comparisons", func() {
			for i := 0; i < wfSeedsPerBatch && !stop(); i++ {
				compareSeed(seed)
				seed++
				seeds++
			}
		})
	}
	t.Logf("compared %d seeds from %d and the fixed cases: %d events agreed, in %s", seeds, plan.base, events,
		time.Since(began))
	// The line entry-test.sh reads the run's seed range from (cores.bzl's run targets and its
	// fixed-seed test).
	t.Logf("leancopy seeds: first=%d count=%d", plan.base, seeds)
	if !plan.fixed {
		return
	}
	var missed []string
	for _, rule := range wfRules {
		if !seen[rule] {
			missed = append(missed, rule)
		}
	}
	if len(missed) > 0 {
		t.Errorf("no fixed case or seed reaches these routes: %q", missed)
	}
}

// The fuzz run target's target (cores.bzl). For each seed it runs the table's comparison over
// sequence(seed, start) from each of the table's starts, then the routed step's comparison over
// generateWorkflow(seed); with LEANCOMPARE_PLANT=1 the first input of each process compares the
// routed step against wfPlantedStep.
func FuzzWorkflowStepAgreesWithLean(f *testing.F) {
	wfRequireLean(f)
	for i := range uint64(wfSeedCount) {
		f.Add(wfSeedBase + i)
	}
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	var planted atomic.Bool
	f.Fuzz(func(t *testing.T, seed uint64) {
		step := wfStepFunc(daemon.StepWorkflow)
		if plant && planted.CompareAndSwap(false, true) {
			step = wfPlantedStep()
		}
		for _, start := range starts {
			l, evs := sequence(seed, start)
			if i, diff := firstDifference(t, l, start, evs, daemon.StepTable); i >= 0 {
				t.Fatalf("seed %d from %+v: the Go table and its Lean copy differ first at %s", seed, start, diff)
			}
		}
		l, start, evs := generateWorkflow(seed)
		d, err := wfCompare(leancopy.Workflow, step, l, start, evs, nil)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if d != nil {
			t.Fatalf("seed %d: the routed step and its Lean copy differ first at %v", seed, d)
		}
	})
}

// wfFaultRun is the planted faults' events, under the default limits, from issue LEG-7 at its
// implementing step with the implementer's task owed and its obligation in the table: the
// implementer's report that moves task a on to testing (0), the tester's work point, at which its
// owner is told (1), and the delivery of the tester's task, which closes its obligation (2).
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

// wfRunAgainRun is an auditor's fail at the second of two steps neither of which implements, with
// the first step's task still owed and its obligation in the table: the fail has no step of the type
// implementation before it, so the auditor's step runs again, which supersedes only its own place's
// task, and the first step's obligation stays in the table.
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

// wfDeliveryKeepsEntry is a faulted Go step: a delivery's close does not reach the table.
func wfDeliveryKeepsEntry(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	next, effects := daemon.StepWorkflow(l, s, e)
	if e.Part == daemon.PartWorkflow && e.Workflow.Kind == workflow.EventDelivered {
		next.Table = s.Table
	}
	return next, effects
}

func wfNonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// wfEmptyForNil answers an empty list wherever Go answers nil: the encoding writes both alike, so the
// comparison must pass it.
func wfEmptyForNil(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	next, effects := daemon.StepWorkflow(l, s, e)
	next.Table.Entries, next.Table.Highest = wfNonNil(next.Table.Entries), wfNonNil(next.Table.Highest)
	next.Issues = wfNonNil(slices.Clone(next.Issues))
	for i := range next.Issues {
		is := &next.Issues[i]
		is.Tasks, is.Runs, is.Applied, is.Owed = wfNonNil(is.Tasks), wfNonNil(is.Runs), wfNonNil(is.Applied), wfNonNil(is.Owed)
		is.Rows = wfNonNil(slices.Clone(is.Rows))
		for j := range is.Rows {
			is.Rows[j].FailedTasks = wfNonNil(is.Rows[j].FailedTasks)
		}
	}
	return next, wfNonNil(effects)
}

// wfRevokeIgnoresOnMain is the routed step with a revoke that reads no onMain: at a failing report of an
// issue it answers as if the work of the reporter and of each task the failure names were off main, and
// its answer keeps those tasks' on-main facts as they were.
func wfRevokeIgnoresOnMain(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	rep := e.Workflow.Report
	i := slices.IndexFunc(s.Issues, func(is workflow.State) bool { return is.Issue == e.Issue })
	if e.Part != daemon.PartWorkflow || e.Workflow.Kind != workflow.EventReport || i < 0 ||
		rep.Verdict != workflow.VerdictFail && len(rep.FailedTasks) == 0 && rep.Role != workflow.Reviewer {
		return daemon.StepWorkflow(l, s, e)
	}
	kept := map[string]workflow.Task{}
	issues := slices.Clone(s.Issues)
	issues[i].Tasks = slices.Clone(issues[i].Tasks)
	for j, t := range issues[i].Tasks {
		onMain := t.PullState == workflow.PullRequestMerged && !t.PullMergedIntoIssueBase || t.PassedHeadOnMain
		if !onMain || t.ID != rep.Task && !slices.Contains(rep.FailedTasks, t.ID) {
			continue
		}
		kept[t.ID] = t
		if t.PullState == workflow.PullRequestMerged {
			issues[i].Tasks[j].PullState = workflow.PullRequestOpen
		}
		issues[i].Tasks[j].PassedHeadOnMain = false
	}
	if len(kept) == 0 {
		return daemon.StepWorkflow(l, s, e)
	}
	s.Issues = issues
	next, effects := daemon.StepWorkflow(l, s, e)
	next.Issues = slices.Clone(next.Issues)
	for k := range next.Issues {
		if next.Issues[k].Issue != e.Issue {
			continue
		}
		next.Issues[k].Tasks = slices.Clone(next.Issues[k].Tasks)
		for j, t := range next.Issues[k].Tasks {
			if was, ok := kept[t.ID]; ok {
				next.Issues[k].Tasks[j].PullState = was.PullState
				next.Issues[k].Tasks[j].PassedHeadOnMain = was.PassedHeadOnMain && t.PassedHead == was.PassedHead
			}
		}
	}
	return next, effects
}

// wfFaultAt is the first event of a run at which step answers otherwise than the routed step, each from
// the state the routed step left and compared by their encodings, or -1; sent says whether step's answer
// there sends back a task the routed step keeps: at an earlier place or a higher pass.
func wfFaultAt(step wfStepFunc, l daemon.Limits, start daemon.WorkflowState, evs []daemon.WorkflowEvent) (at int, sent bool) {
	s := start
	for i, e := range evs {
		next, effects := daemon.StepWorkflow(l, s, e)
		faulted, faultedEffects := step(l, s, e)
		if bytes.Equal(leancopy.EncodeWorkflowStep(next, effects), leancopy.EncodeWorkflowStep(faulted, faultedEffects)) {
			s = next
			continue
		}
		for k := range min(len(next.Issues), len(faulted.Issues)) {
			for j := range min(len(next.Issues[k].Tasks), len(faulted.Issues[k].Tasks)) {
				if u, v := next.Issues[k].Tasks[j], faulted.Issues[k].Tasks[j]; v.At < u.At || v.Pass > u.Pass {
					return i, true
				}
			}
		}
		return i, false
	}
	return -1, false
}

func TestWorkflowStepAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	wfRequireLean(t)
	l, start, evs := wfFaultRun()
	for _, c := range []struct {
		name  string
		lean  leanlink.Module
		step  wfStepFunc
		event int
		field string
	}{
		{"lean_no_owner_check", leancopy.FaultNoOwnerCheck, daemon.StepWorkflow, 1, "State.Table.Entries[0].OwnerTold"},
		{"go_delivery_keeps_entry", leancopy.Workflow, wfDeliveryKeepsEntry, 2, "State.Table.Entries[0]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, err := wfCompare(c.lean, c.step, l, start, evs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil {
				t.Fatalf("the comparison passed the planted fault; want it to fail at events[%d] on %s", c.event, c.field)
			}
			if d.event != c.event || d.field != c.field {
				t.Fatalf("the comparison failed at %v; want events[%d] on %s", d, c.event, c.field)
			}
			t.Logf("the comparison failed as planted: %v", d)
		})
	}
	t.Run("start work point faults", func(t *testing.T) {
		l, start, evs := wfStartPointRun(true)
		if d, err := wfCompare(leancopy.Workflow, daemon.StepWorkflow, l, start, evs, nil); err != nil || d != nil {
			t.Fatalf("unchanged route: %v %v", d, err)
		}
		for _, tc := range []struct {
			name string
			step wfStepFunc
		}{
			{"owner before core", wfStartOwnerFirst},
			{"close without owe", wfStartDropOwe},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d, err := wfCompare(leancopy.Workflow, tc.step, l, start, evs, nil)
				if err != nil || d == nil || d.event != len(evs)-1 {
					t.Fatalf("the comparison of %s answered %v, %v; want a disagreement at the start's work point, events[%d]", tc.name, d, err, len(evs)-1)
				}
			})
		}
	})
	t.Run("go_no_behaviour", func(t *testing.T) {
		t.Parallel()
		if d, err := wfCompare(leancopy.Workflow, wfEmptyForNil, l, start, evs, nil); err != nil || d != nil {
			t.Fatalf("the planted faults' run: an empty list for nil failed the comparison: %v %v", d, err)
		}
		for i := range uint64(wfSeedCount) {
			l, start, evs := generateWorkflow(wfSeedBase + i)
			d, err := wfCompare(leancopy.Workflow, wfEmptyForNil, l, start, evs, nil)
			if err != nil {
				t.Fatalf("seed %d: %v", wfSeedBase+i, err)
			}
			if d != nil {
				t.Errorf("seed %d: an empty list for nil failed the comparison: %v", wfSeedBase+i, d)
			}
		}
	})
	// A revoke that reads no onMain sends merged work back. A fixed seed must meet it: the comparison with
	// the routed step agrees on the seed, and the comparison with the fault fails at the first event at
	// which the fault answers otherwise, an event at which it sends back work the routed step keeps.
	t.Run("go_revoke_ignores_on_main", func(t *testing.T) {
		t.Parallel()
		for i := range uint64(wfSeedCount) {
			seed := wfSeedBase + i
			l, start, evs := generateWorkflow(seed)
			at, sent := wfFaultAt(wfRevokeIgnoresOnMain, l, start, evs)
			if !sent {
				continue
			}
			if d, err := wfCompare(leancopy.Workflow, daemon.StepWorkflow, l, start, evs, nil); err != nil || d != nil {
				continue
			}
			d, err := wfCompare(leancopy.Workflow, wfRevokeIgnoresOnMain, l, start, evs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil || d.event != at {
				t.Fatalf("seed %d: the fault answers otherwise at events[%d], and the comparison answered %v", seed, at, d)
			}
			t.Logf("the comparison failed as planted: seed %d: %v", seed, d)
			return
		}
		t.Fatal("no fixed seed meets the planted revoke that ignores onMain")
	})
}

// The round obligation's runs of TestWorkflowRoundObligation (workflow_round_test.go at c2101c3a), compared with the
// copy event by event: since c2101c3a the core opens, closes and moots the round, and the route gives the table each
// in the order the core emitted them, so at the reviewer's next report the next round's Open reaches the table before
// the prior episode's answered Close ("the next round opens before the prior outage ends"). Its control: the Go route
// that drops the core's round Close (wfRoundDropped) differs from the copy at that report.
func TestWorkflowRoundAgreesWithLean(t *testing.T) {
	t.Parallel()
	wfRequireLean(t)
	l := daemon.DefaultLimits()
	start := daemon.WorkflowState{Issues: []workflow.State{wfRoundIssue()}}
	s, ref, err := wfRoundOpened(l, daemon.StepWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := wfFind(s.Table, ref)
	point := func(at core.Time, p daemon.Point) daemon.WorkflowEvent {
		return daemon.WorkflowTableEvent(daemon.PointEvent(at, ref, p))
	}
	completed := wfReviewed(200, "reviewer-1")
	answered := []daemon.WorkflowEvent{completed, wfReviewed(300, "reviewer-2"), point(entry.WorkPoint, daemon.PointWork)}
	for _, c := range []struct {
		name string
		evs  []daemon.WorkflowEvent
	}{
		{"the reviewer gone", []daemon.WorkflowEvent{completed, point(entry.WorkPoint, daemon.PointWork),
			point(entry.AlertPoint, daemon.PointAlert), point(entry.OutagePoint, daemon.PointOutage)}},
		{"the reviewer's next report", answered},
		{"the next round opens before the prior outage ends", []daemon.WorkflowEvent{completed,
			point(entry.OutagePoint, daemon.PointOutage), wfReviewed(entry.OutagePoint+1, "reviewer-2")}},
		{"an approval at the head", []daemon.WorkflowEvent{completed, wfApproved(300), point(entry.WorkPoint, daemon.PointWork)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, err := wfCompare(leancopy.Workflow, daemon.StepWorkflow, l, start, c.evs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil {
				t.Fatalf("the routed step and the copy differ: %v", d)
			}
		})
	}
	t.Run("a dropped round close differs at the next report", func(t *testing.T) {
		t.Parallel()
		d, err := wfCompare(leancopy.Workflow, wfRoundDropped(workflow.EffectClose), l, start, answered, nil)
		if err != nil {
			t.Fatal(err)
		}
		if d == nil || d.event != 1 {
			t.Fatalf("the comparison answered %v; want a disagreement at the reviewer's next report, events[1]", d)
		}
	})
}

// Each value of the routed step's types that the fixed seeds reach crosses to the copy and back marked
// as Cores/Codec.lean marks it, so the Go encoding and the copy's agree field by field.
func TestWorkflowCodecRoundTrip(t *testing.T) {
	t.Parallel()
	wfRequireLean(t)
	var (
		states  []daemon.WorkflowState
		events  []daemon.WorkflowEvent
		effects []daemon.WorkflowEffect
		runs    []leancopy.WorkflowRun
	)
	for i := range uint64(4) {
		l, s, evs := generateWorkflow(wfSeedBase + i)
		runs = append(runs, leancopy.WorkflowRun{Limits: l, State: s})
		for j, e := range evs {
			next, effs := daemon.StepWorkflow(l, s, e)
			events, effects = append(events, e), append(effects, effs...)
			if j%40 == 0 {
				states = append(states, next)
			}
			s = next
		}
	}
	for _, err := range []error{
		leancodec.RoundTrip(leancopy.Workflow, leancopy.KindWorkflowState, states, leancopy.PutWorkflowState,
			leancopy.GetWorkflowState, leancopy.MarkWorkflowState),
		leancodec.RoundTrip(leancopy.Workflow, leancopy.KindWorkflowEvent, events, leancopy.PutWorkflowEvent,
			leancopy.GetWorkflowEvent, leancopy.MarkWorkflowEvent),
		leancodec.RoundTrip(leancopy.Workflow, leancopy.KindWorkflowEffect, effects, leancopy.PutWorkflowEffect,
			leancopy.GetWorkflowEffect, leancopy.MarkWorkflowEffect),
		leancodec.RoundTrip(leancopy.Workflow, leancopy.KindWorkflowRun, runs, leancopy.PutWorkflowRun,
			leancopy.GetWorkflowRun, leancopy.MarkWorkflowRun),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}
