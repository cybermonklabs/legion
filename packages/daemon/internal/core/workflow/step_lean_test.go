package workflow_test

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
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// The fixed seeds, which testdata/fuzz/FuzzStepAgreesWithLean holds too: the ci depth compares the
// same events on every run.
const (
	stepSeedBase  uint64 = 6532
	stepSeedCount        = 128
)

func requireLean(tb testing.TB) {
	tb.Helper()
	if !leanlink.Available {
		tb.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
}

type goStep func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect)

// disagreement is the first event after which Go and the copy answer differently, and the first field
// of the next state, or else of an effect, where they do.
type disagreement struct {
	event     int
	kind      workflow.EventKind
	field     string
	goValue   string
	leanValue string
}

func (d *disagreement) String() string {
	return fmt.Sprintf("events[%d] (%s): %s is %s in Go and %s in the copy", d.event, d.kind, d.field, d.goValue,
		d.leanValue)
}

// compareWithLean applies events from start to step and to lean, and answers the first event after
// which their encodings differ, or nil. answered, where not nil, is given each event both agree on with
// Go's answer.
func compareWithLean(lean leanlink.Module, step goStep, start workflow.State, events []workflow.Event,
	answered func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect)) (*disagreement, error) {
	h, err := lean.Load(leancopy.EncodeState(start))
	if err != nil {
		return nil, err
	}
	defer h.Close()
	s := start
	for i, e := range events {
		next, effects := step(s, e)
		got, err := h.Step(leancopy.EncodeEvent(e))
		if err != nil {
			return nil, fmt.Errorf("events[%d] (%s): %w", i, e.Kind, err)
		}
		if want := leancopy.EncodeStep(next, effects); !bytes.Equal(got, want) {
			d, err := differ(want, got)
			if err != nil {
				return nil, fmt.Errorf("events[%d] (%s): %w", i, e.Kind, err)
			}
			d.event, d.kind = i, e.Kind
			return &d, nil
		}
		if answered != nil {
			answered(s, e, next, effects)
		}
		s = next
	}
	return nil, nil
}

func differ(goBytes, leanBytes []byte) (disagreement, error) {
	goState, goEffects, err := leancopy.DecodeStep(goBytes)
	if err != nil {
		return disagreement{}, fmt.Errorf("Go's encoding of its own answer does not decode: %w", err)
	}
	leanState, leanEffects, err := leancopy.DecodeStep(leanBytes)
	if err != nil {
		return disagreement{field: "the copy's encoding", goValue: "a step", leanValue: err.Error()}, nil
	}
	if d, ok := firstDifference("State", reflect.ValueOf(goState), reflect.ValueOf(leanState)); ok {
		return d, nil
	}
	if d, ok := firstDifference("effects", reflect.ValueOf(goEffects), reflect.ValueOf(leanEffects)); ok {
		return d, nil
	}
	return disagreement{field: "the encoding", goValue: fmt.Sprintf("%x", goBytes), leanValue: fmt.Sprintf("%x", leanBytes)}, nil
}

// firstDifference walks two decoded values field by field, so a list Go answers nil and the copy
// empty differs in no element, as their encodings do not.
func firstDifference(path string, g, l reflect.Value) (disagreement, bool) {
	switch g.Kind() {
	case reflect.Struct:
		for i := range g.NumField() {
			if d, ok := firstDifference(path+"."+g.Type().Field(i).Name, g.Field(i), l.Field(i)); ok {
				return d, true
			}
		}
	case reflect.Slice:
		for i := range max(g.Len(), l.Len()) {
			at := fmt.Sprintf("%s[%d]", path, i)
			switch {
			case i >= l.Len():
				return disagreement{field: at, goValue: fmt.Sprintf("%+v", g.Index(i)), leanValue: "absent"}, true
			case i >= g.Len():
				return disagreement{field: at, goValue: "absent", leanValue: fmt.Sprintf("%+v", l.Index(i))}, true
			}
			if d, ok := firstDifference(at, g.Index(i), l.Index(i)); ok {
				return d, true
			}
		}
	default:
		if !g.Equal(l) {
			return disagreement{field: path, goValue: fmt.Sprintf("%#v", g), leanValue: fmt.Sprintf("%#v", l)}, true
		}
	}
	return disagreement{}, false
}

const (
	genIssue   = "LEG-7"
	genTree    = "LEG-1"
	genOwner   = "LEG-1/architect"
	genAuditor = "auditor"
	genBuilder = "builder"
)

var (
	genHeads     = []string{"h1", "h2", "h3"}
	genBodies    = []string{`{"head":"h2"}`, `{"verdict":"pass"}`, `{"note":"é"}`, `{"note":"日本"}`}
	genSummaries = []string{"done", "tests pass", "réviewed", ""}
)

func genClaim(role string) string { return genIssue + "/" + role }

func genDefaultLine() []workflow.LineStep {
	return []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: genClaim(workflow.Planner)},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
	}
}

// genSteps are the steps another line draws from: a role may work two of its steps, and a step
// typed step may implement.
var genSteps = []workflow.LineStep{
	{Phase: workflow.Planning, Role: workflow.Planner},
	{Phase: workflow.Implementing, Role: workflow.Implementer, Implements: true},
	{Phase: workflow.Testing, Role: workflow.Tester},
	{Phase: workflow.Reviewing, Role: workflow.Reviewer},
	{Phase: workflow.StepPhase, Role: genAuditor},
	{Phase: workflow.StepPhase, Role: genBuilder, Implements: true},
	{Phase: workflow.StepPhase, Role: workflow.Tester},
}

// genWriter is the role that writes the handoff record phase p ends with, as internal/phase holds it:
// the generator sends a report body where the phase takes one, so that most reports are taken.
func genWriter(p workflow.Phase) string {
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

func genIsStep(l workflow.LineStep) bool {
	return l.Phase != workflow.Retro && l.Phase != workflow.Merging
}

func genLatest(runs []workflow.Run, task string, place int64, role string) (int, bool) {
	at, found := 0, false
	for i, u := range runs {
		if u.Task == task && u.Place == place && u.Role == role && (!found || u.Entry > runs[at].Entry) {
			at, found = i, true
		}
	}
	return at, found
}

type genRun struct {
	task  string
	place int64
	role  string
	entry int64
}

// stepGen draws one seed's start state and events. The start state is built by the moves a runner
// makes (entries raised, rows completed, places entered again), so it is one a runner can hold. Each
// event is drawn against the state Go's step leaves after the events before it, so most reports name
// a run the issue holds and reach the rules past the first refusals.
type stepGen struct {
	r     *rand.Rand
	s     workflow.State
	at    core.Time
	keys  int
	high  map[string]int64
	last  core.EffectID
	owing map[genRun]core.EffectID
}

// generateSteps draws seed's start state and events. The events end after a few once no running task
// is one a report moves on: past that point every report meets the same refusals.
func generateSteps(seed uint64) (workflow.State, []workflow.Event) {
	g := &stepGen{r: rand.New(rand.NewPCG(seed, 6532)), high: map[string]int64{}, owing: map[genRun]core.EffectID{}}
	start := g.start()
	var events []workflow.Event
	for most, idle := 24+g.r.IntN(41), 0; len(events) < most && idle < 8; {
		e := g.event()
		events = append(events, e)
		g.s, _ = workflow.Step(g.s, e)
		idle++
		if slices.ContainsFunc(g.s.Tasks, g.moves) {
			idle = 0
		}
	}
	return start, events
}

func (g *stepGen) key() string {
	g.keys++
	if g.r.IntN(8) == 0 {
		return fmt.Sprintf("ké-%d", g.keys)
	}
	return fmt.Sprintf("k-%d", g.keys)
}

func (g *stepGen) tick() core.Time {
	g.at += core.Time(1 + g.r.IntN(20))
	return g.at
}

func (g *stepGen) start() workflow.State {
	r := g.r
	g.s = workflow.State{Issue: genIssue, Tree: genTree, Generation: 1 + r.Int64N(3), Owner: genOwner,
		Lingers: r.IntN(10) == 0, Attests: r.IntN(2) == 0}
	if k := r.IntN(10); k >= 2 {
		states := []string{workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestOpen,
			workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestMerged, workflow.PullRequestMerged,
			workflow.PullRequestClosed}
		g.s.PullRequest = workflow.PullRequest{State: states[k-2], Head: genHeads[r.IntN(len(genHeads))]}
	}
	g.at = core.Time(1 + r.IntN(100))
	var tasks []workflow.Task
	if r.IntN(3) == 0 {
		tasks = []workflow.Task{{Line: genDefaultLine()}}
	} else {
		for _, id := range []string{"a", "b", "c", "d", "é"} {
			if len(tasks) == 0 || r.IntN(2) == 0 {
				tasks = append(tasks, workflow.Task{ID: id, Line: g.line()})
			}
		}
	}
	for i := range tasks {
		g.history(&tasks[i])
	}
	g.s.Tasks = tasks
	for _, t := range tasks {
		if t.State != workflow.TaskRunning || t.At < 1 || r.IntN(2) == 0 {
			continue
		}
		if i, ok := genLatest(g.s.Runs, t.ID, t.At, t.Line[t.At-1].Role); ok && g.s.Runs[i].Given {
			g.owe(g.s.Runs[i])
		}
	}
	slices.SortFunc(g.s.Owed, func(x, y workflow.Owed) int { return cmp.Compare(x.Effect, y.Effect) })
	for _, t := range tasks {
		if t.State == workflow.TaskVerifying && r.IntN(5) != 0 {
			g.s.MergerOwed = true
		}
	}
	slices.SortFunc(g.s.Runs, func(x, y workflow.Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role),
			cmp.Compare(x.Entry, y.Entry))
	})
	slices.SortFunc(g.s.Rows, func(x, y workflow.Row) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	})
	slices.SortFunc(g.s.Applied, func(x, y workflow.Applied) int { return cmp.Compare(x.Key, y.Key) })
	g.s.LastEffect = g.last + core.EffectID(r.IntN(3))
	if r.IntN(16) == 0 {
		// Ids minted past the largest int64 wrap, as Go's and the copy's Int64 do.
		g.s.LastEffect = math.MaxInt64 - core.EffectID(r.IntN(2))
	}
	return g.s
}

func (g *stepGen) line() []workflow.LineStep {
	r := g.r
	if r.IntN(3) == 0 {
		return genDefaultLine()
	}
	var line []workflow.LineStep
	for range 1 + r.IntN(4) {
		l := genSteps[r.IntN(len(genSteps))]
		l.Claim = genClaim(l.Role)
		line = append(line, l)
	}
	if r.IntN(3) == 0 {
		line = append(line, workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner})
	}
	if r.IntN(2) == 0 {
		role := []string{workflow.Implementer, workflow.Planner}[r.IntN(2)]
		line = append(line, workflow.LineStep{Phase: workflow.Retro, Role: role, Claim: genClaim(role)})
	}
	if r.IntN(2) == 0 {
		line = append(line, workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)})
	}
	return line
}

// history draws where task t stands and writes the runs and rows its way there left: a climb from its
// first place, and at times a move back from a later place, whose runs stay behind, to a step at or
// before the place it stands at, then the climb again.
func (g *stepGen) history(t *workflow.Task) {
	r := g.r
	n := int64(len(t.Line))
	var steps []int64
	for p := int64(1); p <= n; p++ {
		if genIsStep(t.Line[p-1]) && t.Line[p-1].Phase != workflow.Accepting {
			steps = append(steps, p)
		}
	}
	t.State = workflow.TaskRunning
	switch k := r.IntN(20); {
	case k < 1:
		t.At = 0
	case k < 3 && t.Line[n-1].Phase == workflow.Merging:
		t.At, t.State = n, workflow.TaskVerifying
	case k < 4:
		t.At, t.State = n, workflow.TaskDone
	case k < 5:
		t.At, t.State = steps[r.IntN(len(steps))], workflow.TaskPassed
	case k < 7:
		t.At, t.State = steps[r.IntN(len(steps))], workflow.TaskStopped
	default:
		t.At = 1 + r.Int64N(n)
	}
	cur := int64(0)
	climb := func(to int64) {
		for cur < to {
			if cur > 0 {
				g.complete(t, cur, false)
			}
			cur++
			g.enter(t, cur, false)
		}
	}
	var targets []int64
	for _, p := range steps {
		if p <= t.At {
			targets = append(targets, p)
		}
	}
	if len(targets) > 0 && r.IntN(3) != 0 {
		target := targets[r.IntN(len(targets))]
		low := max(t.At, target+1)
		if r.IntN(3) != 0 {
			low = t.At + 1
		}
		if low <= n {
			peak := low
			if r.IntN(2) == 0 {
				peak += r.Int64N(n - low + 1)
			}
			climb(peak)
			if r.IntN(2) == 0 {
				g.complete(t, peak, true)
			} else if i, ok := genLatest(g.s.Runs, t.ID, peak, t.Line[peak-1].Role); ok && g.s.Runs[i].Given && peak > t.At {
				// Moved back with no report of the peak's run, whose task stays owed until its place is
				// entered again or the task stops.
				g.owe(g.s.Runs[i])
			}
			g.enter(t, target, true)
			cur = target
			t.Pass++
		}
	}
	climb(t.At)
	switch t.State {
	case workflow.TaskDone, workflow.TaskPassed:
		g.complete(t, t.At, false)
	case workflow.TaskStopped:
		if r.IntN(2) == 0 {
			t.StoppedReason = fmt.Sprintf("step %d (%s) failed and no earlier step of the type implementation can take the work",
				t.At, t.Line[t.At-1].Role)
			g.complete(t, t.At, true)
		} else {
			t.StoppedReason = fmt.Sprintf("task %s of %s was stopped by %s: the plan changed", t.ID, genIssue, genOwner)
		}
	case workflow.TaskRunning:
		if t.At < 1 {
			return
		}
		if t.Line[t.At-1].Phase == workflow.Reviewing {
			row := g.row(t.ID, t.At, t.Line[t.At-1].Role)
			row.Decision = []string{"", workflow.DecisionApproved, workflow.DecisionApproved, workflow.DecisionChangesRequested}[r.IntN(4)]
			if row.Decision != "" {
				row.DecisionHead = g.s.PullRequest.Head
				if r.IntN(3) == 0 {
					row.DecisionHead = genHeads[r.IntN(len(genHeads))]
				}
			}
			g.putRow(row)
		}
		if r.IntN(12) == 0 {
			i, _ := genLatest(g.s.Runs, t.ID, t.At, t.Line[t.At-1].Role)
			g.s.Runs[i].Given = false
		}
	}
}

func (g *stepGen) enter(t *workflow.Task, place int64, movedBack bool) {
	step := t.Line[place-1]
	if step.Phase == workflow.Accepting {
		accept := workflow.Run{Task: t.ID, Place: place, Role: step.Role, Claim: step.Claim}
		if i, ok := genLatest(g.s.Runs, t.ID, place, step.Role); ok {
			g.s.Runs[i] = accept
		} else {
			g.s.Runs = append(g.s.Runs, accept)
		}
		return
	}
	g.high[step.Role]++
	entry := g.high[step.Role]
	g.s.Runs = append(g.s.Runs, workflow.Run{Task: t.ID, Place: place, Role: step.Role, Claim: step.Claim, Entry: entry,
		MovedBack: movedBack, Given: true})
	if row, ok := g.rowOf(t.ID, place, step.Role); ok {
		g.putRow(workflow.Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim})
	}
	g.last += 2
	g.owing[genRun{t.ID, place, step.Role, entry}] = g.last - 1
}

func (g *stepGen) owe(u workflow.Run) {
	g.s.Owed = append(g.s.Owed, workflow.Owed{Effect: g.owing[genRun{u.Task, u.Place, u.Role, u.Entry}], Claim: u.Claim,
		Task: u.Task, Place: u.Place, Role: u.Role, Entry: u.Entry})
}

// complete writes the row a taken report of place left. The owner's acceptance is its sign-off, which
// keeps no row here.
func (g *stepGen) complete(t *workflow.Task, place int64, failed bool) {
	r := g.r
	step := t.Line[place-1]
	if step.Phase == workflow.Accepting {
		return
	}
	row := g.row(t.ID, place, step.Role)
	if i, ok := genLatest(g.s.Runs, t.ID, place, step.Role); ok {
		row.Claim = g.s.Runs[i].Claim
	}
	row.Commit = genHeads[r.IntN(len(genHeads))]
	row.Summary = genSummaries[r.IntN(len(genSummaries))]
	row.Completed = g.tick()
	switch step.Phase {
	case workflow.Testing, workflow.StepPhase:
		row.Verdict = workflow.VerdictPass
		if failed {
			row.Verdict = workflow.VerdictFail
		}
	case workflow.Retro:
		row.Rating, row.Reason = 1+r.Int64N(5), "fit"
	}
	key := g.key()
	if genWriter(step.Phase) == step.Role {
		row.Record, row.Version, row.Report, row.Session = "rec-"+key, 1+r.Int64N(2), genBodies[r.IntN(len(genBodies))], "s-"+step.Role
	}
	if g.s.Attests && genIsStep(step) && r.IntN(4) == 0 {
		row.FailedTasks = []string{"b"}
	}
	g.putRow(row)
	g.s.Applied = append(g.s.Applied, workflow.Applied{Key: key, Report: row.Report})
	g.s.MovedAt = row.Completed
}

func (g *stepGen) rowOf(task string, place int64, role string) (workflow.Row, bool) {
	for _, row := range g.s.Rows {
		if row.Task == task && row.Place == place && row.Role == role {
			return row, true
		}
	}
	return workflow.Row{}, false
}

func (g *stepGen) row(task string, place int64, role string) workflow.Row {
	if row, ok := g.rowOf(task, place, role); ok {
		return row
	}
	return workflow.Row{Task: task, Place: place, Role: role}
}

func (g *stepGen) putRow(row workflow.Row) {
	for i, o := range g.s.Rows {
		if o.Task == row.Task && o.Place == row.Place && o.Role == row.Role {
			g.s.Rows[i] = row
			return
		}
	}
	g.s.Rows = append(g.s.Rows, row)
}

func (g *stepGen) event() workflow.Event {
	g.at += core.Time(1 + g.r.IntN(30))
	switch k := g.r.IntN(100); {
	case k < 8:
		return workflow.NewDelivered(g.at, g.effect())
	case k < 11:
		return workflow.NewRestart(g.at)
	case k < 15:
		return g.workPoint()
	case k < 23 && len(g.s.Applied) > 0:
		return workflow.NewReport(g.at, g.retry())
	}
	return workflow.NewReport(g.at, g.report())
}

func (g *stepGen) effect() core.EffectID {
	r := g.r
	if len(g.s.Owed) > 0 && r.IntN(2) == 0 {
		return g.s.Owed[r.IntN(len(g.s.Owed))].Effect
	}
	switch r.IntN(3) {
	case 0:
		return g.s.LastEffect + 1 + core.EffectID(r.IntN(3))
	case 1:
		return g.s.LastEffect
	}
	return 0
}

// workPoint names the wait of a task still owed, a stop's notice, or a wait this core never opened.
func (g *stepGen) workPoint() workflow.Event {
	r, s := g.r, g.s
	switch k := r.IntN(4); {
	case k < 2 && len(s.Owed) > 0:
		o := s.Owed[r.IntN(len(s.Owed))]
		return workflow.NewWorkPoint(g.at, workflow.ObligationStep,
			fmt.Sprintf("%s/%s/%d/%s/%d", s.Issue, o.Task, o.Place, o.Role, o.Entry), int64(o.Effect))
	case k < 3:
		return workflow.NewWorkPoint(g.at, workflow.ObligationNotice, s.Issue+"/"+s.Tasks[r.IntN(len(s.Tasks))].ID,
			int64(s.LastEffect))
	}
	return workflow.NewWorkPoint(g.at, "start", "LEG-9/x", int64(s.LastEffect)+7)
}

func (g *stepGen) retry() workflow.Report {
	a := g.s.Applied[g.r.IntN(len(g.s.Applied))]
	rep := g.report()
	rep.Key, rep.Body = a.Key, a.Report
	if g.r.IntN(3) == 0 {
		rep.Body += " "
	}
	return rep
}

func (g *stepGen) report() workflow.Report {
	r := g.r
	s := g.s
	var running, moving []workflow.Task
	for _, t := range s.Tasks {
		if t.State == workflow.TaskRunning && t.At >= 1 {
			running = append(running, t)
		}
		if g.moves(t) {
			moving = append(moving, t)
		}
	}
	t := s.Tasks[r.IntN(len(s.Tasks))]
	switch k := r.IntN(8); {
	case k < 6 && len(moving) > 0:
		t = moving[r.IntN(len(moving))]
	case k < 7 && len(running) > 0:
		t = running[r.IntN(len(running))]
	}
	n := int64(len(t.Line))
	place := t.At
	if place < 1 || r.IntN(6) == 0 {
		place = 1 + r.Int64N(n)
		var places []int64
		for _, u := range s.Runs {
			if u.Task == t.ID {
				places = append(places, u.Place)
			}
		}
		if len(places) > 0 && r.IntN(4) != 0 {
			place = places[r.IntN(len(places))]
		}
	}
	step := t.Line[place-1]
	rep := workflow.Report{Key: g.key(), Claim: step.Claim, Role: step.Role, Task: t.ID, Generation: s.Generation,
		Serving: s.Generation, Summary: genSummaries[r.IntN(len(genSummaries))], MustRate: r.IntN(2) == 0}
	if i, ok := genLatest(s.Runs, t.ID, place, step.Role); ok {
		rep.Claim, rep.Entry = s.Runs[i].Claim, s.Runs[i].Entry
	}
	rep.Commit = genHeads[r.IntN(len(genHeads))]
	if s.PullRequest.Head != "" && r.IntN(4) != 0 {
		rep.Commit = s.PullRequest.Head
	}
	switch step.Phase {
	case workflow.Testing, workflow.StepPhase:
		rep.Verdict = workflow.VerdictPass
		if r.IntN(5) < 2 {
			rep.Verdict = workflow.VerdictFail
			if place > 1 && r.IntN(2) == 0 {
				rep.ReturnTo = 1 + r.Int64N(place-1)
			}
		}
	case workflow.Retro:
		if r.IntN(2) == 0 {
			rep.Rating, rep.Reason = 1+r.Int64N(5), "fit"
		}
	case workflow.Implementing:
		if r.IntN(2) == 0 {
			rep.GitHubUnread, rep.Commit = true, genHeads[r.IntN(len(genHeads))]
		}
	}
	if genWriter(step.Phase) == step.Role {
		g.written(&rep)
	}
	if r.IntN(10) == 0 {
		rep.FailedTasks = []string{"b"}
	}
	if r.IntN(4) == 0 {
		g.mutate(&rep, n)
	}
	return rep
}

// moves says whether a taken report of the step task t stands at moves t on: the generator draws most
// reports where one does, since a task that never moves reaches no later rule.
func (g *stepGen) moves(t workflow.Task) bool {
	if g.s.Lingers || t.State != workflow.TaskRunning || t.At < 1 {
		return false
	}
	step, pr := t.Line[t.At-1], g.s.PullRequest
	switch step.Phase {
	case workflow.Merging, workflow.Accepting:
		return false
	case workflow.Implementing:
		return pr.State == workflow.PullRequestOpen || pr.State == workflow.PullRequestMerged
	case workflow.Reviewing:
		row, _ := g.rowOf(t.ID, t.At, step.Role)
		return row.Decision == workflow.DecisionChangesRequested ||
			row.Decision == workflow.DecisionApproved && row.DecisionHead == pr.Head
	}
	return true
}

func (g *stepGen) written(rep *workflow.Report) {
	r := g.r
	rep.Body = genBodies[r.IntN(len(genBodies))]
	rep.Write, rep.Record, rep.Version, rep.Session = workflow.WriteWritten, "rec-"+rep.Key, 1+r.Int64N(3), "s-"+rep.Role
}

// mutate breaks one field of rep, each case aimed at a rule of doc.go. ReturnTo stays at or above 0:
// Go enters the place a negative one names and panics.
func (g *stepGen) mutate(rep *workflow.Report, places int64) {
	r := g.r
	switch r.IntN(14) {
	case 0:
		rep.Write = workflow.WriteKeyReused
	case 1:
		rep.Write = workflow.WriteFailed
	case 2:
		if r.IntN(2) == 0 {
			rep.Serving--
		} else {
			rep.Generation++
		}
	case 3:
		rep.Role, rep.Claim = workflow.Architect, genOwner
	case 4:
		rep.Task = "z"
	case 5:
		rep.Claim += "-2"
	case 6:
		rep.Claim = ""
	case 7:
		rep.Entry++
	case 8, 9:
		rep.Entry = max(rep.Entry-1, 0)
		if rep.Entry > 1 {
			rep.Entry = 1 + r.Int64N(rep.Entry)
		}
	case 10:
		if rep.Body == "" {
			g.written(rep)
		} else {
			rep.Body, rep.Write, rep.Record, rep.Version, rep.Session = "", workflow.WriteNone, "", 0, ""
		}
	case 11:
		if rep.Rating != 0 {
			rep.Rating, rep.Reason, rep.MustRate = 0, "", true
		} else {
			rep.Rating, rep.Reason = 3, "fit"
		}
	case 12:
		rep.Commit = ""
	case 13:
		rep.Verdict, rep.ReturnTo = workflow.VerdictFail, 1+r.Int64N(places+1)
	}
}

// stepRules are what the fixed seeds must reach, as Go answers them: every refusal code, every effect
// kind and its words, and the outcomes of doc.go's rules. A rule no seed reaches is a rule the copy
// is not compared on.
var stepRules = []string{
	"refuse HANDOFF_RETRY_CHANGED", "refuse DISPATCH_WRITE_FAILED", "refuse HANDOFF_STALE_GENERATION",
	"refuse ACCEPTANCE_IS_SIGN_OFF", "refuse HANDOFF_NOT_CURRENT_PHASE", "refuse HANDOFF_NOT_THE_STEPS_WORKER",
	"refuse HANDOFF_STALE_ENTRY", "refuse TREE_LINGERING", "refuse TASK_STOPPED", "refuse RETURN_REFUSED",
	"refuse FAILED_TASKS_UNEXPECTED", "refuse HANDOFF_REPORT_REQUIRED", "refuse HANDOFF_REPORT_UNEXPECTED",
	"refuse PLAN_RATING_REQUIRED", "refuse PLAN_RATING_UNEXPECTED",
	"effect owe_task", "effect owe_entry", "effect stop", "effect notice", "effect refuse", "effect open",
	"effect close", "effect moot",
	"notice task-stopped", "notice late-report", "notice pull-request-at-another-head", "notice review-stuck",
	"notice phase-finished",
	"open step", "open notice", "close delivered", "close advanced", "moot task stopped", "moot entry superseded",
	"taken, task at planning", "taken, task at implementing", "taken, task at testing", "taken, task at reviewing",
	"taken, task at step", "taken, task at retro", "taken, task at merging", "taken, task at verifying",
	"taken, task done", "taken, merger no longer owed", "taken, task moved into accepting", "return",
	"return to the step the fail names", "stale entry owed again", "stale entry refused while owed",
	"applied retry with the same body", "delivered of no owed task", "restart", "work point of an owed task",
	"work point of no owed task",
}

func reached(seen map[string]bool) func(workflow.State, workflow.Event, workflow.State, []workflow.Effect) {
	return func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect) {
		refused, owedAgain := "", false
		for _, f := range effects {
			seen["effect "+string(f.Kind)] = true
			switch f.Kind {
			case workflow.EffectRefuse:
				refused = f.Refuse.Code
				seen["refuse "+f.Refuse.Code] = true
			case workflow.EffectStop, workflow.EffectNotice:
				seen["notice "+f.Notice.Kind] = true
			case workflow.EffectOpen:
				seen["open "+f.Open.Kind] = true
			case workflow.EffectClose:
				seen["close "+f.Close.Outcome] = true
			case workflow.EffectMoot:
				seen["moot "+f.Moot.By] = true
			case workflow.EffectOweEntry:
				owedAgain = true
			case workflow.EffectOweTask:
				if f.Owe.MovedBack {
					seen["return"] = true
					if e.Report.ReturnTo > 0 {
						seen["return to the step the fail names"] = true
					}
				}
			}
		}
		switch e.Kind {
		case workflow.EventRestart:
			seen["restart"] = true
			return
		case workflow.EventDelivered:
			if len(effects) == 0 {
				seen["delivered of no owed task"] = true
			}
			return
		case workflow.EventWorkPoint:
			if slices.ContainsFunc(before.Owed, func(o workflow.Owed) bool { return int64(o.Effect) == e.Point.Episode }) {
				seen["work point of an owed task"] = true
			} else {
				seen["work point of no owed task"] = true
			}
			return
		}
		rep := e.Report
		switch {
		case len(effects) == 0 && reflect.DeepEqual(before, after):
			seen["applied retry with the same body"] = true
		case refused == "HANDOFF_STALE_ENTRY" && owedAgain:
			seen["stale entry owed again"] = true
		case refused == "HANDOFF_STALE_ENTRY":
			for _, o := range before.Owed {
				if o.Claim == rep.Claim && o.Task == rep.Task && o.Entry > rep.Entry {
					seen["stale entry refused while owed"] = true
				}
			}
		case refused == "":
			i := slices.IndexFunc(before.Tasks, func(t workflow.Task) bool { return t.ID == rep.Task })
			if i < 0 {
				return
			}
			t := before.Tasks[i]
			switch {
			case t.State == workflow.TaskVerifying:
				seen["taken, task at verifying"] = true
			case t.State == workflow.TaskRunning && t.At >= 1:
				seen["taken, task at "+string(t.Line[t.At-1].Phase)] = true
			}
			if after.Tasks[i].State == workflow.TaskDone && t.State != workflow.TaskDone {
				seen["taken, task done"] = true
			}
			if u := after.Tasks[i]; u.At != t.At && u.At >= 1 && u.Line[u.At-1].Phase == workflow.Accepting {
				seen["taken, task moved into accepting"] = true
			}
			if before.MergerOwed && !after.MergerOwed {
				seen["taken, merger no longer owed"] = true
			}
		}
	}
}

type stepSeedPlan struct {
	base     uint64
	duration time.Duration
	fixed    bool
}

// seedPlan is the fixed seeds, or the ones LEANCOPY_SEED and LEANCOPY_DURATION name: the deep depth
// sets the base from its run and runs for as long as it was given.
func seedPlan() (stepSeedPlan, error) {
	plan := stepSeedPlan{base: stepSeedBase, fixed: true}
	if v := os.Getenv("LEANCOPY_SEED"); v != "" {
		base, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return plan, fmt.Errorf("LEANCOPY_SEED: %w", err)
		}
		plan.base, plan.fixed = base, false
	}
	if v := os.Getenv("LEANCOPY_DURATION"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return plan, fmt.Errorf("LEANCOPY_DURATION: %w", err)
		}
		plan.duration, plan.fixed = d, false
	}
	return plan, nil
}

func recordFailure(path string, seed uint64) error {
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

// stepCase is a named sequence the comparison runs beside the seeds, with the Go answer that makes it
// the case it names.
type stepCase struct {
	name   string
	start  workflow.State
	events []workflow.Event
	check  func(t *testing.T, states []workflow.State, effects [][]workflow.Effect)
}

func caseRun(task string, place int64, role string, entry int64) workflow.Run {
	return workflow.Run{Task: task, Place: place, Role: role, Claim: genClaim(role), Entry: entry, Given: true}
}

func casePlanned() workflow.Row {
	return workflow.Row{Task: "a", Place: 1, Role: workflow.Planner, Claim: genClaim(workflow.Planner), Commit: "h0",
		Record: "rec-plan", Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50}
}

func caseAt(place int64) workflow.State {
	line := genDefaultLine()
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks:   []workflow.Task{{ID: "a", Line: line, At: place, State: workflow.TaskRunning}},
		Rows:    []workflow.Row{casePlanned()},
		Applied: []workflow.Applied{{Key: "planner", Report: `{"head":"h0"}`}}}
	for p := int64(1); p <= place; p++ {
		s.Runs = append(s.Runs, caseRun("a", p, line[p-1].Role, 1))
	}
	return s
}

func caseReport(key, role string, entry int64, verdict, summary, body string) workflow.Report {
	r := workflow.Report{Key: key, Claim: genClaim(role), Role: role, Task: "a", Generation: 3, Serving: 3, Entry: entry,
		Commit: "h2", Verdict: verdict, Summary: summary, Body: body}
	if body != "" {
		r.Write, r.Record, r.Version, r.Session = workflow.WriteWritten, "rec-"+key, 1, "s-"+role
	}
	return r
}

func kinds(effects []workflow.Effect) []workflow.EffectKind {
	var out []workflow.EffectKind
	for _, f := range effects {
		out = append(out, f.Kind)
	}
	return out
}

func stepCases() []stepCase {
	back := caseRun("a", 2, workflow.Implementer, 2)
	back.MovedBack = true
	// The tester of entry 1 was still at work when the issue moved back to implementing; the
	// implementer's pass at h2 entered testing again on entry 2, no move back, still owed.
	l15 := caseAt(3)
	l15.Tasks[0].Pass = 1
	l15.MovedAt = 180
	l15.Runs = []workflow.Run{caseRun("a", 1, workflow.Planner, 1), caseRun("a", 2, workflow.Implementer, 1), back,
		caseRun("a", 3, workflow.Tester, 1), caseRun("a", 3, workflow.Tester, 2)}
	l15.Rows = append(l15.Rows, workflow.Row{Task: "a", Place: 2, Role: workflow.Implementer,
		Claim: genClaim(workflow.Implementer), Commit: "h2", Summary: "implemented", Record: "rec-impl", Version: 2,
		Report: `{"head":"h2"}`, Session: "s-implementer", Completed: 180})
	l15.Applied = []workflow.Applied{{Key: "implementer-2", Report: `{"head":"h2"}`}, {Key: "planner", Report: `{"head":"h0"}`}}
	l15.Owed = []workflow.Owed{{Effect: 7, Claim: genClaim(workflow.Tester), Task: "a", Place: 3, Role: workflow.Tester, Entry: 2}}
	l15.LastEffect = 8

	auditing := caseAt(0)
	auditing.Tasks = []workflow.Task{{ID: "a", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{
		{Phase: workflow.StepPhase, Role: genAuditor, Claim: genClaim(genAuditor)},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
	}}}
	auditing.Runs = []workflow.Run{caseRun("a", 1, genAuditor, 1)}
	auditing.Rows, auditing.Applied = nil, nil

	testerPass := caseReport("tester-pass", workflow.Tester, 1, workflow.VerdictPass, "tests pass", `{"head":"h2","verdict":"pass"}`)

	return []stepCase{
		{
			name:   "l15_behind_entry_answers",
			start:  l15,
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-entry-1", workflow.Tester, 1, workflow.VerdictPass, "tests pass", `{"head":"h2","verdict":"pass"}`))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				want := []workflow.EffectKind{workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectNotice}
				if got := kinds(effects[0]); !slices.Equal(got, want) {
					t.Fatalf("the report behind its entry answered %v, want %v", got, want)
				}
				s, closed, owed, finished := states[0], effects[0][0].Close, effects[0][1].Owe, effects[0][3].Notice
				if s.Tasks[0].At != 4 || s.MovedAt != 200 || owed.Role != workflow.Reviewer || closed.Episode != 7 ||
					closed.Outcome != workflow.OutcomeAdvanced || finished.Kind != workflow.NoticePhaseFinished ||
					finished.Role != workflow.Tester || finished.Place != 3 {
					t.Fatalf("the report behind its entry left task a at %d, moved at %d, owed %q, closed %+v and told %+v; want 4, 200, the reviewer, episode 7 advanced and the tester's place 3 finished",
						s.Tasks[0].At, s.MovedAt, owed.Role, closed, finished)
				}
			},
		},
		{
			name:   "n3_failed_report_stops_and_opens_notice",
			start:  auditing,
			events: []workflow.Event{workflow.NewReport(200, caseReport("auditor-fail", genAuditor, 1, workflow.VerdictFail, "audited", ""))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				want := []workflow.EffectKind{workflow.EffectStop, workflow.EffectOpen}
				if got := kinds(effects[0]); !slices.Equal(got, want) {
					t.Fatalf("the fail with no step to return to answered %v, want %v", got, want)
				}
				stop, open := effects[0][0], effects[0][1]
				if states[0].Tasks[0].State != workflow.TaskStopped || stop.Notice.Kind != workflow.NoticeTaskStopped ||
					stop.Notice.To != genOwner || open.Open.Kind != workflow.ObligationNotice || open.Open.Episode != int64(stop.ID) ||
					open.Open.Owner != genOwner {
					t.Fatalf("the fail left task a %s and answered %+v then %+v; want it stopped, the stop told to %s, and its notice opened under the stop's id",
						states[0].Tasks[0].State, stop, open, genOwner)
				}
			},
		},
		{
			name:   "n3_applied_retry_changes_nothing",
			start:  caseAt(3),
			events: []workflow.Event{workflow.NewReport(200, testerPass), workflow.NewReport(300, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if len(effects[0]) == 0 || effects[1] != nil || !reflect.DeepEqual(states[1], states[0]) {
					t.Fatalf("the report answered %v and its retry %v, the state changed %v; want the report taken and its retry to change nothing",
						kinds(effects[0]), kinds(effects[1]), !reflect.DeepEqual(states[1], states[0]))
				}
			},
		},
	}
}

func goAnswers(start workflow.State, events []workflow.Event) ([]workflow.State, [][]workflow.Effect) {
	var states []workflow.State
	var effects [][]workflow.Effect
	s := start
	for _, e := range events {
		next, out := workflow.Step(s, e)
		states, effects = append(states, next), append(effects, out)
		s = next
	}
	return states, effects
}

func TestStepAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, c := range stepCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			states, effects := goAnswers(c.start, c.events)
			c.check(t, states, effects)
			d, err := compareWithLean(leancopy.Copy, workflow.Step, c.start, c.events, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil {
				t.Fatalf("%s: %v", c.name, d)
			}
		})
	}
	t.Run("seeds", func(t *testing.T) {
		t.Parallel()
		plan, err := seedPlan()
		if err != nil {
			t.Fatal(err)
		}
		failures := os.Getenv("LEANCOPY_FAILURES")
		seen := map[string]bool{}
		witness := reached(seen)
		seeds, events := 0, 0
		agreed := func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect) {
			events++
			witness(before, e, after, effects)
		}
		began := time.Now()
		for seed := plan.base; ; seed++ {
			if plan.duration > 0 && time.Since(began) >= plan.duration || plan.duration == 0 && seeds == stepSeedCount {
				break
			}
			start, evs := generateSteps(seed)
			d, err := compareWithLean(leancopy.Copy, workflow.Step, start, evs, agreed)
			seeds++
			if err == nil && d == nil {
				continue
			}
			if d != nil {
				t.Errorf("seed %d: %v", seed, d)
			} else {
				t.Errorf("seed %d: %v", seed, err)
			}
			if err := recordFailure(failures, seed); err != nil {
				t.Errorf("LEANCOPY_FAILURES: %v", err)
			}
		}
		t.Logf("compared %d seeds from %d: %d events agreed, in %s", seeds, plan.base, events, time.Since(began))
		if !plan.fixed {
			return
		}
		var missed []string
		for _, rule := range stepRules {
			if !seen[rule] {
				missed = append(missed, rule)
			}
		}
		if len(missed) > 0 {
			t.Errorf("no fixed seed reaches these rules of doc.go: %q", missed)
		}
	})
}

func FuzzStepAgreesWithLean(f *testing.F) {
	requireLean(f)
	for i := range uint64(stepSeedCount) {
		f.Add(stepSeedBase + i)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		start, events := generateSteps(seed)
		d, err := compareWithLean(leancopy.Copy, workflow.Step, start, events, nil)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if d != nil {
			t.Fatalf("seed %d: %v", seed, d)
		}
	})
}

// faultRun is the planted faults' events: a refusal that moves nothing, the implementer's pass that
// moves task a on to testing, the delivery of the tester's task, and the tester's fail that returns
// the work to the implementer, moved back.
func faultRun() (workflow.State, []workflow.Event) {
	oldRun := caseReport("implementer-old-run", workflow.Implementer, 1, "", "implemented", `{"head":"h2"}`)
	oldRun.Serving = 2
	return caseAt(2), []workflow.Event{
		workflow.NewReport(150, oldRun),
		workflow.NewReport(200, caseReport("implementer", workflow.Implementer, 1, "", "implemented", `{"head":"h2"}`)),
		workflow.NewDelivered(250, 2),
		workflow.NewReport(300, caseReport("tester-fail", workflow.Tester, 1, workflow.VerdictFail, "tests fail", `{"head":"h2","verdict":"fail"}`)),
	}
}

func passKeptOnReturn(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	for i := range min(len(s.Tasks), len(next.Tasks)) {
		if next.Tasks[i].Pass != s.Tasks[i].Pass {
			next.Tasks = slices.Clone(next.Tasks)
			next.Tasks[i].Pass = s.Tasks[i].Pass
		}
	}
	return next, effects
}

func bodyDroppedFromOwedTask(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectOweTask {
			effects[i].Owe.Report.Body = ""
		}
	}
	return next, effects
}

func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// emptyForNil answers an empty list wherever Go answers nil: the encoding writes both alike, so the
// comparison must pass it.
func emptyForNil(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	next.Tasks, next.Runs, next.Applied, next.Owed = nonNil(next.Tasks), nonNil(next.Runs), nonNil(next.Applied), nonNil(next.Owed)
	next.Rows = nonNil(slices.Clone(next.Rows))
	for i := range next.Rows {
		next.Rows[i].FailedTasks = nonNil(next.Rows[i].FailedTasks)
	}
	return next, nonNil(effects)
}

func TestStepAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	requireLean(t)
	start, events := faultRun()
	if d, err := compareWithLean(leancopy.Copy, workflow.Step, start, events, nil); err != nil || d != nil {
		t.Fatalf("the Go step and the copy disagree on the planted faults' events before any fault: %v %v", d, err)
	}
	for _, c := range []struct {
		name  string
		lean  leanlink.Module
		step  goStep
		event int
		field string
	}{
		{"lean_moved_at", leancopy.FaultMovedAt, workflow.Step, 1, "State.MovedAt"},
		{"lean_moved_back", leancopy.FaultMovedBack, workflow.Step, 3, "effects[0].Owe.MovedBack"},
		{"go_state_field", leancopy.Copy, passKeptOnReturn, 3, "State.Tasks[0].Pass"},
		{"go_effect_field", leancopy.Copy, bodyDroppedFromOwedTask, 1, "effects[0].Owe.Report.Body"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, err := compareWithLean(c.lean, c.step, start, events, nil)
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
	t.Run("go_no_behaviour", func(t *testing.T) {
		t.Parallel()
		runs := []stepCase{{name: "the planted faults' events", start: start, events: events}}
		runs = append(runs, stepCases()...)
		for i := range uint64(stepSeedCount) {
			s, evs := generateSteps(stepSeedBase + i)
			runs = append(runs, stepCase{name: fmt.Sprintf("seed %d", stepSeedBase+i), start: s, events: evs})
		}
		for _, c := range runs {
			d, err := compareWithLean(leancopy.Copy, emptyForNil, c.start, c.events, nil)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if d != nil {
				t.Errorf("%s: an empty list for nil failed the comparison: %v", c.name, d)
			}
		}
	})
}
