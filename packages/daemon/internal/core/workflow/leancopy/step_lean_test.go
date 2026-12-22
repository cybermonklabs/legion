//go:build leancopy

package leancopy_test

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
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
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// The fixed seeds TestStepAgreesWithLean compares, so the ci depth compares the same events on every
// run.
const (
	stepSeedBase  uint64 = 6532
	stepSeedCount        = 1024
)

// requireLean stops a test that compares with the Lean copy where no copy is linked. This file
// builds only with the tag leancopy, so an untagged binary holds no such test and reports none;
// where the run expects the copy (leanlink.Expected: the tag, or entry-test.sh's
// LEGION_LEAN_EXPECTED) and none is linked, the binary was built without cgo or without its entry's
// archive, and the test fails rather than report a comparison it never ran.
func requireLean(tb testing.TB) {
	tb.Helper()
	if leanlink.Available {
		return
	}
	if leanlink.Expected() {
		tb.Fatal("no Lean copy is linked, though this run expects one (the tag leancopy or LEGION_LEAN_EXPECTED): build with the tags leancopy and cgo and the entry's archive, as cores.bzl's entry tests do")
	}
	tb.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
}

// goCore is the Go side of a comparison: workflow.Step, or a planted fault around it.
type goCore func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect)

var goWorkflow goCore = workflow.Step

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

// compareWithLean applies events from start to Go and to lean, and answers the first event at which
// they differ, or nil: the encodings of the next state and the effects. answered, where not nil, is
// given each event both agree on with Go's answer. The agreement claim covers starts whose task IDs
// are distinct, as the loader's are: plan intake refuses two tasks with one ID
// (packages/daemon/internal/plan/plan_test.go:398-411, "two tasks, one id"), and plan_tasks is keyed
// by (issue, generation, task) (packages/daemon/internal/store/migrations/20261117034837_issue_plans.up.sql:75-95).
// TestSettleDuplicateIDOutsideLeanAgreement shows that a start outside the claim can differ. The
// whole comparison runs as one leanlink.Batch: a hand-off to the Lean thread per event made the
// fixed-seed tests wait on the scheduler for most of their time under load.
func compareWithLean(lean leanlink.Module, core goCore, start workflow.State, events []workflow.Event,
	answered func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect)) (d *disagreement, err error) {
	leanlink.Batch(lean.Name+" comparison", func() { d, err = compareInPlace(lean, core, start, events, answered) })
	return d, err
}

func compareInPlace(lean leanlink.Module, core goCore, start workflow.State, events []workflow.Event,
	answered func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect)) (*disagreement, error) {
	h, err := lean.Load(leancopy.EncodeState(start))
	if err != nil {
		return nil, err
	}
	defer h.Close()
	s := start
	for i, e := range events {
		event := leancopy.EncodeEvent(e)
		next, effects := core(s, e)
		got, err := h.Step(event)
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

// seedsPerBatch is how many seeds the seed loop compares in one leanlink.Batch: enough that the
// hand-off to the Lean thread costs little beside the comparisons, few enough that another test's
// Lean call waits on one batch for a fraction of a second.
const seedsPerBatch = 32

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
	genOwnArch = "LEG-7/architect"
	genAuditor = "auditor"
	genBuilder = "builder"
	genCritic  = "critic"
	genRepo    = "acme/widgets"
	genHexA    = "1111111111111111111111111111111111111111"
	genHexB    = "abcdef0123456789abcdef0123456789abcdef01"
	// A SHA-256 head, which GitHub spells in 64 hex characters: no head of this core (isHead).
	genHexC   = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	genChecks = "GitHub reported on head h2: unit success"
)

// genHour is an hour of core.Time, the window a one-hour count of a lost worker's points would read
// (lostWindowKept): the generator's points fall on both sides of it.
const genHour core.Time = 60 * 60 * 1000

var (
	genHeads     = []string{"h1", "h2", "h3", genHexA, genHexB, genHexC}
	genBodies    = []string{`{"head":"h2"}`, `{"verdict":"pass"}`, `{"note":"é"}`, `{"note":"日本"}`}
	genSummaries = []string{"done", "tests pass", "réviewed", ""}
)

func genClaim(role string) string { return genIssue + "/" + role }

func genDefaultLine(typed bool) []workflow.LineStep {
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: genClaim(workflow.Planner)},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
	}
	if typed {
		for i, typ := range []string{workflow.TypePlanning, workflow.TypeImplementation, workflow.TypeTesting, workflow.TypeReview} {
			line[i].Type = typ
		}
	}
	return line
}

// genSteps are the steps another line draws from: a role may work two of its steps, and a step
// typed step may implement.
var genSteps = []workflow.LineStep{
	{Phase: workflow.Planning, Role: workflow.Planner, Type: workflow.TypePlanning},
	{Phase: workflow.Implementing, Role: workflow.Implementer, Implements: true, Type: workflow.TypeImplementation},
	{Phase: workflow.Testing, Role: workflow.Tester, Type: workflow.TypeTesting},
	{Phase: workflow.Reviewing, Role: workflow.Reviewer, Type: workflow.TypeReview},
	{Phase: workflow.StepPhase, Role: genAuditor, Type: workflow.TypeReview},
	{Phase: workflow.StepPhase, Role: genBuilder, Implements: true, Type: workflow.TypeImplementation},
	{Phase: workflow.StepPhase, Role: workflow.Tester, Type: workflow.TypeTesting},
	{Phase: workflow.StepPhase, Role: genCritic, Type: workflow.TypeReview},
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

func genImplements(t workflow.Task) bool {
	return slices.ContainsFunc(t.Line, func(l workflow.LineStep) bool { return l.Implements })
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

func genStepAt(t workflow.Task, u workflow.Run) (workflow.LineStep, bool) {
	if u.Place < 1 || u.Place > int64(len(t.Line)) {
		return workflow.LineStep{}, false
	}
	return t.Line[u.Place-1], true
}

func genTask(tasks []workflow.Task, id string) (workflow.Task, bool) {
	i := slices.IndexFunc(tasks, func(t workflow.Task) bool { return t.ID == id })
	if i < 0 {
		return workflow.Task{}, false
	}
	return tasks[i], true
}

func genPutInput(inputs []workflow.Input, key, head string) []workflow.Input {
	i, found := slices.BinarySearchFunc(inputs, key, func(in workflow.Input, key string) int { return cmp.Compare(in.Key, key) })
	if found {
		inputs[i].Head = head
		return inputs
	}
	return slices.Insert(inputs, i, workflow.Input{Key: key, Head: head})
}

type genRun struct {
	task  string
	place int64
	role  string
	entry int64
}

// stepGen draws one seed's start state and events. The start state is built by the moves a runner
// makes (entries raised, rows completed, places entered again, the daemon's other moves around them),
// so it is one a runner can hold. Each event is drawn against the state Go's step leaves after the
// events before it, so most reports name a run the issue holds and reach the rules past the first
// refusals. A seed draws one of the shapes the groups of doc.go need: a plan that attests its tasks'
// inputs, a tree that holds its starts, the merger's receipts, a held implementation, a rich review
// round.
type stepGen struct {
	r     *rand.Rand
	s     workflow.State
	at    core.Time
	keys  int
	high  map[string]int64
	last  core.EffectID
	owing map[genRun]core.EffectID
	held  bool
	// place puts each task history draws at that place, running, and beforeRetro at the step before
	// its retro: a shape that needs its task to move out of one place draws it there.
	place       int64
	beforeRetro bool
	verifying   bool
	// inTree and merger say the seed's shape: a tree, whose linked pull requests would hold its
	// approvals stuck, and a merge waiting in verifying, whose merger sends its completion again.
	inTree bool
	merger bool
	shape  string
	// closed holds each step obligation an earlier event of the run closed, so a later delivery or
	// work point can name it again: R9's reports and results late or repeated.
	closed []core.Close
}

// genShapes are the shapes stepGen.start draws a seed's start state in.
var genShapes = []string{"attesting plan", "tree", "review round", "review step", "one task", "self return", "acceptance", "several tasks"}

func newStepGen(seed uint64) *stepGen {
	return &stepGen{r: rand.New(rand.NewPCG(seed, 6532)), high: map[string]int64{}, owing: map[genRun]core.EffectID{}}
}

func seedShape(seed uint64) string {
	g := newStepGen(seed)
	g.start()
	return g.shape
}

// generateSteps draws seed's start state and events. The events end after a few once no running task
// is one a report moves on: past that point every report meets the same refusals.
func generateSteps(seed uint64) (workflow.State, []workflow.Event) {
	g := newStepGen(seed)
	start := g.start()
	// agents draws the agent lifecycle and the close hold on a stream of its own, so the other events
	// keep their draws.
	agents := rand.New(rand.NewPCG(seed, 6533))
	if agents.IntN(3) == 0 {
		start = withRunningAgents(start)
	}
	start.CloseHeld = agents.IntN(6) == 0
	start = pullDraws(start, rand.New(rand.NewPCG(seed, 6539)))
	start = refusedStartDraws(start, rand.New(rand.NewPCG(seed, 6590)))
	g.s = start
	var events []workflow.Event
	for most, idle, drawn := 24+g.r.IntN(41), 0, 0; drawn < most && idle < 8; drawn++ {
		e := g.event()
		events = append(events, e)
		var effects []workflow.Effect
		g.s, effects = workflow.Step(g.s, e)
		g.noteClosed(effects)
		idle++
		if slices.ContainsFunc(g.s.Tasks, g.moves) {
			idle = 0
		}
		if extra, ok := g.agentEvent(agents); ok {
			events = append(events, extra)
			g.s, _ = workflow.Step(g.s, extra)
		}
	}
	distinctTaskIDs("steps", start)
	return start, events
}

// distinctTaskIDs stops a seeded run whose start names one task ID twice, outside the copy's
// agreement claim (compareWithLean).
func distinctTaskIDs(family string, s workflow.State) {
	seen := make(map[string]bool, len(s.Tasks))
	for _, t := range s.Tasks {
		if seen[t.ID] {
			panic(fmt.Sprintf("the seeded %s start names task %q twice", family, t.ID))
		}
		seen[t.ID] = true
	}
}

func TestDistinctTaskIDsRejectsDuplicate(t *testing.T) {
	distinctTaskIDs("control", workflow.State{Tasks: []workflow.Task{{ID: "a"}, {ID: "b"}}})
	defer func() {
		if got := recover(); got != `the seeded duplicate start names task "a" twice` {
			t.Fatalf("duplicate start panic = %v, want the duplicate task ID", got)
		}
	}()
	distinctTaskIDs("duplicate", workflow.State{Tasks: []workflow.Task{{ID: "a"}, {ID: "a"}}})
}

// refusedStartDraws owes, now and then, a running task that waits for nothing its start at its place
// one entry above every run of its role, with no run of it: a start the deployment refused because it lost the step's role
// or model (rule 7a). It draws on a stream of its own, so the generator's draws keep theirs; the
// events drawn after it read the state it changed. The owe takes the next effect id, after every id
// Owed holds, so Owed stays in the loader's order, and none is drawn where the ids run out.
func refusedStartDraws(s workflow.State, r *rand.Rand) workflow.State {
	for _, t := range s.Tasks {
		if t.State != workflow.TaskRunning || t.Wait != "" || t.At < 1 || t.At > int64(len(t.Line)) || r.IntN(6) != 0 ||
			s.LastEffect == math.MaxInt64 {
			continue
		}
		role := t.Line[t.At-1].Role
		i, ok := genLatest(s.Runs, t.ID, t.At, role)
		if !ok {
			continue
		}
		var high int64
		for _, u := range s.Runs {
			if u.Role == role {
				high = max(high, u.Entry)
			}
		}
		s.LastEffect++
		s.Owed = append(slices.Clone(s.Owed), workflow.Owed{Effect: s.LastEffect, Claim: s.Runs[i].Claim, Task: t.ID,
			Place: t.At, Role: role, Entry: high + 1})
	}
	return s
}

// seedRun is one generated run of a seed: the family that drew it, its start and its events.
type seedRun struct {
	family string
	start  workflow.State
	events []workflow.Event
}

// seedRuns are the runs a seed draws: the generator's, and the busy retro's, the attestation wait's,
// the settle's, the hand-off's, the held completion's, the requests', the merged gate's and the merge
// take's, each on a stream of its own, and the tasks of each start but the requests', the merged
// gate's and the merge take's given their own pull requests and on-main facts (pullDraws) on a
// stream of its own too.
func seedRuns(seed uint64) []seedRun {
	start, events := generateSteps(seed)
	retroStart, retroEvents := generateBusyRetro(seed)
	waitStart, waitEvents := generateAttestationWait(seed)
	settleStart, settleEvents := generateSettle(seed)
	handStart, handEvents := generateAwaitAgent(seed)
	heldStart, heldEvents := generateHeldCompletion(seed)
	requestStart, requestEvents := generateRequests(seed)
	gateStart, gateEvents := generateMergedGate(seed)
	takeStart, takeEvents := generateMergeTake(seed)
	runs := []seedRun{{"steps", start, events}, {"busy retro", retroStart, retroEvents},
		{"attestation wait", waitStart, waitEvents}, {"settle", settleStart, settleEvents},
		{"await agent", handStart, handEvents}, {"held completion", heldStart, heldEvents}}
	for i := 1; i < len(runs); i++ {
		runs[i].start = pullDraws(runs[i].start, rand.New(rand.NewPCG(seed, 6539+uint64(i))))
	}
	runs = append(runs, seedRun{"requests", requestStart, requestEvents}, seedRun{"merged gate", gateStart, gateEvents},
		seedRun{"merge take", takeStart, takeEvents})
	for _, run := range runs[1:] {
		distinctTaskIDs(run.family, run.start)
	}
	return runs
}

// generateMergeTake draws, on a stream of its own, S5's take of a merge GitHub already made (INFRA-3570): task a at its
// implementation, where its own pull request can merge early, at its retro, whose completion moves it into its merge,
// or standing at its merge (running, or held there) with its merge run open and perhaps still owed; and by chance a
// sibling b still running, so a take is early rather than issue-final. Its branch ranks o/r#7 or o/r#8 (open, closed,
// merged to main or into another issue's branch); the run at its place selected one of them, recorded none, or is
// unknown (Task.DepartingPull); it may hold an earlier taken o/r#7 (Task.TakenMerge) and a recorded phase for the early
// notice (Task.MergeNoticePhase); the state's own pull request is either; the issue's close may be held and its tree
// may linger. The events are the retro's completion and the merge causes (merge, merge_batch, merge_batch_round,
// merge_recheck, merge_entry, and "" for the gate's own event) of either pull request in any of those states.
func generateMergeTake(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6547))
	pull := func() (workflow.PullRequestKey, string, bool) {
		state := []string{workflow.PullRequestOpen, workflow.PullRequestMerged, workflow.PullRequestMerged, workflow.PullRequestClosed}[r.IntN(4)]
		return workflow.PullRequestKey{Repo: "o/r", Number: []int64{7, 8}[r.IntN(2)]}, state, state == workflow.PullRequestMerged && r.IntN(4) == 0
	}
	place := []int64{2, 5, 6, 6}[r.IntN(4)]
	s := caseAt(place, false)
	if place > 4 {
		s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer),
			Commit: "h2", Summary: "reviewed", Record: "rec-review", Version: 1, Report: caseReviewBody, Session: "s-reviewer",
			Completed: 160, Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}})
	}
	if place == 2 {
		// The implementer completed at h2 while the record held no pull request at that head: the
		// completion is held, and a merge at h2 applies it.
		s.Implementer = genClaim(workflow.Implementer)
		s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 2, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer),
			Commit: "h2", Summary: "implemented", Record: "rec-impl", Version: 1, Report: `{"head":"h2"}`, Session: "s-impl", Completed: 150})
	}
	a := &s.Tasks[0]
	key, state, stacked := pull()
	a.PullRepo, a.PullNumber, a.PullState, a.PullHead, a.PullMergedIntoIssueBase = key.Repo, key.Number, state, "h2", stacked
	switch r.IntN(4) {
	case 0:
	case 1:
		a.DepartingPull = workflow.MergeEntryPull{Known: true}
	default:
		key, state, stacked := pull()
		a.DepartingPull = workflow.MergeEntryPull{Known: true, Key: key, State: state, MergedIntoIssueBase: stacked}
	}
	if r.IntN(4) == 0 {
		a.TakenMerge = workflow.PullRequestKey{Repo: "o/r", Number: 7}
	}
	a.MergeNoticePhase = []workflow.Phase{workflow.Reviewing, workflow.Implementing, workflow.Held, workflow.Done}[r.IntN(4)]
	if place == 6 {
		if r.IntN(4) == 0 {
			a.State = workflow.TaskHeld
		}
		s.OpenRuns = []workflow.OpenRun{{Generation: 3, Task: "a", Place: 6, Role: workflow.Merger, Claim: genClaim(workflow.Merger), Entry: 1}}
		if r.IntN(2) == 0 {
			s.Owed = []workflow.Owed{{Effect: 1, Task: "a", Place: 6, Role: workflow.Merger, Claim: genClaim(workflow.Merger), Entry: 1}}
			s.LastEffect = 1
		}
	}
	if r.IntN(2) == 0 {
		s.Tasks = append(s.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning,
			Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)}}})
	}
	s.CloseHeld, s.Lingers = r.IntN(3) == 0, r.IntN(8) == 0
	own, ownState, ownStacked := pull()
	s.PullRequest = workflow.PullRequest{Repo: own.Repo, Number: own.Number, Task: "a", State: ownState, Head: "h2",
		MergedIntoIssueBase: ownStacked, MergeState: workflow.MergeStateClean}
	causes := []string{workflow.CauseMerge, workflow.CauseMergeBatch, workflow.CauseMergeBatchRound, workflow.CauseMergeRecheck,
		workflow.CauseMergeEntry, workflow.CauseMergeFinal, ""}
	var events []workflow.Event
	at := core.Time(200)
	for range 1 + r.IntN(4) {
		at += core.Time(1 + r.IntN(30))
		if place == 5 && r.IntN(3) == 0 {
			events = append(events, workflow.NewReport(at, workflow.Report{Key: "retro", Claim: genClaim(workflow.Implementer),
				Role: workflow.Implementer, Task: "a", Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Summary: "retro",
				Rating: 4, Reason: "fit"}))
			continue
		}
		key, state, stacked := pull()
		pr := workflow.PullRequest{Repo: key.Repo, Number: key.Number, Task: "a", State: state, Head: "h2", MergedIntoIssueBase: stacked}
		if r.IntN(8) == 0 {
			pr = workflow.PullRequest{}
		}
		events = append(events, workflow.NewPullRequest(at, workflow.PullRequestEvent{Task: "a", Cause: causes[r.IntN(len(causes))], PullRequest: pr}))
	}
	return s, events
}

// generateRequests draws, on a stream of its own, task a on the default line at a place, each step
// before it and its own entered once, with by chance: its pull request merged to main, the tree
// lingering, the issue out of the workflow, its step's entry raised since, that entry owed, its
// start held for a busy agent (fresh or not), task a held before its retro, and the open run the
// architect's move back is fenced on. The events are moves back, retries and lost workers, each
// drawn whole: its role, its claim, the phase and the place it names, its entry, generation and run.
// A second stream of its own draws task a's own step never entered (a store from before runs) or
// entered at entry 0, the points the core keeps of the ends of its worker's sessions at the run its
// step stands on, some within the hour before the events and some older, with by chance a point of
// another run, each lost worker's limit, 0 to 3, most of them of the claim and role of task a's
// step, so that a lost worker is owed again under its limit, stopped at its limit by its run's
// earlier points, and stopped where only the points older than the hour reach it; and an open
// child of the issue, with moves back by task a's own worker to the phase of an earlier place, so
// that a retry and a move back hold their start for the children.
func generateRequests(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6539))
	lost := rand.New(rand.NewPCG(seed, 6546))
	line := genDefaultLine(false)
	at := int64(1 + r.IntN(len(line)))
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{{ID: "a", Line: line, At: at, State: workflow.TaskRunning}}}
	// own is 0 where task a's own step was never entered, 1 where its run there is of entry 0.
	own := lost.IntN(8)
	for p := int64(1); p <= at; p++ {
		entry := int64(1)
		if line[p-1].Role == workflow.Implementer && p > 2 {
			entry = 2
		}
		switch {
		case p < at || own > 1:
			s.Runs = append(s.Runs, caseRun("a", p, line[p-1].Role, entry))
		case own == 1:
			s.Runs = append(s.Runs, caseRun("a", p, line[p-1].Role, 0))
		}
	}
	switch r.IntN(8) {
	case 0:
		s.Tasks[0].PullState = workflow.PullRequestMerged
	case 1:
		s.Lingers = true
	case 2:
		s.OutOfWorkflow = true
	case 3:
		s.Tasks[0].State = workflow.TaskHeldForChildren
	case 4:
		s.Tasks[0].State = workflow.TaskPassed
	}
	role := line[at-1].Role
	if r.IntN(3) == 0 && own > 1 {
		s.Runs = append(s.Runs, caseRun("a", at, role, 3))
	}
	var stands int64
	for _, u := range s.Runs {
		if u.Place == at && u.Role == role {
			stands = max(stands, u.Entry)
		}
	}
	if stands > 0 {
		agos := []core.Time{0, 1000, genHour - 15, genHour - 1, genHour, genHour + 1000, 3 * genHour}
		var drawn []core.Time
		for range lost.IntN(4) {
			drawn = append(drawn, agos[lost.IntN(len(agos))])
		}
		slices.SortFunc(drawn, func(a, b core.Time) int { return cmp.Compare(b, a) })
		for i, ago := range drawn {
			s.LostWorkers = append(s.LostWorkers, workflow.LostWorker{Claim: line[at-1].Claim, Task: "a", Place: at,
				Entry: stands, At: 200 - ago, N: int64(i + 1)})
		}
		if lost.IntN(4) == 0 {
			other := workflow.LostWorker{Claim: line[at-1].Claim, Task: "a", Place: at, Entry: stands - 1, At: 190, N: 1}
			if lost.IntN(2) == 0 {
				other.Claim, other.Entry = genClaim("other"), stands
			}
			s.LostWorkers = append(s.LostWorkers, other)
		}
	}
	if lost.IntN(4) == 0 {
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-11", Status: "backlog"}}
	}
	if r.IntN(3) == 0 {
		s.Owed = []workflow.Owed{{Effect: 4, Claim: line[at-1].Claim, Task: "a", Place: at, Role: role, Entry: 1}}
	}
	if r.IntN(3) == 0 && s.Tasks[0].State == workflow.TaskRunning {
		start := workflow.Owe{Claim: line[at-1].Claim, Role: role, Task: "a", Place: at, Phase: line[at-1].Phase,
			Fresh: r.IntN(2) == 0}
		s.Tasks[0].Wait = workflow.WaitAgent
		s.AgentWaiters = []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: at, Role: role, Claim: start.Claim,
			ClaimAgent: start.Claim, Since: 120, Episode: core.EffectID(r.IntN(2) * 7), Start: start}}
	}
	if r.IntN(2) == 0 {
		s.OpenStep = workflow.StepEntry{Task: "a", Kind: "step", Place: at, Starts: 1}
	}
	s.LastEffect = 7
	roles := []string{workflow.Planner, workflow.Implementer, workflow.Tester, workflow.Reviewer, workflow.Merger, workflow.Architect}
	phases := []workflow.Phase{workflow.Planning, workflow.Implementing, workflow.Testing, workflow.Reviewing, workflow.StepPhase, ""}
	var events []workflow.Event
	for i := range 1 + r.IntN(3) {
		when := core.Time(200 + 10*i)
		pick := roles[r.IntN(len(roles))]
		if r.IntN(2) == 0 {
			pick = role
		}
		claim := genClaim(pick)
		if r.IntN(4) == 0 {
			claim = genClaim("other")
		}
		switch r.IntN(3) {
		case 0:
			b := workflow.Backward{Task: "a", Role: pick, To: phases[r.IntN(len(phases))], Reason: genSummaries[r.IntN(len(genSummaries))],
				By: claim, Entry: int64(r.IntN(4))}
			if r.IntN(3) == 0 {
				b.Task = ""
			}
			if r.IntN(3) == 0 {
				b.ReturnTo = int64(r.IntN(len(line) + 1))
			}
			if pick == workflow.Architect {
				b.Generation = int64(r.IntN(4))
				if r.IntN(2) == 0 {
					b.Run = s.OpenStep
				}
			}
			if at > 1 && lost.IntN(3) == 0 {
				b.Task, b.Role, b.By, b.To, b.Entry, b.ReturnTo = "a", role, line[at-1].Claim, line[lost.IntN(int(at)-1)].Phase, 0, 0
			}
			events = append(events, workflow.NewBackward(when, b))
		case 1:
			rt := workflow.Retry{Role: pick, Fresh: r.IntN(2) == 0, Reason: genSummaries[r.IntN(len(genSummaries))]}
			if r.IntN(2) == 0 {
				rt.Claim = claim
			}
			if r.IntN(3) == 0 {
				rt.Task = "a"
			}
			events = append(events, workflow.NewRetry(when, rt))
		default:
			w := workflow.WorkerLost{Claim: line[r.IntN(len(line))].Claim, Role: pick, Limit: lost.Int64N(4)}
			if lost.IntN(3) != 0 {
				w.Claim, w.Role = line[at-1].Claim, role
			}
			events = append(events, workflow.NewWorkerLost(when, w))
		}
	}
	return s, events
}

// generateMergedGate draws, on a stream of its own, the one merge of Faults/MergeTakenOffMain.lean
// (takeOwnStart): m, the one task that merges, needs x and waits at its merge's gate, and x runs at its
// implementation step or has passed there. The tasks' own pull requests and on-main facts are drawn as
// pullDraws draws them, the state holds x's as the loader gives it for x's event, and a link holds the
// issue's close by chance. The events are x's implementer's completion, at x1 or at another head, and
// a settle, in either order.
func generateMergedGate(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6545))
	s := takeOwnStart(workflow.PullRequestOpen, workflow.PullRequestOpen)
	if r.IntN(2) == 0 {
		s.Tasks[0].State = workflow.TaskPassed
	}
	s.CloseHeld = r.IntN(6) == 0
	s = pullDraws(s, r)
	x := s.Tasks[0]
	s.PullRequest = workflow.PullRequest{State: x.PullState, Head: x.PullHead, Repo: x.PullRepo, Number: x.PullNumber, Task: "x",
		MergedIntoIssueBase: x.PullMergedIntoIssueBase}
	done := takeOwnReport()
	if r.IntN(4) == 0 {
		done.Commit = "x2"
	}
	events := []workflow.Event{workflow.NewReport(200, done), workflow.NewSettle(210)}
	if r.IntN(2) == 0 {
		events = []workflow.Event{workflow.NewSettle(200), workflow.NewReport(210, done)}
	}
	return s, events
}

// generateHeldCompletion draws, on a stream of its own, task a whose implementer completed at `h2`
// while the record held no pull request, so the task stands held at its implementing step; the tree
// lingers by chance. The events are the issue's own pull requests: at the completion's commit, which
// moves the task on unless the tree lingers (held.go:27), and at another head, which tells the owner;
// and now and then another pull request (another number), which changes nothing. The state holds the
// task's own pull request, as the loader reads it at the event: the row its handler wrote. The core
// derives from it whether an event's pull request is the task's own (State.OwnsPullRequest).
func generateHeldCompletion(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6538))
	s := caseAt(2, false)
	s.Lingers = r.IntN(2) == 0
	s.Implementer = genClaim(workflow.Implementer)
	// The completion stands in the record, which held no pull request at its commit when it was taken.
	s.Rows = append(slices.Clone(s.Rows), caseImplemented())
	s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h1", Repo: genRepo, Number: 42,
		Branch: "legion/LEG-7"}
	heads := []string{"h2", "h2", "h9"}
	at := core.Time(200)
	var events []workflow.Event
	for range 1 + r.IntN(2) {
		pr := workflow.PullRequest{State: workflow.PullRequestOpen, Head: heads[r.IntN(len(heads))], Repo: genRepo,
			Number: 42, Branch: "legion/LEG-7"}
		if r.IntN(4) == 0 {
			pr.State, pr.MergedIntoIssueBase = workflow.PullRequestMerged, r.IntN(3) == 0
		}
		if r.IntN(5) == 0 {
			pr.Number = 43
		}
		events = append(events, workflow.NewPullRequest(at, workflow.PullRequestEvent{Task: "a", PullRequest: pr,
			Tells: r.IntN(3) != 0}))
		at += core.Time(1 + r.IntN(50))
	}
	return s, events
}

// generateSettle draws, on a stream of its own, task a of a line whose retro runs before its merge,
// standing at its testing step, held for its children before its retro, waiting for its join at its
// implementing step, or at its merge; the record's open runs of the issue's own (of this generation
// or an earlier one, of a task gone from the plan, of the retro with its retro of no phase open, of
// a place the task left); a task still owed for a run; a tree that lingers or waits, a merge that
// cannot land, an issue out of the workflow, and the children that hold the retro, each by chance;
// and, by chance, task s standing at its owner's acceptance after its review with no wait, signed
// off by chance, which a settle of a plan that does not attest moves on (settleSignOffs) unless the
// tree lingers or a hold on the acceptance holds it. The events are the settle and the settle before
// a start of task a at one of its places, then, by chance, the owner's sign-off (sign_off); task s,
// the sign-off and the issue's own states its standing reads (AwaitingPerson, OwnState) are drawn
// after the settles, so they change no settle event.
func generateSettle(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6536))
	claim := genClaim(workflow.Implementer)
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: genClaim(workflow.Planner)},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: claim, Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: claim},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
	}
	a := workflow.Task{ID: "a", Line: line, At: 3, State: workflow.TaskRunning}
	gated := false
	switch r.IntN(5) {
	case 1:
		a.At, a.State = 4, workflow.TaskHeldForChildren
	case 2:
		a.At, a.Wait, a.JoinAttempt, a.JoinUnqueued = 2, workflow.WaitJoin, 2, r.IntN(4) != 0
		a.AgentHeldByChildren = r.IntN(4) == 0
	case 3:
		a.At = 5
	case 4:
		gated = true
	}
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{a},
		Runs: []workflow.Run{
			caseRun("a", 1, workflow.Planner, 1), caseRun("a", 2, workflow.Implementer, 1), caseRun("a", 3, workflow.Tester, 1),
		},
		Rows: []workflow.Row{casePlanned(), caseImplemented(), caseTested()},
	}
	if gated {
		// LEGION's gated (step_settle_test.go): task c, which implements nothing, waits for attestation at
		// its review step, approved at the head its pull request stands at; settle's first pass passes it.
		// By chance its row has not completed and holds no own approval, or there is no row at all
		// (settle_workstands_test.go): either way the task's work has not stood and the settle waits.
		reviewer := genClaim(workflow.Reviewer)
		s.Tasks = append(s.Tasks, workflow.Task{ID: "c", Line: []workflow.LineStep{{Phase: workflow.Reviewing,
			Role: workflow.Reviewer, Claim: reviewer, Attests: true}}, At: 1, State: workflow.TaskRunning,
			Wait: workflow.WaitAttestation, PullState: workflow.PullRequestOpen, PullHead: "c1"})
		s.Runs = append(s.Runs, caseRun("c", 1, workflow.Reviewer, 1))
		row := workflow.Row{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: reviewer, Commit: "c1",
			Summary: "reviewed", Record: "rec-c-review", Version: 1, Report: `{"head":"c1"}`, Session: "s-reviewer",
			Completed: 150, Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "c1"}}
		switch r.IntN(3) {
		case 0:
			s.Rows = append(s.Rows, row)
		case 1:
			row.Completed, row.Decision = 0, workflow.ReviewDecision{}
			s.Rows = append(s.Rows, row)
		}
		// Task d waits for attestation at its acceptance step, whose work stands by the owner's
		// sign-off: the loader presents that sign-off as the step's completed row, so the settle
		// moves d on rather than leaving it waiting (attest.go:850-855).
		s.Tasks = append(s.Tasks, workflow.Task{ID: "d", At: 1, State: workflow.TaskRunning,
			Wait: workflow.WaitAttestation, Line: []workflow.LineStep{
				{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Type: "acceptance", Owner: true, Attests: true},
				{Phase: workflow.Retro, Role: workflow.Implementer, Claim: claim},
			}})
		s.Runs = append(s.Runs, caseRun("d", 1, workflow.Architect, 1))
		s.Rows = append(s.Rows, workflow.Row{Task: "d", Place: 1, Role: workflow.Architect, Claim: genOwner,
			Commit: "h2", Record: "rec-d-signoff", Version: 1, Session: "s-architect", Completed: 160})
	}
	runAt := func(gen, place int64, role string, entry int64) workflow.OpenRun {
		return workflow.OpenRun{Generation: gen, Task: "a", Place: place, Role: role, Claim: line[place-1].Claim, Entry: entry}
	}
	// The issue's generation is 0 by chance (settle_gen0_test.go), where an end_step of the pass's own
	// once read as a move's; a second run of a's place (another claim) asks one pass to end both.
	if r.IntN(4) == 0 {
		s.Generation = 0
	}
	second := runAt(s.Generation, a.At, line[a.At-1].Role, 0)
	second.Claim = "u"
	candidates := []workflow.OpenRun{
		runAt(s.Generation, a.At, line[a.At-1].Role, 1), second, runAt(2, 1, workflow.Planner, 1),
		runAt(3, 2, workflow.Implementer, 1),
		{Generation: 3, Task: "gone", Place: 1, Role: workflow.Implementer, Claim: claim},
		{Generation: 2 + int64(r.IntN(2)), Task: "a", Place: 4, Role: workflow.Implementer, Claim: claim, Entry: 1, RetroOpen: true},
	}
	for _, o := range candidates {
		if r.IntN(2) == 0 {
			s.OpenRuns = append(s.OpenRuns, o)
		}
	}
	if r.IntN(2) == 0 {
		s.Owed = []workflow.Owed{{Effect: 5, Claim: line[a.At-1].Claim, Task: "a", Place: a.At, Role: line[a.At-1].Role, Entry: 1}}
		s.LastEffect = 5
	}
	s.Lingers = r.IntN(4) == 0
	s.Attests = gated || r.IntN(4) == 0
	s.MergeCannotLand = r.IntN(2) == 0
	s.TreeWaits = r.IntN(4) == 0
	s.OutOfWorkflow = r.IntN(8) == 0
	if r.IntN(2) == 0 {
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-9", Status: "todo"}}
	}
	at := core.Time(200)
	var events []workflow.Event
	for range 1 + r.IntN(2) {
		switch r.IntN(4) {
		case 0, 1:
			events = append(events, workflow.NewSettle(at))
		case 2:
			events = append(events, workflow.NewSettleStartAgain(at, "a", []int64{a.At, 1, 4}[r.IntN(3)], 0, ""))
		default:
			// The settle of a relaunch on another role profile (the engine's startAgainAt): the run of a's
			// place started again at its own entry 1 and role, the run whose task line 500 may owe; or,
			// by chance, at another role, where no run is the one started again.
			role := line[a.At-1].Role
			if r.IntN(4) == 0 {
				role = workflow.Merger
			}
			events = append(events, workflow.NewSettleStartAgain(at, "a", a.At, 1, role))
		}
		at += core.Time(1 + r.IntN(50))
	}
	if r.IntN(3) == 0 {
		reviewer := genClaim(workflow.Reviewer)
		s.Tasks = append(s.Tasks, workflow.Task{ID: "s", At: 2, State: workflow.TaskRunning, Line: []workflow.LineStep{
			{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: reviewer},
			{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Type: "acceptance", Owner: true},
			{Phase: workflow.Retro, Role: workflow.Implementer, Claim: claim},
		}})
		s.Runs = append(s.Runs, caseRun("s", 1, workflow.Reviewer, 1), workflow.Run{Task: "s", Place: 2, Role: workflow.Architect, Claim: genOwner})
		s.Rows = append(s.Rows, workflow.Row{Task: "s", Place: 1, Role: workflow.Reviewer, Claim: reviewer, Commit: "h2", Summary: "reviewed",
			Record: "rec-s-review", Version: 1, Report: caseReviewBody, Session: "s-reviewer", Completed: 150})
		if r.IntN(4) != 0 {
			s.Rows = append(s.Rows, workflow.Row{Task: "s", Place: 2, Role: workflow.Architect, Completed: 160})
		}
	}
	// The owner's sign-off (sign_off), by chance, after the settles: naming no task, task s, task a or
	// a task the plan does not hold, and by chance again; drawn last, so it changes nothing before it.
	if r.IntN(2) == 0 {
		for range 1 + r.IntN(2) {
			events = append(events, workflow.NewSignOff(at, []string{"", "", "s", "a", "z"}[r.IntN(5)]))
			at += core.Time(1 + r.IntN(50))
		}
	}
	s.AwaitingPerson = r.IntN(8) == 0
	s.OwnState = []string{"", "", "", "verifying", "done"}[r.IntN(5)]
	return s, events
}

// generateAwaitAgent draws, on a stream of its own, task a at its testing step, whose tester's agent
// task m holds or not; a task still owed for that place, the stale start the busy agent kept from
// being made; a wait the engine kept for that place (episode 0), one the core holds (valid, or at
// another place, or of another generation); and the runner's snapshot of its agents, each by chance.
// The events are the engine's hand-off of a's start (at its place, or at a place a does not stand
// at), the same hand-off again, and the runner's word that the agent is free.
func generateAwaitAgent(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6537))
	tester := genClaim(workflow.Tester)
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: tester},
	}
	held := workflow.TaskRunning
	if r.IntN(3) == 0 {
		held = workflow.TaskDone
	}
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 2, State: workflow.TaskRunning},
			{ID: "m", At: 1, State: held, Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: tester}}},
		},
		Runs: []workflow.Run{caseRun("a", 1, workflow.Implementer, 1), caseRun("m", 1, workflow.Tester, 1)},
	}
	if r.IntN(2) == 0 {
		s.Owed = []workflow.Owed{{Effect: 4, Claim: tester, Task: "a", Place: 2, Role: workflow.Tester, Entry: 1}}
	}
	start := workflow.Owe{Claim: tester, Role: workflow.Tester, Task: "a", Place: 2, Phase: workflow.Testing,
		MovedBack: r.IntN(2) == 0}
	if r.IntN(3) == 0 {
		start.Reason = "the tests failed"
	}
	switch r.IntN(4) {
	case 1:
		s.AgentWaiters = []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: 2, Role: workflow.Tester, Claim: tester,
			ClaimAgent: tester, Since: 120, Start: start}}
	case 2:
		s.AgentWaiters = []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: 2, Role: workflow.Tester, Claim: tester,
			ClaimAgent: tester, Since: 120, Episode: 7, Start: start}}
	case 3:
		s.AgentWaiters = []workflow.AgentWaiter{{Generation: 2 + int64(r.IntN(2)), Task: "a", Place: 1, Role: workflow.Implementer,
			Claim: line[0].Claim, ClaimAgent: line[0].Claim, Since: 110, Episode: 7,
			Start: workflow.Owe{Claim: line[0].Claim, Role: workflow.Implementer, Task: "a", Place: 1, Phase: workflow.Implementing}}}
	}
	s.LastEffect = 7
	if r.IntN(2) == 0 {
		s = withRunningAgents(s)
	}
	handed := start
	if r.IntN(5) == 0 {
		handed.Place = 1
	}
	events := []workflow.Event{workflow.NewAwaitAgent(200, handed)}
	if r.IntN(2) == 0 {
		events = append(events, workflow.NewAwaitAgent(210, handed))
	}
	if r.IntN(2) == 0 {
		events = append(events, workflow.NewAgentAvailable(220, 3))
	}
	// A plan change between the hold and the agent's word, as the loader reads it: the held start's
	// task left the plan, or its step's claim changed while the task still waits for its agent there,
	// so the agent's word alone withdraws the wait as task_withdrawn or no_longer_wanted
	// (invalidAgentWait). R9: a wait withdrawn because a plan change left its agent unwanted or its
	// task gone.
	if len(s.AgentWaiters) == 1 && s.AgentWaiters[0].Episode != 0 && s.AgentWaiters[0].Generation == s.Generation {
		w := &s.AgentWaiters[0]
		switch r.IntN(3) {
		case 0:
			w.Task, w.Start.Task = "gone", "gone"
			events = []workflow.Event{workflow.NewAgentAvailable(230, 3)}
		case 1:
			if w.Place == s.Tasks[0].At {
				s.Tasks = slices.Clone(s.Tasks)
				s.Tasks[0].Wait = workflow.WaitAgent
				s.Tasks[0].Line = slices.Clone(s.Tasks[0].Line)
				s.Tasks[0].Line[w.Place-1].Claim = "LEG-7/replanned"
				events = []workflow.Event{workflow.NewAgentAvailable(230, 3)}
			}
		}
	}
	return s, events
}

// noteClosed keeps each step obligation effects close.
func (g *stepGen) noteClosed(effects []workflow.Effect) {
	for _, f := range effects {
		if f.Kind == workflow.EffectClose && f.Close.Kind == workflow.ObligationStep {
			g.closed = append(g.closed, f.Close)
		}
	}
}

// generateAttestationWait draws, on a stream of its own, an attesting issue whose task a waits for
// attestation at its testing step while the tester's run still lives, the plan's reviewer standing
// after it or not, and the tester's report: a fail that returns the work, which LEGION's runner may
// send (a joined attester passed while another's live run fails), or a pass.
func generateAttestationWait(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6535))
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Attests: r.IntN(2) == 0},
	}
	if r.IntN(2) == 0 {
		line = append(line, workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)})
	}
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{{ID: "a", Line: line, At: 2, State: workflow.TaskRunning, Wait: workflow.WaitAttestation}},
		Runs:  []workflow.Run{caseRun("a", 1, workflow.Implementer, 1), caseRun("a", 2, workflow.Tester, 1)},
	}
	verdict := workflow.VerdictFail
	if r.IntN(4) == 0 {
		verdict = workflow.VerdictPass
	}
	rep := caseReport("tester-1", workflow.Tester, 1, verdict, "", "{}")
	events := []workflow.Event{workflow.NewReport(200, rep)}
	if r.IntN(2) == 0 {
		events = append(events, workflow.NewReport(210, rep))
	}
	return s, events
}

// generateBusyRetro draws, on a stream of its own, task a whose retro runs on the implementer's
// agent, which task m holds while it runs. Task a stands at testing, its retro next, or already
// waits at its retro for that agent, the start the runner keeps for it being episode 10. Its record
// of retro holds told may be stale, a child of the issue may be open, and the runner may keep a
// snapshot of the agents. The events are the tester's pass, m's own completion, and the runner's
// word that the agent is free or that the start reached its work point.
func generateBusyRetro(seed uint64) (workflow.State, []workflow.Event) {
	r := rand.New(rand.NewPCG(seed, 6534))
	claim := genClaim(workflow.Implementer)
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: genClaim(workflow.Planner)},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: claim, Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: claim},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
	}
	held := workflow.TaskRunning
	if r.IntN(4) == 0 {
		held = workflow.TaskDone
	}
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 3, State: workflow.TaskRunning},
			{ID: "m", At: 1, State: held, Line: []workflow.LineStep{
				{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: claim, Implements: true}}},
		},
		Runs: []workflow.Run{
			caseRun("a", 1, workflow.Planner, 1), caseRun("a", 2, workflow.Implementer, 1), caseRun("a", 3, workflow.Tester, 1),
			caseRun("m", 1, workflow.Implementer, 1),
		},
		Rows: []workflow.Row{casePlanned(), caseImplemented()},
	}
	if r.IntN(2) == 0 {
		s.Tasks[0].RetroHeldTold = []string{"SIGNOFF_CHILD_OPEN"}
	}
	waiting := r.IntN(2) == 0
	if waiting {
		s.Tasks[0].At, s.Tasks[0].Wait = 4, workflow.WaitAgent
		s.Rows = append(s.Rows, caseTested())
		s.AgentWaiters = []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: 4, Role: workflow.Implementer, Claim: claim,
			ClaimAgent: claim, Since: 150, Episode: 10,
			Start: workflow.Owe{Task: "a", Place: 4, Role: workflow.Implementer, Claim: claim, Phase: workflow.Retro}}}
		s.LastEffect = 10
	}
	if r.IntN(2) == 0 {
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-9", Status: "todo"}}
	}
	if r.IntN(2) == 0 {
		s = withRunningAgents(s)
	}
	at := core.Time(200)
	var events []workflow.Event
	if !waiting {
		pass := caseReport("tester-pass", workflow.Tester, 1, workflow.VerdictPass, "tests pass", caseTestBody)
		events = append(events, workflow.NewReport(at, pass))
	}
	if held == workflow.TaskRunning && r.IntN(2) == 0 {
		at += core.Time(1 + r.IntN(50))
		done := caseReport("m-implemented", workflow.Implementer, 1, "", "implemented", caseImplBody)
		done.Task = "m"
		events = append(events, workflow.NewReport(at, done))
	}
	for range 1 + r.IntN(3) {
		at += core.Time(1 + r.IntN(50))
		if waiting && r.IntN(3) == 0 {
			events = append(events, workflow.NewWorkPoint(at, "start", genIssue+"/a/4/"+workflow.Implementer+"/agent-wait", 10))
		} else {
			events = append(events, workflow.NewAgentAvailable(at, 3))
		}
	}
	return s, events
}

// withRunningAgents gives s the runner's snapshot of the agents its running tasks hold.
func withRunningAgents(s workflow.State) workflow.State {
	s.RunningAgentsKnown = true
	s.RunningAgents = nil
	for _, t := range s.Tasks {
		if t.State != workflow.TaskRunning || t.Wait != "" || t.At < 1 || t.At > int64(len(t.Line)) {
			continue
		}
		step := t.Line[t.At-1]
		if step.Owner || step.Phase == workflow.Merging || step.Claim == "" {
			continue
		}
		claim := step.ClaimAgent
		if claim == "" {
			claim = step.Claim
		}
		s.RunningAgents = append(s.RunningAgents, workflow.AgentOccupant{Task: t.ID, Agent: step.Agent, ClaimAgent: claim})
	}
	slices.SortFunc(s.RunningAgents, func(a, b workflow.AgentOccupant) int { return strings.Compare(a.Task, b.Task) })
	return s
}

// pullDraws gives each task of s its own pull request and on-main facts as the loader reads them, drawn
// on r, a stream of its own, so the seed's other draws stay as they were. Two tasks in three get a pull
// request open, merged (into another issue's branch one time in three) or closed, at the head they
// joined most of the time; each task with a pull request names one of two repositories and numbers; a
// pull request off the joined head holds Dispatch's answer of the pair half the time (Task.Forward);
// and one task in four has its passed head on main by another route (PassedHeadOnMain).
func pullDraws(s workflow.State, r *rand.Rand) workflow.State {
	s.Tasks = slices.Clone(s.Tasks)
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if r.IntN(3) != 0 {
			t.PullState = []string{workflow.PullRequestOpen, workflow.PullRequestMerged, workflow.PullRequestClosed}[r.IntN(3)]
			t.PullHead = cmp.Or(t.JoinedHead, t.PullHead, t.PassedHead, "h9")
			if r.IntN(5) == 0 {
				t.PullHead = "h9"
			}
			t.PullMergedIntoIssueBase = t.PullState == workflow.PullRequestMerged && r.IntN(3) == 0
		}
		if t.PullState != "" {
			t.PullRepo, t.PullNumber = []string{genRepo, "o/r"}[r.IntN(2)], []int64{7, 42}[r.IntN(2)]
		}
		// Where the pull request stands off the joined head, Dispatch's answer of the pair is read from
		// the draws already made, so no seed's other draws move: carried by merges of main, moved by a
		// commit that is no merge of main, or not yet answered.
		if t.PullState != "" && t.JoinedHead != "" && t.PullHead != t.JoinedHead && t.PullNumber == 42 {
			t.Forward = workflow.Forward{From: t.JoinedHead, To: t.PullHead, Carries: t.PullRepo == genRepo}
		}
		t.PassedHeadOnMain = r.IntN(4) == 0
	}
	return s
}

// agentEvent draws, after an event, the runner's word on an agent: one a waiter waits for comes free,
// or a waiter's start reaches its work point; some at a stale generation.
func (g *stepGen) agentEvent(r *rand.Rand) (workflow.Event, bool) {
	waiting := len(g.s.AgentWaiters) > 0
	if waiting && r.IntN(3) == 0 || !waiting && r.IntN(12) != 0 {
		return workflow.Event{}, false
	}
	generation := g.s.Generation
	if r.IntN(10) == 0 {
		generation--
	}
	switch k := r.IntN(10); {
	case k < 5 && waiting:
		w := g.s.AgentWaiters[r.IntN(len(g.s.AgentWaiters))]
		subject := fmt.Sprintf("%s/%s/%d/%s/agent-wait", g.s.Issue, w.Task, w.Place, w.Role)
		episode := int64(w.Episode)
		if r.IntN(8) == 0 {
			episode++
		}
		return workflow.NewWorkPoint(g.at, "start", subject, episode), true
	default:
		return workflow.NewAgentAvailable(g.at, generation), true
	}
}

func (g *stepGen) pick(words ...string) string { return words[g.r.IntN(len(words))] }

func (g *stepGen) head() string { return genHeads[g.r.IntN(len(genHeads))] }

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
		Lingers: r.IntN(12) == 0, OutOfWorkflow: r.IntN(10) == 0, OwnArchitect: genOwnArch,
		Implementer: g.pick("", genClaim(workflow.Implementer), "legion-infra-LEG-7-impl")}
	if r.IntN(10) == 0 {
		g.s.Issue = "legion"
	}
	g.at = g.epoch()
	g.held = r.IntN(4) == 0
	var tasks []workflow.Task
	switch k := r.IntN(8); {
	case k < 2:
		g.s.Attests, g.shape = true, "attesting plan"
		tasks = g.attestingPlan()
		g.s.Tasks = tasks
		owner := tasks[r.IntN(len(tasks))]
		row, _ := g.rowOf("c", 1, workflow.Reviewer)
		approved := row.Decision.State == workflow.DecisionApproved && r.IntN(4) != 0
		if c, ok := genTask(tasks, "c"); ok && (approved || r.IntN(2) == 0) {
			// The attester's own pull request, at the head its review decided on, lets its rounds move.
			owner = c
		}
		g.s.PullRequest = g.pullRequest(owner.ID)
		if g.s.PullRequest.State != "" && owner.PullHead != "" && r.IntN(3) != 0 {
			g.s.PullRequest.Head = owner.PullHead
		}
		if approved {
			// An approval the round moves on: the record's pull request is open at the head it approved,
			// in a merge state that ends the round.
			pr := &g.s.PullRequest
			pr.State, pr.Head, pr.MergeState, pr.Pushes, pr.MergedIntoIssueBase = workflow.PullRequestOpen, "c1",
				workflow.MergeStateClean, nil, false
		}
	default:
		g.s.Attests = r.IntN(8) == 0
		g.s.PullRequest = g.pullRequest("")
		tree, review := k < 4, k < 6
		switch {
		case tree:
			if r.IntN(2) == 0 {
				g.s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: g.head(), Repo: genRepo, Number: 42,
					MergeState: workflow.MergeStateClean}
			}
			tasks = []workflow.Task{{Line: genDefaultLine(r.IntN(2) == 0)}}
			if r.IntN(3) == 0 {
				tasks = []workflow.Task{{ID: "a", Line: g.line()}}
			}
			g.beforeRetro, g.inTree, g.shape = r.IntN(4) != 0, true, "tree"
		case review:
			if r.IntN(3) == 0 {
				// A round past year 9999: the hold's words name a five-digit year.
				g.at = core.Time(300_000_000_000_000 + r.Int64N(86_400_000))
			}
			g.reviewRound()
			tasks = []workflow.Task{{ID: g.pick("", "a"), Line: genDefaultLine(r.IntN(3) != 0)}}
			g.place, g.shape = 4, "review round"
			if r.IntN(3) == 0 {
				tasks = []workflow.Task{{ID: "a", Line: g.reviewStepLine()}}
				g.place, g.shape = 2, "review step"
			}
		case r.IntN(2) == 0:
			tasks = []workflow.Task{{Line: genDefaultLine(r.IntN(2) == 0)}}
			g.beforeRetro, g.verifying, g.shape = r.IntN(3) == 0, r.IntN(3) == 0, "one task"
			switch r.IntN(5) {
			case 0:
				tasks = []workflow.Task{{ID: "a", Line: g.line()}}
			case 1:
				tasks = []workflow.Task{{ID: "a", Line: g.ownersRetroLine()}}
			case 2:
				// A step with no implementation before it, whose fail runs it again, a counted return.
				tasks = []workflow.Task{{ID: "a", Line: []workflow.LineStep{
					{Phase: workflow.StepPhase, Role: genAuditor, Claim: genClaim(genAuditor), Type: workflow.TypeReview},
					{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true,
						Type: workflow.TypeImplementation},
					{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Type: workflow.TypeTesting},
				}}}
				g.place, g.beforeRetro, g.verifying, g.shape = 1, false, false, "self return"
			case 3:
				tasks = []workflow.Task{{ID: "a", Line: []workflow.LineStep{
					{Phase: workflow.Planning, Role: workflow.Planner, Claim: genClaim(workflow.Planner), Type: workflow.TypePlanning},
					{Phase: workflow.StepPhase, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Type: workflow.TypeTesting},
					{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Type: "acceptance", Owner: true},
					{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
				}}}
				g.place, g.beforeRetro, g.verifying, g.shape = 2, false, false, "acceptance"
			}
			g.merger = g.verifying
		default:
			g.shape = "several tasks"
			for _, id := range []string{"a", "b", "c", "d", "é"} {
				if len(tasks) == 0 || r.IntN(2) == 0 {
					tasks = append(tasks, workflow.Task{ID: id, Line: g.line()})
				}
			}
		}
		for i := range tasks {
			g.history(&tasks[i])
		}
		g.place, g.beforeRetro, g.verifying = 0, false, false
		g.s.Tasks = tasks
		switch {
		case tree:
			g.tree()
		case review:
			g.reviewDecisions()
		}
	}
	g.receipts()
	if !g.inTree {
		g.linked()
	}
	for _, t := range g.s.Tasks {
		if t.State != workflow.TaskRunning || t.At < 1 || r.IntN(2) == 0 {
			continue
		}
		if i, ok := genLatest(g.s.Runs, t.ID, t.At, t.Line[t.At-1].Role); ok && g.s.Runs[i].Given {
			g.owe(g.s.Runs[i])
		}
	}
	slices.SortFunc(g.s.Owed, func(x, y workflow.Owed) int { return cmp.Compare(x.Effect, y.Effect) })
	for _, t := range g.s.Tasks {
		if t.State == workflow.TaskVerifying && t.At >= 1 && r.IntN(5) != 0 {
			entry := int64(1)
			if i, ok := genLatest(g.s.Runs, t.ID, t.At, t.Line[t.At-1].Role); ok {
				entry = g.s.Runs[i].Entry
			}
			g.s.MergerOwed = append(g.s.MergerOwed, workflow.MergerDebt{Task: t.ID, Entry: entry})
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
	slices.SortFunc(g.s.Evidence, func(x, y workflow.Attestation) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Attester, y.Attester), cmp.Compare(x.Position, y.Position))
	})
	g.s.LastEffect = g.last + core.EffectID(r.IntN(3))
	if r.IntN(16) == 0 {
		// Ids minted past the largest int64 wrap, as Go's and the copy's Int64 do.
		g.s.LastEffect = math.MaxInt64 - core.EffectID(r.IntN(2))
	}
	// Draw c's selection last so it does not change the rest of a seed's start state.
	if g.shape == "attesting plan" {
		if i := slices.IndexFunc(tasks, func(t workflow.Task) bool { return t.ID == "c" && len(t.Needs) > 0 }); i >= 0 {
			c := &tasks[i]
			switch r.IntN(4) {
			case 0:
				// A failure of several attested inputs must name which ones failed.
				// With one need this arm instead exercises an omitted selection.
				if len(c.Needs) > 1 {
					c.AttestationTargets = slices.Clone(c.Needs)
				}
			case 1:
				c.AttestationTargets = []string{}
			case 2:
				c.AttestationTargets = []string{c.Needs[r.IntN(len(c.Needs))]}
			case 3:
				c.AttestationTargets = []string{c.Needs[0], "z"}
			}
		}
	}
	return g.s
}

// pullRequest draws the record's pull request of task: none, or one in a state with what the review
// round and the merge forward's fence read of it.
func (g *stepGen) pullRequest(task string) workflow.PullRequest {
	r := g.r
	if r.IntN(6) == 0 {
		return workflow.PullRequest{}
	}
	pr := workflow.PullRequest{Head: g.head(), Repo: genRepo, Number: 42, Task: task, Branch: "legion/LEG-7",
		WorkingCopy: `"$LEGION_WORKSPACE"`,
		State: g.pick(workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestOpen,
			workflow.PullRequestOpen, workflow.PullRequestMerged, workflow.PullRequestMerged, workflow.PullRequestClosed)}
	pr.MergedIntoIssueBase = pr.State == workflow.PullRequestMerged && r.IntN(3) == 0
	if r.IntN(2) == 0 {
		g.mergeState(&pr)
	}
	if r.IntN(4) == 0 {
		pr.ConflictingHead = pr.Head
	}
	if r.IntN(6) == 0 {
		pr.ConflictRead = pr.Head
	}
	switch r.IntN(8) {
	case 0:
		pr.Pushes = []workflow.Push{{Before: pr.Head, SHA: g.head()}}
	case 1:
		pr.Pushes = []workflow.Push{{SHA: g.head()}}
	case 2:
		pr.Pushes = []workflow.Push{{Before: pr.Head, SHA: "0000000000000000000000000000000000000000"}}
	}
	if r.IntN(4) == 0 {
		pr.MergeForward = g.mergeForward(pr.Head)
	}
	// The project's review_on_github: comment, taken from the head already drawn rather than a draw of
	// its own, so every later draw, and with it each fixed seed's shape and rules (fuzzSeeds,
	// stepRules), stays as it was.
	pr.CommentReviews = slices.Index(genHeads, pr.Head)%2 == 0
	return pr
}

// mergeState draws what GitHub last reported of a pull request's merge state, read near the time the
// events start, so a run of null `mergeable` reads can outlive its bounds. The run's first read is
// mostly near that read, else on another day or year, before 1970, before year 1, or an int64
// extreme: Go names it as a date in its words, and subtracts it from the event's time.
func (g *stepGen) mergeState(pr *workflow.PullRequest) {
	r := g.r
	pr.MergeState = g.pick("", workflow.MergeStateClean, workflow.MergeStateUnstable, workflow.MergeStateHasHooks,
		workflow.MergeStateBlocked, workflow.MergeStateBlocked, workflow.MergeStateUnknown, "behind", "dirty")
	pr.Mergeability = g.pick("", workflow.MergeabilityUnknown, workflow.MergeabilityMergeable, workflow.MergeabilityMergeable)
	pr.HeadChecks = g.pick("", workflow.HeadChecksRunning, "concluded", "concluded")
	pr.Checks = g.pick("", genChecks, genChecks)
	pr.ReviewRequests = r.Int64N(3)
	pr.ReviewRequestsRead = r.IntN(3) != 0
	pr.StateReadAt = core.Time(max(1, int64(g.at)-100_000+r.Int64N(200_000)))
	pr.EvidenceReadAt = pr.StateReadAt
	if r.IntN(4) == 0 {
		pr.EvidenceReadAt = pr.StateReadAt / 2
	}
	pr.NullMergeableReads = r.Int64N(4)
	if pr.NullMergeableReads > 0 {
		pr.NullMergeableSince = g.since(pr.StateReadAt)
	}
}

func (g *stepGen) since(read core.Time) core.Time {
	r := g.r
	switch r.IntN(10) {
	case 0:
		return core.Time(-1 - r.Int64N(2_208_988_800_000))
	case 1:
		return core.Time(-62_135_596_800_001 - r.Int64N(100_000_000_000_000))
	case 2:
		return core.Time(g.pick64(math.MinInt64+r.Int64N(1000), math.MaxInt64-r.Int64N(1000)))
	case 3:
		return read - core.Time(r.Int64N(400*86_400_000))
	}
	return read - core.Time([]int64{0, 60000, 120000}[r.IntN(3)])
}

// holdingMergeState makes pr's merge state hold an approved round, told: GitHub's null `mergeable`
// on reads since a first one, or review requests still open, each read with its evidence.
func (g *stepGen) holdingMergeState(pr *workflow.PullRequest) {
	r := g.r
	pr.State, pr.MergedIntoIssueBase, pr.ConflictRead, pr.ConflictingHead, pr.Pushes = workflow.PullRequestOpen, false, "", "", nil
	pr.MergeState, pr.Checks, pr.HeadChecks, pr.EvidenceReadAt = workflow.MergeStateBlocked, genChecks, "concluded", pr.StateReadAt
	if r.IntN(3) != 0 {
		pr.MergeState = g.pick(workflow.MergeStateBlocked, workflow.MergeStateUnknown)
		pr.Mergeability, pr.NullMergeableReads, pr.NullMergeableSince = workflow.MergeabilityUnknown, 1+r.Int64N(3), g.since(pr.StateReadAt)
		if r.IntN(2) == 0 {
			pr.NullMergeableSince = core.Time(g.pick64(int64(pr.StateReadAt)-86_400_000-r.Int64N(400*86_400_000),
				-1-r.Int64N(2_208_988_800_000), -62_135_596_800_001-r.Int64N(100_000_000_000_000)))
		}
		if pr.NullMergeableSince > pr.StateReadAt-90_000 {
			// Reads 90 s apart or more outlive the floor, so the round tells the hold at once.
			pr.NullMergeableReads, pr.NullMergeableSince = 2+r.Int64N(2), pr.StateReadAt-90_000-core.Time(r.Int64N(60_000))
		}
		return
	}
	pr.Mergeability, pr.ReviewRequestsRead, pr.ReviewRequests = workflow.MergeabilityMergeable, true, 1+r.Int64N(2)
}

func (g *stepGen) pick64(values ...int64) int64 { return values[g.r.IntN(len(values))] }

// epoch is the runner time a seed's events start from: the first milliseconds since the Unix epoch,
// a time now, a minute or two before a date's day, month and year turn over (a leap day, the century
// years 2000 and 2100, the end of year 9999), or a time past year 9999.
func (g *stepGen) epoch() core.Time {
	r := g.r
	switch r.IntN(6) {
	case 0:
		return core.Time(1 + r.IntN(100))
	case 1, 2:
		return core.Time(1_700_000_000_000 + r.Int64N(400*86_400_000))
	case 3, 4:
		turn := g.pick64(951_868_800_000, 1_709_251_200_000, 1_798_761_600_000, 1_835_481_600_000, 4_107_542_400_000,
			253_402_300_800_000)
		return core.Time(turn - 60_000 - r.Int64N(60_000))
	}
	return core.Time(300_000_000_000_000 + r.Int64N(86_400_000))
}

// mergeForward draws the record's ask to merge a base forward onto head: landed already, asked after
// earlier merges of the same work landed, or asked alone.
func (g *stepGen) mergeForward(head string) workflow.MergeForward {
	r := g.r
	other := g.pick("h0", "h1", "h3")
	mf := workflow.MergeForward{Head: head, Base: "main", Role: g.pick("", workflow.Implementer, workflow.Merger, workflow.Tester),
		Phase: workflow.Phase(g.pick(string(workflow.Implementing), string(workflow.Testing), string(workflow.Reviewing), string(workflow.Merging))),
		Own:   r.IntN(3) == 0, Withdrawn: r.IntN(8) == 0}
	switch r.IntN(3) {
	case 0:
		mf.Head, mf.Landed = other, head
	case 1:
		mf.Earlier = []workflow.LandedMergeForward{{Head: other, Landed: head}}
	}
	return mf
}

func (g *stepGen) decision(head string) workflow.ReviewDecision {
	r := g.r
	var d workflow.ReviewDecision
	switch r.IntN(7) {
	case 1:
		d = workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: head, Body: g.pick("fix it", "fix the é")}
	case 2, 3:
		d = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: head}
	case 4:
		d = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: head, Person: true}
	case 5:
		d = workflow.ReviewDecision{Refused: "a review the daemon did not submit"}
	case 6:
		d = workflow.ReviewDecision{Deferred: workflow.DeferredStuck{Repo: genRepo, Number: 42, Head: head, Record: "rec-review", Version: 1}}
	}
	if r.IntN(5) == 0 {
		d.ToldHead, d.ToldState = head, workflow.MergeStateBlocked
		if r.IntN(2) == 0 {
			d.Told = []workflow.StuckTold{{Hold: "review-requested"}}
		}
	}
	return d
}

// reviewRound draws the pull request a round is judged on with every fact the round reads and, at
// times, an open ask to merge its head forward.
func (g *stepGen) reviewRound() {
	r := g.r
	pr := &g.s.PullRequest
	if pr.State == "" || r.IntN(4) != 0 {
		pr.State, pr.MergedIntoIssueBase = workflow.PullRequestOpen, false
	}
	if pr.Head == "" {
		pr.Head, pr.Repo, pr.Number = g.head(), genRepo, 42
	}
	g.mergeState(pr)
	if r.IntN(2) == 0 {
		pr.MergeForward = workflow.MergeForward{Head: pr.Head, Base: "main"}
		if r.IntN(2) == 0 {
			// Earlier merges of this work landed: a report at the head one replaced is refused.
			pr.MergeForward.Earlier = []workflow.LandedMergeForward{{Head: "h0", Landed: pr.Head}}
		}
	}
	if r.IntN(2) == 0 {
		pr.ConflictingHead = pr.Head
		if r.IntN(3) != 0 {
			pr.MergeForward = workflow.MergeForward{}
		}
	}
	g.s.OutOfWorkflow = r.IntN(2) == 0
}

// reviewDecisions gives the reviewer's row of a task at reviewing a decision of the pull request's
// head: an approval the round may move on, or a request for changes it returns.
func (g *stepGen) reviewDecisions() {
	r := g.r
	for _, t := range g.s.Tasks {
		if t.State != workflow.TaskRunning || t.At < 1 || t.Line[t.At-1].Phase != workflow.Reviewing {
			continue
		}
		row := g.row(t.ID, t.At, t.Line[t.At-1].Role)
		switch r.IntN(4) {
		case 0, 1:
			row.Decision = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: g.s.PullRequest.Head}
			switch pr := &g.s.PullRequest; r.IntN(4) {
			case 0:
				// GitHub reports the approved head as one it will not merge from, which the round tells.
				pr.State, pr.MergeState, pr.Checks, pr.ConflictRead, pr.ConflictingHead, pr.Pushes =
					workflow.PullRequestOpen, g.pick("behind", "dirty"), genChecks, "", "", nil
			default:
				g.holdingMergeState(pr)
			}
		case 2:
			row.Decision = workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: g.s.PullRequest.Head, Body: "fix it"}
		}
		g.putRow(row)
	}
}

// reviewStepLine is an implementation, then a step of the plan's type review, then a check.
func (g *stepGen) reviewStepLine() []workflow.LineStep {
	role := g.pick(genAuditor, genCritic)
	if g.r.IntN(2) == 0 {
		g.s.PullRequest.Head = g.pick(genHexA, genHexB, genHexC)
		if g.s.PullRequest.MergeForward.Head != "" {
			g.s.PullRequest.MergeForward.Head = g.s.PullRequest.Head
		}
	}
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true,
			Type: workflow.TypeImplementation},
		{Phase: workflow.StepPhase, Role: role, Claim: genClaim(role), Type: workflow.TypeReview},
		{Phase: workflow.StepPhase, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Type: workflow.TypeTesting},
	}
	if g.r.IntN(2) == 0 {
		line = append(line, workflow.LineStep{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
			workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)})
	}
	return line
}

func (g *stepGen) linked() {
	r := g.r
	for i := range r.IntN(3) {
		head := g.pick("l1", "l2")
		pr := workflow.PullRequest{Head: head, Repo: "o/r", Number: int64(9 + i),
			State:    g.pick(workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestMerged, workflow.PullRequestClosed),
			Decision: g.decision(g.pick(head, head, "l0"))}
		g.mergeState(&pr)
		if r.IntN(3) == 0 {
			pr.Decision = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: head}
			g.holdingMergeState(&pr)
		}
		// The second linked pull request of a seed is a draft where open, so the comparison holds both
		// sides to the round's rule for a linked draft without drawing again from r (a draw here moves
		// every later value of the seed).
		pr.Draft = pr.State == workflow.PullRequestOpen && i == 1
		g.s.Linked = append(g.s.Linked, pr)
	}
}

// receipts keeps the merger's completions an earlier generation, or this one, took: most often where
// a task waits in verifying, whose merger's completion sent again its receipt answers.
func (g *stepGen) receipts() {
	r := g.r
	verifying := slices.ContainsFunc(g.s.Tasks, func(t workflow.Task) bool { return t.State == workflow.TaskVerifying })
	if !(verifying && r.IntN(3) != 0) && r.IntN(3) != 0 {
		return
	}
	for range 1 + r.IntN(2) {
		g.s.Receipts = append(g.s.Receipts, workflow.MergerReceipt{Claim: genClaim(workflow.Merger), Commit: g.pick("m1", "m2"),
			Generation: max(1, g.s.Generation-r.Int64N(2)), Entry: 1 + r.Int64N(2)})
	}
	slices.SortFunc(g.s.Receipts, func(x, y workflow.MergerReceipt) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Commit, y.Commit), cmp.Compare(x.Generation, y.Generation),
			cmp.Compare(x.Entry, y.Entry))
	})
	g.s.Receipts = slices.CompactFunc(g.s.Receipts, func(x, y workflow.MergerReceipt) bool { return x == y })
}

// ownersRetroLine is a review step and the retro and merge, with no step that implements, so the
// issue's own architect works the retro.
func (g *stepGen) ownersRetroLine() []workflow.LineStep {
	return []workflow.LineStep{
		{Phase: workflow.StepPhase, Role: genAuditor, Claim: genClaim(genAuditor), Type: workflow.TypeReview},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
	}
}

func (g *stepGen) line() []workflow.LineStep {
	r := g.r
	switch r.IntN(8) {
	case 0, 1:
		return genDefaultLine(r.IntN(2) == 0)
	case 2:
		return g.ownersRetroLine()
	case 3:
		return []workflow.LineStep{
			{Phase: workflow.StepPhase, Role: genAuditor, Claim: genClaim(genAuditor), Type: workflow.TypeReview},
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true,
				Type: workflow.TypeImplementation},
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Type: workflow.TypeTesting},
		}
	}
	var line []workflow.LineStep
	for range 1 + r.IntN(4) {
		l := genSteps[r.IntN(len(genSteps))]
		l.Claim = genClaim(l.Role)
		if r.IntN(6) == 0 {
			l.Claim = "legion-infra-LEG-7-" + l.Role
		}
		l.Attests = g.s.Attests && (l.Type == workflow.TypeTesting || l.Type == workflow.TypeReview) && r.IntN(4) != 0
		line = append(line, l)
	}
	if r.IntN(3) == 0 {
		line = append(line, workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Type: "acceptance", Owner: true})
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
	t.OwnersRetro = !genImplements(*t) && r.IntN(4) != 0
	t.State = workflow.TaskRunning
	retro := slices.IndexFunc(t.Line, func(l workflow.LineStep) bool { return l.Phase == workflow.Retro })
	switch k := r.IntN(20); {
	case g.place > 0 && k < 16:
		t.At = min(g.place, n)
	case g.beforeRetro && retro > 0 && k < 16:
		t.At = int64(retro)
	case g.verifying && t.Line[n-1].Phase == workflow.Merging && k < 16:
		t.At, t.State = n, workflow.TaskVerifying
	case k < 1:
		t.At = 0
	case k < 3 && t.Line[n-1].Phase == workflow.Merging:
		t.At, t.State = n, workflow.TaskVerifying
	case k < 4:
		t.At, t.State = n, workflow.TaskDone
	case k < 5:
		t.At, t.State = steps[r.IntN(len(steps))], workflow.TaskPassed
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
			if r.IntN(4) == 0 || g.place == 0 && r.IntN(3) == 0 {
				g.complete(t, peak, true)
			} else if i, ok := genLatest(g.s.Runs, t.ID, peak, t.Line[peak-1].Role); ok && g.s.Runs[i].Given && peak > t.At {
				// Moved back with no report of the peak's run, whose task stays owed until its place is
				// entered again.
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
	case workflow.TaskRunning:
		if t.At < 1 {
			return
		}
		step := t.Line[t.At-1]
		if step.Phase == workflow.Reviewing {
			row := g.row(t.ID, t.At, step.Role)
			head := g.s.PullRequest.Head
			if head == "" || r.IntN(4) == 0 {
				head = g.head()
			}
			row.Decision = g.decision(head)
			if r.IntN(3) == 0 {
				row.Commit, row.Record, row.Version = head, "rec-review", 1
			}
			g.putRow(row)
		}
		if r.IntN(12) == 0 {
			if i, ok := genLatest(g.s.Runs, t.ID, t.At, step.Role); ok {
				g.s.Runs[i].Given = false
			}
		}
	}
}

func (g *stepGen) claimAt(t *workflow.Task, place int64) string {
	step := t.Line[place-1]
	if step.Phase == workflow.Retro && t.OwnersRetro {
		return g.s.OwnArchitect
	}
	return step.Claim
}

func (g *stepGen) enter(t *workflow.Task, place int64, movedBack bool) {
	step := t.Line[place-1]
	claim := g.claimAt(t, place)
	if step.Phase == workflow.Accepting {
		accept := workflow.Run{Task: t.ID, Place: place, Role: step.Role, Claim: claim}
		if i, ok := genLatest(g.s.Runs, t.ID, place, step.Role); ok {
			g.s.Runs[i] = accept
		} else {
			g.s.Runs = append(g.s.Runs, accept)
		}
		return
	}
	g.high[step.Role]++
	entry := g.high[step.Role]
	g.s.Runs = append(g.s.Runs, workflow.Run{Task: t.ID, Place: place, Role: step.Role, Claim: claim, Entry: entry,
		MovedBack: movedBack, Given: true, Phase: g.runPhase(step.Phase),
		ReviewType: step.Phase == workflow.StepPhase && step.Type == workflow.TypeReview && g.r.IntN(4) != 0})
	if row, ok := g.rowOf(t.ID, place, step.Role); ok {
		g.putRow(workflow.Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim, ReviewedHead: row.ReviewedHead,
			Reviews: row.Reviews})
	}
	g.last += 2
	g.owing[genRun{t.ID, place, step.Role, entry}] = g.last - 1
}

// runPhase is the phase a start records: its step's, none where the record predates the field, or
// another where a later version of the plan changed its step's phase after the start.
func (g *stepGen) runPhase(p workflow.Phase) workflow.Phase {
	switch g.r.IntN(10) {
	case 0:
		return ""
	case 1:
		return workflow.Phase(g.pick(string(workflow.Planning), string(workflow.Testing), string(workflow.Reviewing),
			string(workflow.StepPhase)))
	}
	return p
}

func (g *stepGen) owe(u workflow.Run) {
	g.s.Owed = append(g.s.Owed, workflow.Owed{Effect: g.owing[genRun{u.Task, u.Place, u.Role, u.Entry}], Claim: u.Claim,
		Task: u.Task, Place: u.Place, Role: u.Role, Entry: u.Entry})
}

// complete writes the row a taken report of place left, and what its run proves it reviewed. The
// owner's acceptance is its sign-off: the loader presents that sign-off as the acceptance step's
// completed row, read from the sign-off record at each load, so the settle of the attestations sees
// the step's work stand (attest.go:850-855).
func (g *stepGen) complete(t *workflow.Task, place int64, failed bool) {
	r := g.r
	step := t.Line[place-1]
	if step.Phase == workflow.Accepting {
		row := g.row(t.ID, place, step.Role)
		row.Claim, row.Completed, row.Commit = g.claimAt(t, place), g.tick(), g.head()
		g.putRow(row)
		g.s.MovedAt = row.Completed
		return
	}
	row := g.row(t.ID, place, step.Role)
	i, ran := genLatest(g.s.Runs, t.ID, place, step.Role)
	if ran {
		row.Claim = g.s.Runs[i].Claim
	}
	row.Commit = g.head()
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
	case workflow.Reviewing:
		row.Decision = g.decision(row.Commit)
	}
	if step.Type == workflow.TypeReview && step.Phase == workflow.StepPhase && r.IntN(2) == 0 {
		row.ReviewedHead = row.Commit
		if ran && r.IntN(2) == 0 {
			g.s.Runs[i].Reviewed = row.Commit
			if r.IntN(2) == 0 {
				row.Reviews = []workflow.ReviewRead{{Claim: row.Claim, Head: row.Commit, Entry: g.s.Runs[i].Entry}}
			}
		}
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

// tree draws the issue's place in its tree: open Dispatch children, issues beneath it still in the
// workflow, roots resting on its approval, a start the wait on its children holds, and a task held
// before its retro.
func (g *stepGen) tree() {
	r := g.r
	s := &g.s
	if r.IntN(3) != 0 {
		s.OpenChildren = append(s.OpenChildren, workflow.OpenChild{Key: "LEG-8", Status: "todo"})
	}
	if r.IntN(3) == 0 {
		s.OpenChildren = append(s.OpenChildren, workflow.OpenChild{Key: "LEG-9", Status: "backlog", Cycle: genTree})
	}
	if r.IntN(4) == 0 {
		s.Beneath = []string{"LEG-10"}
	}
	if r.IntN(2) == 0 {
		steps := []string{"spec"}
		if r.IntN(2) == 0 {
			steps = nil
		}
		s.Resting = []workflow.RestingRoot{{Key: "LEG-20", Steps: steps, Phase: workflow.Implementing}}
		if r.IntN(2) == 0 {
			s.Resting = append(s.Resting, workflow.RestingRoot{Key: "LEG-21", Steps: []string{"criteria", "spec"}, Phase: workflow.Planning})
		}
	}
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if t.State != workflow.TaskRunning || t.At < 1 {
			continue
		}
		step := t.Line[t.At-1]
		switch {
		case step.Phase == workflow.Retro && r.IntN(2) == 0:
			t.State = workflow.TaskHeldForChildren
			if r.IntN(2) == 0 {
				t.RetroHeldTold = []string{"SIGNOFF_CHILD_OPEN"}
			}
		case genIsStep(step) && len(s.Tasks) == 1 && int64(len(t.Line)) > t.At && t.Line[t.At].Phase != workflow.Retro && r.IntN(3) == 0:
			t.State = workflow.TaskAwaitingChildren
			var keys []string
			for _, child := range s.OpenChildren {
				keys = append(keys, child.Key)
			}
			s.ChildrenWait = workflow.ChildrenWait{Owner: t.ID, Start: step.Phase, Reason: "the tester completed testing", Since: g.at,
				Children: keys}
			s.ChildrenWaitedAt = g.at
		}
	}
	hold := ""
	switch {
	case len(s.Beneath) > 0:
		hold = "SIGNOFF_CHILD_IN_WORKFLOW"
	case len(s.Resting) > 0:
		hold = "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"
	case len(s.OpenChildren) > 0:
		hold = "SIGNOFF_CHILD_OPEN"
	}
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if t.State != workflow.TaskRunning || t.At < 1 {
			continue
		}
		if hold != "" && r.IntN(2) == 0 {
			t.RetroHeldTold = []string{hold}
		}
		if step := t.Line[t.At-1]; step.Phase == workflow.Reviewing && s.PullRequest.Head != "" && r.IntN(2) == 0 {
			row := g.row(t.ID, t.At, step.Role)
			row.Decision = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: s.PullRequest.Head}
			if s.PullRequest.MergeState == "" {
				s.PullRequest.MergeState = workflow.MergeStateClean
			}
			g.putRow(row)
		}
	}
	if s.ChildrenWaitedAt == 0 && r.IntN(3) == 0 {
		s.ChildrenWaitedAt = g.at
	}
	if s.ChildrenWaitedAt != 0 {
		for i := range s.Runs {
			s.Runs[i].BeforeWait = r.IntN(4) != 0
		}
	}
}

// attestingPlan draws a plan that attests its tasks' inputs: tasks a and b implement, c reads them at
// a step that attests them, d implements and needs a, and m implements, attests its own work and
// merges. Each stands where an attestation leaves it: passed at a head its read proved, running
// again, waiting for its join, its agent or its attestation.
func (g *stepGen) attestingPlan() []workflow.Task {
	r := g.r
	implementing := func(id, claim string) []workflow.LineStep {
		return []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: claim, Implements: true,
			Type: workflow.TypeImplementation}}
	}
	var tasks []workflow.Task
	add := func(t workflow.Task, entries ...int64) {
		for p := int64(1); p <= t.At; p++ {
			step := t.Line[p-1]
			for _, e := range entries {
				g.high[step.Role] = max(g.high[step.Role], e)
				g.s.Runs = append(g.s.Runs, workflow.Run{Task: t.ID, Place: p, Role: step.Role, Claim: step.Claim, Entry: e,
					MovedBack: e > entries[0], Given: true, Phase: g.runPhase(step.Phase)})
				g.last += 2
				g.owing[genRun{t.ID, p, step.Role, e}] = g.last - 1
			}
		}
		tasks = append(tasks, t)
	}
	implemented := func(id, claim string, entry int64) {
		head := id + "1"
		t := workflow.Task{ID: id, Line: implementing(id, claim), At: 1, State: workflow.TaskPassed, PassedHead: head, JoinedHead: head,
			PullState: workflow.PullRequestOpen, PullHead: head}
		// A read of the head, where one stands, compared the inputs the task needs now (none): the loader
		// names them from the record's read:<task> digest.
		if r.IntN(4) != 0 {
			t.JoinedInputs, t.ReadComparedKnown = []workflow.Input{{Key: "head:" + id, Head: head}}, true
		}
		if r.IntN(3) != 0 {
			t.PullMergeForward = workflow.MergeForward{Head: head, Base: "main", Withdrawn: r.IntN(4) == 0}
		}
		switch r.IntN(5) {
		case 0:
			t.State, t.Pass = workflow.TaskRunning, 1
			add(t, entry, entry+10)
			return
		case 1:
			t.State = workflow.TaskDone
		}
		add(t, entry)
		g.s.Rows = append(g.s.Rows, workflow.Row{Task: id, Place: 1, Role: workflow.Implementer, Claim: claim, Commit: head,
			Record: "rec-" + id, Version: 1, Report: `{"head":"` + head + `"}`, Session: "s-" + id, Completed: g.tick()})
	}
	implemented("a", "LEG-7/impl-a", 1)
	inputs := []string{"a"}
	if r.IntN(2) == 0 {
		implemented("b", "LEG-7/impl-b", 2)
		inputs = append(inputs, "b")
	}
	if r.IntN(4) != 0 {
		phase, role := workflow.Testing, workflow.Tester
		if r.IntN(3) != 0 {
			phase, role = workflow.Reviewing, workflow.Reviewer
		}
		// Now and then c reads no task, so its step attests nothing: a fail of it runs its step again
		// (returnPlace).
		needs := inputs
		if r.IntN(6) == 0 {
			needs = nil
		}
		c := workflow.Task{ID: "c", At: 1, State: workflow.TaskRunning, Needs: needs, JoinAttempt: 1, JoinedHead: "c1",
			PullState: workflow.PullRequestOpen, PullHead: "c1",
			Line: []workflow.LineStep{{Phase: phase, Role: role, Claim: genClaim(role), Attests: true, Type: workflow.TypeTesting}}}
		if phase == workflow.Reviewing {
			c.Line[0].Type = workflow.TypeReview
		}
		for _, id := range needs {
			head := id + "1"
			if r.IntN(3) == 0 {
				head = id + "0"
			}
			c.JoinedInputs = append(c.JoinedInputs, workflow.Input{Key: id, Head: head})
		}
		c.Wait = g.pick("", "", "", "", "", workflow.WaitJoin, workflow.WaitAgent, workflow.WaitAttestation,
			workflow.WaitVerifying)
		// A late review: the reviewer's request for changes at c1 already failed the first input and
		// returned its work, and the reviewer has not completed yet.
		late := phase == workflow.Reviewing && r.IntN(2) == 0
		if late {
			c.Wait = workflow.WaitAttestation
		}
		add(c, 1)
		switch {
		case late:
			g.s.Evidence = append(g.s.Evidence, workflow.Attestation{Task: inputs[0], Attester: "c", Position: 1, Entry: 1, Attempt: 1,
				SourceHead: inputs[0] + "1", ReadHead: "c1", Verdict: workflow.VerdictFail})
		case r.IntN(2) == 0:
			for _, id := range inputs {
				g.s.Evidence = append(g.s.Evidence, workflow.Attestation{Task: id, Attester: "c", Position: 1, Entry: 1, Attempt: 1,
					SourceHead: id + "1", ReadHead: "c1", Verdict: g.pick(workflow.VerdictPass, workflow.VerdictFail, workflow.VerdictRead)})
			}
		}
		if phase == workflow.Reviewing {
			d := g.decision("c1")
			switch {
			case late || r.IntN(3) == 0:
				d = workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "c1", Body: "fix a"}
			case r.IntN(2) == 0:
				d = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "c1"}
			}
			g.s.Rows = append(g.s.Rows, workflow.Row{Task: "c", Place: 1, Role: role, Decision: d})
			if i := len(tasks) - 1; d.State == workflow.DecisionApproved && r.IntN(4) != 0 {
				tasks[i].Wait = ""
			}
		}
	}
	if r.IntN(3) == 0 {
		add(workflow.Task{ID: "d", Line: implementing("d", "LEG-7/impl-d"), At: 1, State: workflow.TaskRunning, Needs: []string{"a"}}, 3)
	}
	if len(tasks) < 3 || r.IntN(3) == 0 {
		m := workflow.Task{ID: "m", At: 2, State: workflow.TaskRunning, PassedHead: "m1", JoinedHead: "m1",
			PullState: workflow.PullRequestOpen, PullHead: "m1", Line: []workflow.LineStep{
				{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true, Type: workflow.TypeImplementation},
				{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Attests: true, Type: workflow.TypeTesting},
				{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
				{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
			}}
		if r.IntN(3) != 0 {
			m.JoinedInputs, m.ReadComparedKnown = []workflow.Input{{Key: "head:m", Head: "m1"}}, true
		}
		add(m, 4)
		g.s.Rows = append(g.s.Rows, workflow.Row{Task: "m", Place: 1, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer),
			Commit: "m1", Record: "rec-m", Version: 1, Report: `{"head":"m1"}`, Session: "s-m", Completed: g.tick()})
	}
	g.s.MovedAt = g.at
	return tasks
}

func (g *stepGen) event() workflow.Event {
	r := g.r
	g.at += core.Time(1 + r.IntN(30))
	switch r.IntN(40) {
	case 0, 1:
		g.at += 2_000_000
	case 2:
		g.at += 86_400_000
	case 3:
		g.at += 366 * 86_400_000
	}
	pulls := 18
	if g.held {
		pulls = 26
	}
	switch k := r.IntN(100); {
	case k < 7:
		return workflow.NewDelivered(g.at, g.effect())
	case k < 12:
		return g.workPoint()
	case k < pulls:
		return g.pullRequestEvent()
	case k < pulls+11 || g.merger && k < pulls+20:
		return workflow.NewReport(g.at, g.noRun())
	}
	return workflow.NewReport(g.at, g.report())
}

func (g *stepGen) effect() core.EffectID {
	r := g.r
	// Now and then the delivery of a task already delivered (R9: a result repeated).
	if len(g.closed) > 0 && r.IntN(4) == 0 {
		return core.EffectID(g.closed[r.IntN(len(g.closed))].Episode)
	}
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

// workPoint names the wait of a task still owed, one an earlier event closed (R9: a result late), a
// kind this core no longer opens, or a wait this core never opened.
func (g *stepGen) workPoint() workflow.Event {
	r, s := g.r, g.s
	if len(g.closed) > 0 && r.IntN(4) == 0 {
		c := g.closed[r.IntN(len(g.closed))]
		return workflow.NewWorkPoint(g.at, workflow.ObligationStep, c.Subject, c.Episode)
	}
	switch k := r.IntN(4); {
	case k < 2 && len(s.Owed) > 0:
		o := s.Owed[r.IntN(len(s.Owed))]
		return workflow.NewWorkPoint(g.at, workflow.ObligationStep,
			fmt.Sprintf("%s/%s/%d/%s/%d", s.Issue, o.Task, o.Place, o.Role, o.Entry), int64(o.Effect))
	case k < 3:
		// The notice kind, which this core no longer opens (NoStop), names a wait it never opened.
		return workflow.NewWorkPoint(g.at, "notice", "workflow:"+s.Issue+"/"+s.Tasks[r.IntN(len(s.Tasks))].ID,
			int64(s.LastEffect))
	}
	return workflow.NewWorkPoint(g.at, "start", "LEG-9/x", int64(s.LastEffect)+7)
}

// pullRequestEvent draws an opened, a reopen or a synchronize of a pull request, mostly of a task
// whose implementer completed and is held at implementing, at the commit that completion reported;
// now and then of another pull request (another number). Whether it is the task's own is the core's
// judgement (State.OwnsPullRequest).
func (g *stepGen) pullRequestEvent() workflow.Event {
	r, s := g.r, g.s
	t := s.Tasks[r.IntN(len(s.Tasks))]
	commit := ""
	for _, u := range s.Tasks {
		place := slices.IndexFunc(u.Line, func(l workflow.LineStep) bool { return l.Role == workflow.Implementer }) + 1
		if place == 0 {
			continue
		}
		if row, ok := g.rowOf(u.ID, int64(place), workflow.Implementer); ok && row.Commit != "" && r.IntN(3) != 0 {
			t, commit = u, row.Commit
			break
		}
	}
	pr := s.PullRequest
	if pr.State == "" {
		pr = workflow.PullRequest{Repo: genRepo, Number: 42, Branch: "legion/LEG-7"}
	}
	pr.Task, pr.Head, pr.Pushes = t.ID, g.head(), nil
	if commit != "" && r.IntN(2) == 0 {
		pr.Head = commit
	}
	pr.State = g.pick(workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestOpen, workflow.PullRequestMerged,
		workflow.PullRequestClosed)
	pr.MergedIntoIssueBase = pr.State == workflow.PullRequestMerged && r.IntN(3) == 0
	if r.IntN(5) == 0 {
		pr.Number++
	}
	return workflow.NewPullRequest(g.at, workflow.PullRequestEvent{Task: t.ID, PullRequest: pr, Tells: r.IntN(3) != 0})
}

// noRun is a report from a claim that serves no run: mostly the merger's completion sent again at a
// commit a receipt may hold.
func (g *stepGen) noRun() workflow.Report {
	r, s := g.r, g.s
	rep := workflow.Report{Key: g.key(), Claim: genClaim(workflow.Merger), Role: workflow.Merger, Generation: s.Generation,
		Commit: g.pick("m1", "m2"), Summary: "merged", ClaimHolds: "this claim holds no task at all"}
	if len(s.Receipts) > 0 && r.IntN(3) != 0 {
		receipt := s.Receipts[r.IntN(len(s.Receipts))]
		rep.Claim, rep.Commit = receipt.Claim, receipt.Commit
	}
	t := s.Tasks[r.IntN(len(s.Tasks))]
	for _, u := range s.Tasks {
		if u.State == workflow.TaskVerifying && r.IntN(4) != 0 {
			t = u
		}
	}
	rep.Task = t.ID
	if r.IntN(5) == 0 {
		rep.Role, rep.Claim = workflow.Tester, genClaim(workflow.Tester)
	}
	return rep
}

// report draws a report that the phase of its place takes, by the run there: mostly of a task the
// report moves on, at the place it stands at, else of another running task, or of any task at its
// place or at a place one of its runs left behind. One time in four it then breaks one field.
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
	if r.IntN(6) == 0 {
		if rep, ok := g.leftReport(); ok {
			return rep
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
	rep := workflow.Report{Key: g.key(), Claim: g.claimAt(&t, place), Role: step.Role, Task: t.ID, Generation: s.Generation,
		Serving: s.Generation, Summary: genSummaries[r.IntN(len(genSummaries))], Place: place}
	if i, ok := genLatest(s.Runs, t.ID, place, step.Role); ok {
		rep.Claim, rep.Entry = s.Runs[i].Claim, s.Runs[i].Entry
	}
	rep.Commit = g.head()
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
			rep.GitHubUnread, rep.Commit = true, g.head()
		}
	}
	if mf := s.PullRequest.MergeForward; mf.Head != "" && r.IntN(3) == 0 {
		rep.Commit = g.pick(mf.Head, "h0", "")
		if len(mf.Earlier) > 0 {
			rep.Commit = g.pick(rep.Commit, mf.Earlier[0].Head)
		}
	}
	if s.Attests {
		g.attesting(&rep, t, place)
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

// leftReport is a report of a run a move left behind: the latest run of its place, given, of a task
// that no longer stands there, whose row its report has not completed.
func (g *stepGen) leftReport() (workflow.Report, bool) {
	s := g.s
	var left []workflow.Run
	for _, u := range s.Runs {
		t, ok := genTask(s.Tasks, u.Task)
		if !ok || !u.Given || u.BeforeWait || u.Place == t.At && t.State == workflow.TaskRunning {
			continue
		}
		if i, latest := genLatest(s.Runs, u.Task, u.Place, u.Role); !latest || s.Runs[i].Entry != u.Entry {
			continue
		}
		if row, ok := g.rowOf(u.Task, u.Place, u.Role); ok && row.Completed != 0 {
			continue
		}
		left = append(left, u)
	}
	if len(left) == 0 {
		return workflow.Report{}, false
	}
	u := left[g.r.IntN(len(left))]
	t, _ := genTask(s.Tasks, u.Task)
	step := t.Line[u.Place-1]
	rep := workflow.Report{Key: g.key(), Claim: u.Claim, Role: u.Role, Task: u.Task, Generation: s.Generation, Serving: s.Generation,
		Entry: u.Entry, Commit: g.head(), Summary: "left behind", Place: u.Place}
	if step.Phase == workflow.Testing || step.Phase == workflow.StepPhase {
		rep.Verdict = workflow.VerdictPass
	}
	if genWriter(step.Phase) == u.Role {
		g.written(&rep)
	}
	return rep, true
}

// attesting draws what a report on an attesting plan names: the head its step stands on, the inputs
// it fails, and the route's ancestry read of that head, mostly the one the step must have read.
func (g *stepGen) attesting(rep *workflow.Report, t workflow.Task, place int64) {
	r := g.r
	switch {
	case t.Line[place-1].Phase == workflow.Implementing && r.IntN(2) == 0:
		rep.Commit = t.ID + g.pick("1", "2")
	case t.PullHead != "" && r.IntN(2) == 0:
		rep.Commit = t.PullHead
	case t.JoinedHead != "" && r.IntN(2) == 0:
		rep.Commit = t.JoinedHead
	}
	if !genImplements(t) && len(t.Needs) > 0 && rep.Verdict == workflow.VerdictPass && r.IntN(2) == 0 {
		rep.Verdict = workflow.VerdictFail
	}
	if rep.Role == workflow.Reviewer {
		rep.Verdict = ""
	}
	inputs := slices.Clone(t.Needs)
	if genImplements(t) || len(inputs) == 0 {
		inputs = []string{t.ID}
	}
	approved := false
	if row, ok := g.rowOf(t.ID, place, workflow.Reviewer); ok {
		approved = row.Decision.State == workflow.DecisionApproved
	}
	if rep.Verdict == workflow.VerdictFail || rep.Role == workflow.Reviewer && !(approved && r.IntN(3) != 0) || r.IntN(6) == 0 {
		switch r.IntN(6) {
		case 0, 1:
			rep.FailedTasks = inputs[:1]
		case 2:
			rep.FailedTasks = inputs
		case 3:
			rep.FailedTasks = []string{"z"}
		case 4:
			rep.FailedTasks = []string{inputs[0], inputs[0]}
		}
	}
	if r.IntN(5) == 0 {
		return
	}
	read := workflow.AttestationRead{Task: t.ID, Position: place, Entry: rep.Entry, Attempt: t.JoinAttempt, Head: rep.Commit,
		Inputs: g.expected(t, place)}
	switch r.IntN(8) {
	case 0:
		read.Attempt++
	case 1:
		read.Inputs = nil
	}
	rep.Read = read
}

// expected is the heads a completion of t's step at place must have read, as the generator reads its
// own plans: the join that started an implementation's work, but the keys of what was read of it
// (attestation:, head: and read:), and its own passed head, or each need's passed head and the work
// joined beyond it.
func (g *stepGen) expected(t workflow.Task, place int64) []workflow.Input {
	var inputs []workflow.Input
	if genImplements(t) {
		for _, in := range t.JoinedInputs {
			if !strings.HasPrefix(in.Key, "attestation:") && !strings.HasPrefix(in.Key, "head:") &&
				!strings.HasPrefix(in.Key, "read:") {
				inputs = genPutInput(inputs, in.Key, in.Head)
			}
		}
		if t.Line[place-1].Attests && t.PassedHead != "" {
			inputs = genPutInput(inputs, t.ID, t.PassedHead)
		}
		return inputs
	}
	for _, id := range t.Needs {
		need, ok := genTask(g.s.Tasks, id)
		if !ok {
			continue
		}
		inputs = genPutInput(inputs, id, need.PassedHead)
		if need.JoinedHead != "" && need.JoinedHead != need.PassedHead {
			inputs = genPutInput(inputs, "work:"+id, need.JoinedHead)
		}
	}
	return inputs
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
		return row.Decision.State == workflow.DecisionChangesRequested ||
			row.Decision.State == workflow.DecisionApproved && row.Decision.Head == pr.Head
	}
	return true
}

func (g *stepGen) written(rep *workflow.Report) {
	r := g.r
	rep.Body = genBodies[r.IntN(len(genBodies))]
	rep.Record, rep.Version, rep.Session = "rec-"+rep.Key, 1+r.Int64N(3), "s-"+rep.Role
}

// mutate breaks one field of rep, each case aimed at a rule of doc.go.
func (g *stepGen) mutate(rep *workflow.Report, places int64) {
	r := g.r
	switch r.IntN(15) {
	case 0:
		if r.IntN(2) == 0 {
			rep.Serving--
		} else {
			rep.Generation++
		}
	case 1:
		rep.Role, rep.Claim = workflow.Architect, genOwner
	case 2:
		rep.Task = "z"
	case 3:
		rep.Claim += "-2"
	case 4:
		rep.Claim = ""
	case 5:
		rep.Entry++
	case 6, 7:
		rep.Entry = max(rep.Entry-1, 0)
		if rep.Entry > 1 {
			rep.Entry = 1 + r.Int64N(rep.Entry)
		}
	case 8:
		if rep.Body == "" {
			g.written(rep)
		} else {
			rep.Body, rep.Record, rep.Version, rep.Session = "", "", 0, ""
		}
	case 9:
		if rep.Rating != 0 {
			rep.Rating, rep.Reason = 0, ""
		} else {
			rep.Rating, rep.Reason = 3, "fit"
		}
	case 10:
		rep.Commit = ""
	case 11:
		rep.Verdict, rep.ReturnTo = workflow.VerdictFail, 1+r.Int64N(places+1)
		if r.IntN(3) == 0 {
			rep.ReturnTo = -1 - r.Int64N(2)
		}
	case 12:
		rep.Task, rep.OwnClaim, rep.Place = "", r.IntN(2) == 0, 0
		if r.IntN(2) == 0 {
			rep.Claim = ""
		}
	case 13:
		rep.Serving, rep.ClaimHolds = 0, "the task this claim holds is another phase's"
	case 14:
		g.placeless(rep)
	}
}

// placeless makes rep the report of a run whose role rep's task gives no place: the entry Go reads
// is then that role's latest on the issue.
func (g *stepGen) placeless(rep *workflow.Report) {
	t, ok := genTask(g.s.Tasks, rep.Task)
	if !ok {
		return
	}
	var runs []workflow.Run
	for _, u := range g.s.Runs {
		if !slices.ContainsFunc(t.Line, func(l workflow.LineStep) bool { return l.Role == u.Role }) {
			runs = append(runs, u)
		}
	}
	if len(runs) == 0 {
		return
	}
	u := runs[g.r.IntN(len(runs))]
	rep.Role, rep.Claim, rep.Entry, rep.Verdict, rep.ReturnTo = u.Role, u.Claim, u.Entry, "", 0
	if g.r.IntN(2) == 0 {
		rep.Entry = 0
	}
}

// stepRules are what the fixed seeds must reach, as Go answers them: every refusal code, every effect
// kind and its words, the outcomes of doc.go's rules and each group's taken paths. A rule no seed
// reaches is a rule the copy is not compared on.
var stepRules = []string{
	"refuse INVALID_RETURN_TO",
	"refuse HANDOFF_ALREADY_RECORDED", "refuse HANDOFF_NO_RUN", "refuse HANDOFF_STALE_GENERATION",
	"refuse ACCEPTANCE_IS_SIGN_OFF", "refuse HANDOFF_NOT_CURRENT_PHASE", "refuse HANDOFF_NOT_THE_STEPS_WORKER",
	"refuse HANDOFF_RUN_SUPERSEDED", "refuse HANDOFF_NOT_CURRENT_STEP",
	"refuse HANDOFF_STALE_ENTRY", "refuse TREE_LINGERING", "refuse RETURN_REFUSED",
	"refuse HANDOFF_HEAD_MERGED_FORWARD", "refuse FAILED_TASKS_UNEXPECTED", "refuse FAILED_TASKS_NEED_FAILURE",
	"refuse FAILED_TASK_INVALID", "refuse FAILED_TASKS_REQUIRED", "refuse FAILED_TASKS_NEED_REJECTION",
	"refuse ATTESTATION_WAITING", "refuse ATTESTATION_INPUT_RUNNING", "refuse ATTESTATION_STALE_READ",
	"refuse ATTESTATION_OLD_HEAD", "refuse HANDOFF_REPORT_REQUIRED", "refuse HANDOFF_REPORT_UNEXPECTED",
	"refuse SIGNOFF_OUTSIDE_ACCEPTING", "refuse SIGNOFF_CHILD_OPEN", "refuse TASK_NOT_AT_PHASE", "the sign-off event moves its task",
	"refuse BACKWARD_REFUSED", "refuse BACKWARD_STALE_GENERATION", "refuse BACKWARD_STALE_ENTRY", "refuse PHASE_NOT_RESTARTED",
	"refuse HELD_FOR_CHILDREN",
	"retry enters a step no run entered", "fresh retry enters a step no run entered",
	"lost worker owed again under its limit", "lost worker stopped at its limit by its run's earlier points",
	"lost worker stopped at its limit, its points older than the hour counted",
	"retry holds its start for open children", "move back held for open children names its reason",
	"move back held for open children posts no reason",
	"effect owe_task", "effect owe_entry", "effect notice", "effect refuse", "effect open", "effect close",
	"effect moot", "effect end_step", "effect report_step", "effect rate_retro", "effect role_message",
	"effect judge_close", "effect read_merge_state", "effect tell", "effect late_review", "effect read_attestations",
	"effect join", "effect await_children", "effect await_agent", "effect take_merge", "effect tell_close_holds",
	"effect carry_defects", "effect post", "effect read_forward",
	"notice phase-finished", "notice pull-request-missing",
	"notice review-stuck", "notice retro-held", "notice awaiting-children", "notice worker-restarts-stopped",
	"open step", "close delivered", "close advanced", "moot entry_superseded", "moot run_end",
	"open start", "close started", "agent available of a ready waiter",
	"start work point of a ready waiter", "start work point of a busy waiter", "start owed from its agent wait",
	"taken, task at planning", "taken, task at implementing", "taken, task at testing", "taken, task at reviewing",
	"taken, task at step", "taken, task at retro", "taken, task at merging", "taken, task at verifying",
	"taken, task done", "taken, merger no longer owed", "taken, task moved into accepting", "return",
	"an accepting task moves on after its sign-off", "the settle's sign-off pass moves a task on a plan that does not attest",
	"return to the step the fail names", "a fail with no step to return to runs its step again",
	"stale entry owed again", "stale entry refused while owed",
	"delivered of no owed task", "work point of an owed task",
	"work point of no owed task",
	"attestation evidence kept", "pass records its head", "task waits for attestation", "task done by its attestation",
	"input returned with its failure",
	"return carries the round's reason", "linked decisions cleared",
	"review step keeps its reviewed head", "review history filed",
	"merger receipt kept", "no run, the completion recorded in an earlier generation",
	"pull request event moves a held completion on", "pull request event tells another head",
	"pull request event of another pull request", "pull request event changes nothing more",
	"pull request event at the held completion's commit moves nothing in a lingering tree",
	"task held before its retro", "retro hold told already", "owner's retro owed to its own architect",
	"retro held under a resting root with no steps",
	"report of a run whose start recorded another phase", "report of a role its task gives no place",
	"review step completed at a commit of more than 40 hex characters",
	"reviewer's completion at the conflicting head, out of the workflow",
	"stuck round told for GitHub's null mergeable", "stuck round told for review requests",
	"stuck round told on a linked pull request", "reviewer's approval attests its inputs",
	"merged-forward refusal while the head's own ask holds the reporter",
	"null-mergeable stuck words naming a day after 1970-01-01", "null-mergeable stuck words naming a day before 1970-01-01",
	"null-mergeable stuck words naming a year before year 1", "null-mergeable stuck words naming a year after 9999",
	"a merger's repeat refused already recorded by its receipt", "no receipt refusal of a merger's report that serves a run",
	"busy entry into a retro with a nonempty told record", "agent available while a child of the waiting task is open",
	"taken failing report for a task waiting for attestation",
	"settle moves a task waiting for attestation on", "settle ends a run that is over",
	"settle keeps a task whose row has not completed waiting", "settle keeps a task with no row waiting",
	"settle releases a retro held for children", "settle carries an unqueued join",
	"settle before a start ends an earlier generation's run at its place",
	"settle before a start ends an open retro's run at its place",
	"lingering settle keeps a merge run that can still land", "lingering settle ends a merge run that cannot land",
	"hand-off withdraws a stale owed task", "hand-off the core already waits on opens nothing",
	"one run-end pass ends two runs of one place at generation 0",
	"one run-end pass ends two runs of one place at a nonzero generation",
	"settle before a relaunch keeps the owed start of the run it starts again",
	"settle before a relaunch at another role withdraws the run's owed start",
	"a failure that names only work on main is refused", "a merged input stands", "the merged gate takes the merge",
}

func isStartedClose(f workflow.Effect) bool {
	return f.Kind == workflow.EffectClose && f.Close.Kind == "start" && f.Close.Outcome == core.Started
}

// genStandingOnMain says whether t passed and its work is on main, by its own pull request merged to
// main or its passed head on main (the core's standsOnMain short of done).
func genStandingOnMain(t workflow.Task) bool {
	return t.State == workflow.TaskPassed &&
		(t.PullState == workflow.PullRequestMerged && !t.PullMergedIntoIssueBase || t.PassedHeadOnMain)
}

// genMergedInputStands says whether a step kept an input whose work stands on main where it would move
// one whose work does not: a taken failure names the input and leaves it as it was (revocable), or a
// task at its merge's gate moves on past it while it stands undone (inputDone).
func genMergedInputStands(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect,
	refused string) bool {
	if len(after.Tasks) != len(before.Tasks) {
		return false
	}
	for i, u := range before.Tasks {
		if !genStandingOnMain(u) {
			continue
		}
		if v := after.Tasks[i]; e.Kind == workflow.EventReport && refused == "" && len(effects) > 0 &&
			slices.Contains(e.Report.FailedTasks, u.ID) && v.State == u.State && v.At == u.At && v.Pass == u.Pass {
			return true
		}
		for j, t := range before.Tasks {
			if j != i && workflow.WaitsAtMergeGate(t) && after.Tasks[j].At > t.At {
				return true
			}
		}
	}
	return false
}

// reached records in seen each rule of stepRules an answer reaches, and in hits the count of each
// refusal code: a rule reached once is tested, and the count says how often the seeds reach it.
func reached(seen map[string]bool, hits map[string]int) func(workflow.State, workflow.Event, workflow.State, []workflow.Effect) {
	return func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect) {
		refused, refusedWords, owedAgain, toldRetro := "", "", false, false
		for _, f := range effects {
			seen["effect "+string(f.Kind)] = true
			switch f.Kind {
			case workflow.EffectRefuse:
				refused, refusedWords = f.Refuse.Code, f.Refuse.Words
				seen["refuse "+f.Refuse.Code] = true
				hits[f.Refuse.Code]++
			case workflow.EffectNotice:
				seen["notice "+f.Notice.Kind] = true
				toldRetro = toldRetro || f.Notice.Kind == workflow.NoticeRetroHeld
			case workflow.EffectOpen:
				seen["open "+f.Open.Kind] = true
			case workflow.EffectClose:
				seen["close "+string(f.Close.Outcome)] = true
			case workflow.EffectMoot:
				seen["moot "+string(f.Moot.By)] = true
			case workflow.EffectOweEntry:
				if f.Owe.Resent {
					seen["stale entry refused while owed"] = true
				}
				owedAgain = !f.Owe.Resent
			case workflow.EffectOweTask:
				if f.Owe.MovedBack {
					seen["return"] = true
					if e.Report.ReturnTo > 0 {
						seen["return to the step the fail names"] = true
					}
				}
				if f.Owe.Reason != "" {
					seen["return carries the round's reason"] = true
				}
				if f.Owe.Failed.Input != "" {
					seen["input returned with its failure"] = true
				}
				if f.Owe.Phase == workflow.Retro && f.Owe.Claim == before.OwnArchitect {
					seen["owner's retro owed to its own architect"] = true
				}
				if f.Owe.FromAgentWait {
					seen["start owed from its agent wait"] = true
				}
			case workflow.EffectEndStep:
				// A fail whose report names no step, with no step of the type implementation before it,
				// returns the work to the step itself (returnPlace).
				if f.Step.Result == workflow.ResultFailed && f.Step.ReturnedTo != 0 && f.Step.ReturnedTo == f.Step.Place {
					seen["a fail with no step to return to runs its step again"] = true
				}
			}
		}
		switch {
		case e.Kind == workflow.EventAgentAvailable && slices.ContainsFunc(effects, isStartedClose):
			seen["agent available of a ready waiter"] = true
		case e.Kind == workflow.EventWorkPoint && e.Point.Kind == "start" && slices.ContainsFunc(effects, isStartedClose):
			seen["start work point of a ready waiter"] = true
		case e.Kind == workflow.EventWorkPoint && e.Point.Kind == "start" && len(effects) == 0 &&
			slices.ContainsFunc(before.AgentWaiters, func(w workflow.AgentWaiter) bool { return int64(w.Episode) == e.Point.Episode }):
			seen["start work point of a busy waiter"] = true
		}
		if refused == "FAILED_INPUTS_ON_MAIN" {
			seen["a failure that names only work on main is refused"] = true
		}
		if genMergedInputStands(before, e, after, effects, refused) {
			seen["a merged input stands"] = true
		}
		for _, f := range effects {
			if t, ok := genTask(before.Tasks, f.Step.Task); ok && f.Kind == workflow.EffectTakeMerge && workflow.WaitsAtMergeGate(t) {
				seen["the merged gate takes the merge"] = true
			}
		}
		// awaitChildren's effect of a retry or a move back: the move's own reason on its owe, and a move
		// back's notice words as the cause; a move back held for children posts no reason.
		if i := slices.IndexFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectAwaitChildren }); i >= 0 {
			switch held := effects[i]; e.Kind {
			case workflow.EventRetry:
				seen["retry holds its start for open children"] = true
			case workflow.EventBackward:
				if e.Backward.Reason != "" && held.Owe.Reason == e.Backward.Reason && strings.HasPrefix(held.Notice.Why, "moved back to ") {
					seen["move back held for open children names its reason"] = true
				}
				if !slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectPost }) {
					seen["move back held for open children posts no reason"] = true
				}
			}
		}
		// retryJudge's enter: only the entry of a step no run entered owes a task on a retry.
		if e.Kind == workflow.EventRetry {
			for _, f := range effects {
				if f.Kind == workflow.EffectOweTask && f.Owe.Fresh {
					seen["fresh retry enters a step no run entered"] = true
				} else if f.Kind == workflow.EffectOweTask {
					seen["retry enters a step no run entered"] = true
				}
			}
		}
		// workerLostJudge's bound: the point a re-owe or a stop keeps is the last, and every point of its run
		// before it counts, whenever it fell; within is those of the hour before it, all a one-hour window
		// would count.
		if e.Kind == workflow.EventWorkerLost && len(after.LostWorkers) > len(before.LostWorkers) {
			p := after.LostWorkers[len(after.LostWorkers)-1]
			var counted, within int64
			for _, q := range before.LostWorkers {
				if q.Claim == p.Claim && q.Task == p.Task && q.Place == p.Place && q.Entry == p.Entry {
					counted++
					if q.At <= p.At && q.At > p.At-genHour {
						within++
					}
				}
			}
			limit := e.WorkerLost.Limit
			switch {
			case slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectNotice && f.Notice.Kind == workflow.NoticeRestartsStopped
			}):
				if counted > 0 {
					seen["lost worker stopped at its limit by its run's earlier points"] = true
				}
				if within+1 < limit {
					seen["lost worker stopped at its limit, its points older than the hour counted"] = true
				}
			case limit > 0:
				seen["lost worker owed again under its limit"] = true
			}
		}
		// agentAvailable's re-entry checks: a ready waiter's agent frees while a child of the issue is
		// open, which holds the retro the waiter would start.
		if (e.Kind == workflow.EventAgentAvailable || e.Kind == workflow.EventWorkPoint && e.Point.Kind == "start") &&
			len(before.OpenChildren) > 0 && slices.ContainsFunc(effects, isStartedClose) {
			seen["agent available while a child of the waiting task is open"] = true
		}
		ended := func(task string, place int64, gen func(int64) bool) bool {
			return slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectEndStep && f.Step.Result == workflow.ResultStopped &&
					f.Step.Task == task && f.Step.Place == place && gen(f.Step.Generation)
			})
		}
		switch e.Kind {
		case workflow.EventSettle:
			if slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectEndStep && f.Step.Result == workflow.ResultStopped
			}) {
				seen["settle ends a run that is over"] = true
			}
			if slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectJoin && f.Join.Carried }) {
				seen["settle carries an unqueued join"] = true
			}
			for _, o := range before.OpenRuns {
				i := slices.IndexFunc(before.Tasks, func(t workflow.Task) bool { return t.ID == o.Task })
				if !before.Lingers || i < 0 || o.Generation != before.Generation || before.Tasks[i].At != o.Place ||
					before.Tasks[i].Wait != "" || before.Tasks[i].Line[o.Place-1].Phase != workflow.Merging {
					continue
				}
				if !before.MergeCannotLand && slices.Contains(after.OpenRuns, o) {
					seen["lingering settle keeps a merge run that can still land"] = true
				}
				if before.MergeCannotLand && ended(o.Task, o.Place, func(g int64) bool { return g == o.Generation }) {
					seen["lingering settle ends a merge run that cannot land"] = true
				}
			}
		}
		// endOverRuns reads only the end_steps written before it (settle_gen0_test.go): two over runs of
		// one task and place, of the issue's own generation, both end in the same pass.
		if e.Kind == workflow.EventSettle || e.Kind == workflow.EventSettleStart {
			endedRun := func(o workflow.OpenRun) bool {
				return slices.ContainsFunc(effects, func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectEndStep && f.Step.Result == workflow.ResultStopped && f.Step.Task == o.Task &&
						f.Step.Place == o.Place && f.Step.Claim == o.Claim && f.Step.Generation == o.Generation
				})
			}
			for i, o := range before.OpenRuns {
				for _, p := range before.OpenRuns[i+1:] {
					if o.Task != p.Task || o.Place != p.Place || o.Claim == p.Claim || o.Generation != before.Generation ||
						p.Generation != before.Generation || !endedRun(o) || !endedRun(p) {
						continue
					}
					if before.Generation == 0 {
						seen["one run-end pass ends two runs of one place at generation 0"] = true
					} else {
						seen["one run-end pass ends two runs of one place at a nonzero generation"] = true
					}
				}
			}
			// The sign-off stands as the acceptance step's completed row, so the settle moves the task
			// on rather than leaving it waiting for a work that never stands: the attestation settle on
			// an attesting plan (attest.go:850-855), the sign-off pass on any other (settleSignOffs).
			for i, t := range before.Tasks {
				if i >= len(after.Tasks) || t.At < 1 || t.Line[t.At-1].Phase != workflow.Accepting ||
					after.Tasks[i].At == t.At {
					continue
				}
				if row, ok := genRowOf(before.Rows, workflow.Row{Task: t.ID, Place: t.At, Role: t.Line[t.At-1].Role}); ok &&
					row.Completed != 0 {
					seen["an accepting task moves on after its sign-off"] = true
					if !before.Attests && e.Kind == workflow.EventSettle {
						seen["the settle's sign-off pass moves a task on a plan that does not attest"] = true
					}
				}
			}
		}
		switch e.Kind {
		case workflow.EventSignOff:
			for i, t := range before.Tasks {
				if i < len(after.Tasks) && after.Tasks[i].At != t.At {
					seen["the sign-off event moves its task"] = true
				}
			}
		case workflow.EventSettleStart:
			for _, o := range before.OpenRuns {
				if o.Task != e.Starting.Task || o.Place != e.Starting.Place ||
					!ended(o.Task, o.Place, func(g int64) bool { return g == o.Generation }) {
					continue
				}
				if o.RetroOpen {
					seen["settle before a start ends an open retro's run at its place"] = true
				} else if o.Generation < before.Generation {
					seen["settle before a start ends an earlier generation's run at its place"] = true
				}
				// A relaunch on another role profile (startAgainAt) names the run's entry and role: the task
				// owed for that run stays owed. At another role the run is not the one started again.
				owedFor := func(w workflow.Owed) bool { return w.Task == o.Task && w.Role == o.Role && w.Entry == o.Entry }
				if e.Starting.Entry != 0 && o.Entry == e.Starting.Entry && slices.ContainsFunc(before.Owed, owedFor) {
					kept := slices.ContainsFunc(after.Owed, owedFor)
					if o.Role == e.Starting.Role && kept {
						seen["settle before a relaunch keeps the owed start of the run it starts again"] = true
					} else if o.Role != e.Starting.Role && !kept {
						seen["settle before a relaunch at another role withdraws the run's owed start"] = true
					}
				}
			}
		case workflow.EventAwaitAgent:
			if len(after.Owed) < len(before.Owed) {
				seen["hand-off withdraws a stale owed task"] = true
			}
			if len(effects) == 0 && slices.ContainsFunc(before.AgentWaiters, func(w workflow.AgentWaiter) bool {
				return w.Generation == before.Generation && w.Task == e.AgentStart.Task && w.Place == e.AgentStart.Place && w.Episode != 0
			}) {
				seen["hand-off the core already waits on opens nothing"] = true
			}
		}
		for i, t := range before.Tasks {
			if e.Kind != workflow.EventSettle || i >= len(after.Tasks) {
				break
			}
			u := after.Tasks[i]
			if t.Wait == workflow.WaitAttestation && (u.At != t.At || u.Wait != t.Wait || u.State != t.State) {
				seen["settle moves a task waiting for attestation on"] = true
			}
			// The settle waits on any step's work that has not stood (attest.go:850-855): a row of any
			// role not completed and without a reviewer's own approval, and a missing row.
			if t.Wait == workflow.WaitAttestation && u.Wait == workflow.WaitAttestation && u.At == t.At &&
				t.At >= 1 && t.At <= int64(len(t.Line)) {
				step := t.Line[t.At-1]
				i := slices.IndexFunc(before.Rows, func(r workflow.Row) bool {
					return r.Task == t.ID && r.Place == t.At && r.Role == step.Role
				})
				switch {
				case i < 0:
					seen["settle keeps a task with no row waiting"] = true
				case before.Rows[i].Completed == 0 && (before.Rows[i].Decision.State != workflow.DecisionApproved ||
					before.Rows[i].Decision.Person):
					seen["settle keeps a task whose row has not completed waiting"] = true
				}
			}
			if t.State == workflow.TaskHeldForChildren && u.State == workflow.TaskRunning {
				seen["settle releases a retro held for children"] = true
			}
		}
		for i, t := range before.Tasks {
			u := after.Tasks[i]
			// enter's busy branch after holdsStart, which empties the told record as the retro's run
			// begins: the wait keeps the emptied record.
			if len(t.RetroHeldTold) > 0 && u.At != t.At && u.At >= 1 && u.At <= int64(len(u.Line)) &&
				u.Line[u.At-1].Phase == workflow.Retro && u.Wait == workflow.WaitAgent {
				seen["busy entry into a retro with a nonempty told record"] = true
			}
			if u.Wait == workflow.WaitAttestation && t.Wait != workflow.WaitAttestation {
				seen["task waits for attestation"] = true
			}
			if t.State == workflow.TaskPassed && u.State == workflow.TaskDone {
				seen["task done by its attestation"] = true
			}
			if u.PassedHead != t.PassedHead {
				seen["pass records its head"] = true
			}
			if u.State == workflow.TaskHeldForChildren && t.State != workflow.TaskHeldForChildren {
				seen["task held before its retro"] = true
				if !toldRetro {
					seen["retro hold told already"] = true
				}
				if len(before.Beneath) == 0 &&
					slices.ContainsFunc(before.Resting, func(root workflow.RestingRoot) bool { return len(root.Steps) == 0 }) {
					seen["retro held under a resting root with no steps"] = true
				}
			}
		}
		if !reflect.DeepEqual(before.Evidence, after.Evidence) {
			seen["attestation evidence kept"] = true
		}
		if len(after.Receipts) > len(before.Receipts) {
			seen["merger receipt kept"] = true
		}
		for i := range min(len(before.Linked), len(after.Linked)) {
			if before.Linked[i].Decision.State != "" && reflect.DeepEqual(after.Linked[i].Decision, workflow.ReviewDecision{}) {
				seen["linked decisions cleared"] = true
			}
		}
		for _, row := range after.Rows {
			old, _ := genRowOf(before.Rows, row)
			if row.Completed == e.At && row.ReviewedHead != "" && row.ReviewedHead != old.ReviewedHead {
				seen["review step keeps its reviewed head"] = true
			}
			if row.Completed == e.At && len(row.Reviews) > len(old.Reviews) {
				seen["review history filed"] = true
			}
		}
		// The merge state's holds (mergeOutcomeOf), told on the pull request whose decision gains
		// them: the task's own, through a row, or a linked one.
		told := map[string][]workflow.PullRequest{}
		gained := func(was, now workflow.ReviewDecision, pr workflow.PullRequest) {
			for _, hold := range []string{"mergeable-null", "review-requested"} {
				if genHolds(now, hold) > genHolds(was, hold) {
					told[hold] = append(told[hold], pr)
				}
			}
		}
		for _, row := range after.Rows {
			old, _ := genRowOf(before.Rows, row)
			gained(old.Decision, row.Decision, before.PullRequest)
		}
		for i := range min(len(before.Linked), len(after.Linked)) {
			if len(after.Linked[i].Decision.Told) > len(before.Linked[i].Decision.Told) {
				seen["stuck round told on a linked pull request"] = true
			}
			gained(before.Linked[i].Decision, after.Linked[i].Decision, before.Linked[i])
		}
		if len(told["review-requested"]) > 0 {
			seen["stuck round told for review requests"] = true
		}
		for _, pr := range told["mergeable-null"] {
			seen["stuck round told for GitHub's null mergeable"] = true
			// Its words name NullMergeableSince as a date: one of 1970-01-01 tests no day, month or
			// year arithmetic.
			switch since := pr.NullMergeableSince; {
			case since >= 253_402_300_800_000:
				seen["null-mergeable stuck words naming a year after 9999"] = true
			case since >= 86_400_000:
				seen["null-mergeable stuck words naming a day after 1970-01-01"] = true
			case since < -62_135_596_800_000:
				seen["null-mergeable stuck words naming a year before year 1"] = true
			case since < 0:
				seen["null-mergeable stuck words naming a day before 1970-01-01"] = true
			}
		}
		switch e.Kind {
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
		case workflow.EventPullRequest:
			// pullRequestEvent's linger test (held.go:27): in a lingering tree, an own pull request at
			// the held completion's commit that would let the implementation move moves nothing.
			if p, pr := e.PullRequest, e.PullRequest.PullRequest; before.OwnsPullRequest(pr) && before.Lingers && (pr.State == workflow.PullRequestOpen ||
				pr.State == workflow.PullRequestMerged) && !pr.MergedIntoIssueBase {
				t, ok := genTask(before.Tasks, p.Task)
				if ok && (t.State == workflow.TaskRunning || t.State == workflow.TaskPassed) && t.At >= 1 &&
					t.At <= int64(len(t.Line)) && t.Line[t.At-1].Phase == workflow.Implementing {
					row, _ := genRowOf(before.Rows, workflow.Row{Task: t.ID, Place: genRolePlace(t, workflow.Implementer), Role: workflow.Implementer})
					if u, _ := genTask(after.Tasks, t.ID); row.Commit != "" && row.Commit == pr.Head && len(effects) == 0 &&
						after.MovedAt == before.MovedAt && u.At == t.At {
						seen["pull request event at the held completion's commit moves nothing in a lingering tree"] = true
					}
				}
			}
			switch {
			case !before.OwnsPullRequest(e.PullRequest.PullRequest):
				seen["pull request event of another pull request"] = true
			case slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectEndStep }):
				seen["pull request event moves a held completion on"] = true
			case len(effects) > 0:
				seen["pull request event tells another head"] = true
			default:
				seen["pull request event changes nothing more"] = true
			}
			return
		}
		rep := e.Report
		if t, ok := genTask(before.Tasks, rep.Task); ok && rep.Role == workflow.Reviewer && t.At >= 1 {
			// approveAttestation: the evidence a reviewer's approval adds; a request for changes adds
			// pass evidence too (keepAttestations), so the decision must be an approval.
			row, _ := genRowOf(before.Rows, workflow.Row{Task: t.ID, Place: t.At, Role: workflow.Reviewer})
			if row.Decision.State == workflow.DecisionApproved && slices.ContainsFunc(after.Evidence, func(a workflow.Attestation) bool {
				return a.Verdict == workflow.VerdictPass && !slices.Contains(before.Evidence, a)
			}) {
				seen["reviewer's approval attests its inputs"] = true
			}
		}
		// mergedForwardRefusal's hold of the reporter, which only its words tell: the record's ask is
		// still owed and reaches r's role, which is not the role asked.
		if refused == "HANDOFF_HEAD_MERGED_FORWARD" && strings.Contains(refusedWords, "Wait for the daemon's message that this merge landed") {
			seen["merged-forward refusal while the head's own ask holds the reporter"] = true
		}
		// Rule 3's receipt: a merger's report that serves no run, whose receipt of this generation holds
		// its completion, is refused HANDOFF_ALREADY_RECORDED; one that serves a run never is.
		if rep.Role == workflow.Merger && slices.ContainsFunc(before.Receipts, func(m workflow.MergerReceipt) bool {
			return m.Claim == rep.Claim && m.Commit == rep.Commit && m.Generation == before.Generation
		}) {
			switch {
			case refused == "HANDOFF_ALREADY_RECORDED" && rep.Serving == 0:
				seen["a merger's repeat refused already recorded by its receipt"] = true
			case refused != "HANDOFF_ALREADY_RECORDED" && rep.Serving != 0:
				seen["no receipt refusal of a merger's report that serves a run"] = true
			}
		}
		if !slices.Contains([]string{"INVALID_RETURN_TO", "HANDOFF_STALE_GENERATION", "ACCEPTANCE_IS_SIGN_OFF"}, refused) {
			if t, ok := genTask(before.Tasks, rep.Task); ok {
				for _, u := range before.Runs {
					if u.Claim != rep.Claim || u.Role != rep.Role || rep.Entry > 0 && u.Entry != rep.Entry {
						continue
					}
					if step, on := genStepAt(t, u); u.Task == t.ID && on && u.Phase != "" && u.Phase != step.Phase {
						seen["report of a run whose start recorded another phase"] = true
					}
				}
				if !slices.ContainsFunc(t.Line, func(l workflow.LineStep) bool { return l.Role == rep.Role }) &&
					slices.ContainsFunc(before.Runs, func(u workflow.Run) bool { return u.Role == rep.Role }) {
					seen["report of a role its task gives no place"] = true
				}
			}
		}
		switch {
		case refused == "HANDOFF_NO_RUN":
			for _, receipt := range before.Receipts {
				if receipt.Claim == rep.Claim && receipt.Commit == rep.Commit && receipt.Generation < before.Generation {
					seen["no run, the completion recorded in an earlier generation"] = true
				}
			}
		case refused == "HANDOFF_STALE_ENTRY" && owedAgain:
			seen["stale entry owed again"] = true
		case refused == "HANDOFF_STALE_ENTRY":
		case refused == "":
			i := slices.IndexFunc(before.Tasks, func(t workflow.Task) bool { return t.ID == rep.Task })
			if i < 0 {
				return
			}
			t := before.Tasks[i]
			// returnWork of a task that waits for attestation: the return ends the wait.
			if t.Wait == workflow.WaitAttestation && rep.Verdict == workflow.VerdictFail {
				seen["taken failing report for a task waiting for attestation"] = true
			}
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
			// The sign-off stands as the acceptance step's completed row, so the task moves on from
			// accepting rather than waiting for a work that never stands.
			if u := after.Tasks[i]; t.At >= 1 && t.Line[t.At-1].Phase == workflow.Accepting && u.At != t.At {
				if row, ok := genRowOf(before.Rows, workflow.Row{Task: t.ID, Place: t.At, Role: t.Line[t.At-1].Role}); ok && row.Completed != 0 {
					seen["an accepting task moves on after its sign-off"] = true
				}
			}
			if len(after.MergerOwed) < len(before.MergerOwed) {
				seen["taken, merger no longer owed"] = true
			}
			// isHead (reviewedHead): a commit GitHub never spells as a head, since a head is 40 hex
			// characters, so the step's review keeps none of it.
			if i, ran := genLatest(before.Runs, t.ID, t.At, rep.Role); ran && len(rep.Commit) > 40 &&
				before.Runs[i].ReviewType && before.Runs[i].Given && before.Runs[i].Entry == rep.Entry &&
				t.Line[t.At-1].Phase == workflow.StepPhase {
				seen["review step completed at a commit of more than 40 hex characters"] = true
			}
			// technicalReadOwed's first test: out of the workflow, a reviewer's completion with no
			// decision at the confirmed conflicting head owes no read of the merge state.
			pr := before.PullRequest
			if before.OutOfWorkflow && rep.Role == workflow.Reviewer && t.State == workflow.TaskRunning && t.At >= 1 &&
				t.Line[t.At-1].Phase == workflow.Reviewing && pr.State == workflow.PullRequestOpen &&
				pr.ConflictingHead != "" && pr.ConflictingHead == pr.Head && pr.MergeForward.Head == "" &&
				rep.Commit == pr.Head && rep.Record != "" {
				if old, _ := genRowOf(before.Rows, workflow.Row{Task: t.ID, Place: t.At, Role: workflow.Reviewer}); old.Decision.State == "" {
					seen["reviewer's completion at the conflicting head, out of the workflow"] = true
				}
			}
		}
	}
}

func genRowOf(rows []workflow.Row, row workflow.Row) (workflow.Row, bool) {
	for _, o := range rows {
		if o.Task == row.Task && o.Place == row.Place && o.Role == row.Role {
			return o, true
		}
	}
	return workflow.Row{}, false
}

// genRolePlace is the place of role on t's line as the step reads it (rolePlace): the place t stands
// at where its step is role's, else role's first place, 0 for none.
func genRolePlace(t workflow.Task, role string) int64 {
	if t.At >= 1 && t.At <= int64(len(t.Line)) && t.Line[t.At-1].Role == role {
		return t.At
	}
	return int64(slices.IndexFunc(t.Line, func(l workflow.LineStep) bool { return l.Role == role }) + 1)
}

func genHolds(d workflow.ReviewDecision, hold string) int {
	n := 0
	for _, f := range d.Told {
		if f.Hold == hold {
			n++
		}
	}
	return n
}

type stepSeedPlan struct {
	base     uint64
	count    int
	duration time.Duration
	fixed    bool
	plant    bool
}

// seedPlan is the fixed seeds, or the ones LEANCOPY_SEED, LEANCOPY_COUNT and LEANCOPY_DURATION
// name: cores.bzl's fixed-seed test sets a base and a count, and its fresh-seed run target a base
// from its run's clock and a time to run for (a count, where one is given, reproduces such a run).
// A run compares a count of seeds or runs for a time, so LEANCOPY_COUNT and LEANCOPY_DURATION
// together are an error, as is a duration of zero or less: zero would read as no duration, and a
// negative one would never end the run.
// LEANCOMPARE_PLANT=1 compares the first seed against plantedCore, so a run that plants it must
// report that seed.
func seedPlan() (stepSeedPlan, error) {
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	plan := stepSeedPlan{base: stepSeedBase, count: stepSeedCount, fixed: !plant, plant: plant}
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

// plantedCore is workflow.Step with one difference planted in its first answer: a next state whose
// generation is one past the step's, which the copy never answers. It is the control of a run that
// sets LEANCOMPARE_PLANT=1: that run must report the seed it planted it at, or the comparison could
// not see a difference.
func plantedCore() goCore {
	planted := false
	return func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
		next, effects := workflow.Step(s, e)
		if !planted {
			planted = true
			next.Generation++
		}
		return next, effects
	}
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
// between, where not nil, changes the state Go reaches after the first event, as the loader reads
// the next event's state (the copy's atPullRequest: the webhook's handler wrote the pull request,
// and the loader reads it into State.PullRequest, so the core derives that it is the task's own,
// INFRA-6532 S1). The comparisons then run the first event from start and the rest from that state
// (runs).
type stepCase struct {
	name    string
	start   workflow.State
	events  []workflow.Event
	between func(*workflow.State)
	check   func(t *testing.T, states []workflow.State, effects [][]workflow.Effect)
}

// runs is c as the comparisons run it: its events from its start, or, where between changes the
// state after the first event, the first event from start and the rest from the state Go reached,
// as between changes it.
func (c stepCase) runs() []stepCase {
	if c.between == nil {
		return []stepCase{c}
	}
	states, _ := goAnswers(c.start, c.events[:1])
	next := states[0]
	c.between(&next)
	return []stepCase{{name: c.name, start: c.start, events: c.events[:1]},
		{name: c.name + " (as the loader reads it)", start: next, events: c.events[1:]}}
}

// answers is Go's states and effects for c's runs, one run after the other.
func (c stepCase) answers() ([]workflow.State, [][]workflow.Effect) {
	var states []workflow.State
	var effects [][]workflow.Effect
	for _, r := range c.runs() {
		s, e := goAnswers(r.start, r.events)
		states, effects = append(states, s...), append(effects, e...)
	}
	return states, effects
}

// loadedAt is the between of a case whose second event is a webhook of pr: the state the loader
// reads holds pr, which the webhook's handler wrote.
func loadedAt(pr workflow.PullRequest) func(*workflow.State) {
	return func(s *workflow.State) { s.PullRequest = pr }
}

const (
	caseImplBody   = `{"head":"h2","note":"done"}`
	caseTestBody   = `{"head":"h2","verdict":"pass"}`
	caseFailBody   = `{"head":"h2","verdict":"fail"}`
	caseReviewBody = `{"head":"h2"}`
)

func caseRun(task string, place int64, role string, entry int64) workflow.Run {
	return workflow.Run{Task: task, Place: place, Role: role, Claim: genClaim(role), Entry: entry, Given: true}
}

func casePlanned() workflow.Row {
	return workflow.Row{Task: "a", Place: 1, Role: workflow.Planner, Claim: genClaim(workflow.Planner), Commit: "h0",
		Record: "rec-plan", Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50}
}

func caseImplemented() workflow.Row {
	return workflow.Row{Task: "a", Place: 2, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Commit: "h2",
		Record: "rec-impl", Version: 1, Report: caseImplBody, Session: "s-impl", Completed: 100}
}

func caseTested() workflow.Row {
	return workflow.Row{Task: "a", Place: 3, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Commit: "h2",
		Verdict: workflow.VerdictPass, Summary: "tests pass", Record: "rec-test", Version: 1, Report: caseTestBody,
		Session: "s-tester", Completed: 150}
}

// caseAt is task a of the default line standing at place with the runs of the places before it and
// its own, each of entry 1, and the rows of the places before it completed.
func caseAt(place int64, typed bool) workflow.State {
	line := genDefaultLine(typed)
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks:   []workflow.Task{{ID: "a", Line: line, At: place, State: workflow.TaskRunning}},
		Applied: []workflow.Applied{{Key: "planner", Report: `{"head":"h0"}`}}}
	for p := int64(1); p <= place; p++ {
		s.Runs = append(s.Runs, caseRun("a", p, line[p-1].Role, 1))
	}
	for i, row := range []workflow.Row{casePlanned(), caseImplemented(), caseTested()} {
		if int64(i+1) < place {
			s.Rows = append(s.Rows, row)
		}
	}
	return s
}

// caseReviewing is task a at its reviewing step, the reviewer's row holding d, on the pull request pr.
func caseReviewing(d workflow.ReviewDecision, pr workflow.PullRequest, typed bool) workflow.State {
	s := caseAt(4, typed)
	s.PullRequest = pr
	s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 4, Role: workflow.Reviewer, Decision: d})
	return s
}

func caseReport(key, role string, entry int64, verdict, summary, body string) workflow.Report {
	r := workflow.Report{Key: key, Claim: genClaim(role), Role: role, Task: "a", Generation: 3, Serving: 3, Entry: entry,
		Commit: "h2", Verdict: verdict, Summary: summary, Body: body}
	if body != "" {
		r.Record, r.Version, r.Session = "rec-"+key, 1, "s-"+role
	}
	return r
}

func caseReviewer() workflow.Report {
	r := caseReport("reviewer", workflow.Reviewer, 1, "", "reviewed", caseReviewBody)
	r.Record = "rec-review"
	return r
}

func kinds(effects []workflow.Effect) []workflow.EffectKind {
	var out []workflow.EffectKind
	for _, f := range effects {
		out = append(out, f.Kind)
	}
	return out
}

func wantKinds(t *testing.T, what string, effects []workflow.Effect, want ...workflow.EffectKind) {
	t.Helper()
	if got := kinds(effects); !slices.Equal(got, want) {
		t.Fatalf("%s answered %v, want %v", what, got, want)
	}
}

// caseAttesting is LEG-7 on a plan that attests its tasks' inputs: tasks a and b implement and passed
// at heads a1 and b1, each head proved by a read that stands (ReadComparedKnown, the inputs it compared
// none: main's #9982 row 2, under which a read stands only where the loader knows what it compared); c
// needs both, implements nothing, and runs its testing step, which attests them, its join of attempt 1
// holding older heads; d implements and needs a.
func caseAttesting() workflow.State {
	impl := func(claim string) []workflow.LineStep {
		return []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: claim, Implements: true}}
	}
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "c1", Number: 12, Task: "c"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: impl("LEG-7/impl-a"), At: 1, State: workflow.TaskPassed, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []workflow.Input{{Key: "head:a", Head: "a1"}}, ReadComparedKnown: true},
			{ID: "b", Line: impl("LEG-7/impl-b"), At: 1, State: workflow.TaskPassed, PassedHead: "b1", JoinedHead: "b1",
				JoinedInputs: []workflow.Input{{Key: "head:b", Head: "b1"}}, ReadComparedKnown: true},
			{ID: "c", Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Attests: true}},
				At: 1, State: workflow.TaskRunning, Needs: []string{"a", "b"}, AttestationTargets: []string{"a", "b"}, JoinedHead: "c0",
				JoinedInputs: []workflow.Input{{Key: "a", Head: "a0"}, {Key: "b", Head: "b0"}}, JoinAttempt: 1,
				PullState: workflow.PullRequestOpen, PullHead: "c1"},
			{ID: "d", Line: impl("LEG-7/impl-d"), At: 1, State: workflow.TaskRunning, Needs: []string{"a"}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-a", Entry: 1, Given: true},
			{Task: "b", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-b", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Entry: 1, Given: true},
			{Task: "d", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-d", Entry: 3, Given: true},
		},
		Rows: []workflow.Row{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-a", Commit: "a1", Record: "rec-a",
			Version: 1, Report: caseImplBody, Session: "s-impl-a", Completed: 50}},
	}
}

// caseVerifying is task a merged, its issue waiting in verifying for the merger's completion, the
// merger's task of its first entry still owed.
func caseVerifying() workflow.State {
	s := caseAt(6, false)
	s.Tasks[0].State = workflow.TaskVerifying
	s.MergerOwed = []workflow.MergerDebt{{Task: "a", Entry: 1}}
	s.PullRequest.State = workflow.PullRequestMerged
	s.Runs[4].Entry = 2
	s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Commit: "h2",
		Summary: "reviewed", Record: "rec-review", Version: 1, Report: caseReviewBody, Session: "s-reviewer", Completed: 160,
		Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}})
	s.Owed = []workflow.Owed{{Effect: 1, Claim: genClaim(workflow.Merger), Task: "a", Place: 6, Role: workflow.Merger, Entry: 1}}
	s.LastEffect = 1
	return s
}

// caseSignedOff is task a on the default line with the owner's acceptance after its review, on a
// plan that does not attest, standing at that acceptance (place 5), signed off: the reviewer's row
// at place 4 completed, the acceptance's run of no entry kept, and its row completed at the moment
// of the sign-off, as the loader presents it.
func caseSignedOff() workflow.State {
	s := caseAt(4, false)
	s.Tasks[0].Line = slices.Insert(s.Tasks[0].Line, 4,
		workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Type: "acceptance", Owner: true})
	s.Tasks[0].At = 5
	s.MovedAt = 200
	s.Runs = append(s.Runs, workflow.Run{Task: "a", Place: 5, Role: workflow.Architect, Claim: genOwner})
	s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Commit: "h2",
		Summary: "reviewed", Record: "rec-review", Version: 1, Report: caseReviewBody, Session: "s-reviewer", Completed: 160,
		Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}},
		workflow.Row{Task: "a", Place: 5, Role: workflow.Architect, Completed: 200})
	return s
}

// caseRoundOrder is core/workflow's TestARoundMovesTheSignedOffTaskBeforeTheAttestationMove state: on a plan that
// attests, with a line of no merge (implementer, reviewer, the owner's acceptance, the retro), task a stands signed
// off at its acceptance (place 3) and task b waits there for its attestation, its acceptance's row completed too.
func caseRoundOrder() workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)},
		{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Owner: true},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
	}
	reviewed := func(task string) workflow.Row {
		return workflow.Row{Task: task, Place: 2, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Commit: "h2",
			Summary: "reviewed", Record: "rec-review", Version: 1, Report: caseReviewBody, Session: "s-reviewer", Completed: 200,
			Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}}
	}
	accepted := func(task string) workflow.Row {
		return workflow.Row{Task: task, Place: 3, Role: workflow.Architect, Completed: 200}
	}
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, MovedAt: 200, LastEffect: 4, Attests: true,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 3, State: workflow.TaskRunning},
			{ID: "b", Line: line, At: 3, State: workflow.TaskRunning, Wait: workflow.WaitAttestation},
		},
		Runs: []workflow.Run{
			caseRun("a", 2, workflow.Reviewer, 1), {Task: "a", Place: 3, Role: workflow.Architect, Claim: genOwner},
			caseRun("b", 2, workflow.Reviewer, 1), {Task: "b", Place: 3, Role: workflow.Architect, Claim: genOwner},
		},
		Rows: []workflow.Row{reviewed("a"), accepted("a"), reviewed("b"), accepted("b")},
	}
}

// caseTestedPastAcceptance is core/workflow's testedPastAcceptance: task a, on a plan that does not attest, on the line
// implementer, owner's acceptance, tester, at its tester's place 3, the tester's first entry given; the owner signed
// the acceptance at place 2 off at 150 on the earlier visit, and that sign-off still stands, so its row is completed.
func caseTestedPastAcceptance() workflow.State {
	implemented := caseImplemented()
	implemented.Place = 1
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, MovedAt: 160,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"},
		Tasks: []workflow.Task{{ID: "a", At: 3, State: workflow.TaskRunning, Line: []workflow.LineStep{
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
			{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Owner: true},
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)},
		}}},
		Runs: []workflow.Run{caseRun("a", 1, workflow.Implementer, 1), {Task: "a", Place: 2, Role: workflow.Architect, Claim: genOwner},
			caseRun("a", 3, workflow.Tester, 1)},
		Rows: []workflow.Row{implemented, {Task: "a", Place: 2, Role: workflow.Architect, Completed: 150}},
	}
}

// caseFailToAcceptance is the tester's fail of task a that names the acceptance, place 2, to return to.
func caseFailToAcceptance() workflow.Report {
	return workflow.Report{Key: "tester-fail-to-acceptance", Claim: genClaim(workflow.Tester), Role: workflow.Tester, Task: "a",
		Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Verdict: workflow.VerdictFail, Summary: "tests fail", Body: caseFailBody,
		Record: "rec-test", Version: 1, Session: "s-tester", ReturnTo: 2}
}

// caseRejoinedAcceptance is core/workflow's TestARejoinedAcceptanceWaitsForAFreshSignOff start: on a plan that attests,
// a implements and passed at a2; c, whose one step is the owner's acceptance, needs a and passed on a join of a at a1,
// its acceptance's row completed at 150, so the settle joins c again at its acceptance.
func caseRejoinedAcceptance() workflow.State {
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, Attests: true, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true,
				Type: workflow.TypeImplementation}}, At: 1, State: workflow.TaskPassed, Pass: 1, PassedHead: "a2", JoinedHead: "a2",
				JoinedInputs: []workflow.Input{{Key: "head:a", Head: "a2"}}},
			{ID: "c", Line: []workflow.LineStep{{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Owner: true}},
				At: 1, State: workflow.TaskPassed, Needs: []string{"a"}, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []workflow.Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1},
		},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: workflow.Architect, Claim: genOwner}},
		Rows: []workflow.Row{{Task: "c", Place: 1, Role: workflow.Architect, Completed: 150}},
	}
}

// caseWorkerAcceptance is core/workflow's workerAcceptanceReport state: task a of the default steps' line at its
// acceptance, place 3, unsigned, whose step a stored line presents as a non-owner role "acceptance" with its worker's run
// of entry 1 given. With other, task b implements and has no place for that role, so b's report resolves through the
// role's highest-entry run to a's acceptance.
func caseWorkerAcceptance(other bool) workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)},
		{Phase: workflow.Accepting, Role: "acceptance", Claim: "acceptance-worker"},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer)},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)},
	}
	s := workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, MovedAt: 200, LastEffect: 4,
		Tasks: []workflow.Task{{ID: "a", Line: line, At: 3, State: workflow.TaskRunning}},
		Runs: []workflow.Run{caseRun("a", 2, workflow.Reviewer, 1),
			{Task: "a", Place: 3, Phase: workflow.Accepting, Role: "acceptance", Claim: "acceptance-worker", Entry: 1, Given: true}},
		Rows: []workflow.Row{{Task: "a", Place: 2, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Commit: "h2",
			Summary: "reviewed", Record: "rec-review", Version: 1, Report: caseReviewBody, Session: "s-reviewer", Completed: 200,
			Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}}},
	}
	if other {
		s.Tasks = append(s.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/impl-b", Implements: true}}})
	}
	return s
}

// caseWorkerAcceptanceReport is the worker's report of the acceptance, of task a, or with other of task b.
func caseWorkerAcceptanceReport(other bool) workflow.Report {
	r := workflow.Report{Key: "worker-acceptance", Task: "a", Role: "acceptance", Claim: "acceptance-worker", Generation: 3,
		Serving: 3, Entry: 1, Verdict: workflow.VerdictPass}
	if other {
		r.Task = "b"
	}
	return r
}

// checkAcceptanceReportRefused is core/workflow's checkAcceptanceReportRefused: the report is refused, spent, with
// ACCEPTANCE_IS_SIGN_OFF as its one effect, and no task, run or row changes.
func checkAcceptanceReportRefused(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
	t.Helper()
	wantKinds(t, "the worker's report to an acceptance", effects[0], workflow.EffectRefuse)
	if f := effects[0][0]; f.Refuse.Code != "ACCEPTANCE_IS_SIGN_OFF" || f.Refuse.Status != 409 {
		t.Fatalf("the worker's report answered %+v, want 409 ACCEPTANCE_IS_SIGN_OFF", f.Refuse)
	}
	got := states[0]
	if a := got.Tasks[0]; a.At != 3 || a.State != workflow.TaskRunning || a.Wait != "" {
		t.Fatalf("the worker's report left task a at %d (%s, wait %q), want it at its acceptance, 3", a.At, a.State, a.Wait)
	}
	for _, row := range got.Rows {
		if row.Task == "a" && row.Place == 3 {
			t.Fatalf("the worker's report wrote the acceptance's row %+v", row)
		}
	}
	if len(got.Applied) != 1 || got.Applied[0].Key != "worker-acceptance" {
		t.Fatalf("the worker's report left applied %+v, want it spent", got.Applied)
	}
}

// checkReportRefusedUnchanged holds that a case's one report, of key, is refused 409 with code and spent, and that it
// leaves the tasks, runs and rows of the state start builds as they were.
func checkReportRefusedUnchanged(start func() workflow.State, key, code string) func(*testing.T, []workflow.State, [][]workflow.Effect) {
	return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		t.Helper()
		wantKinds(t, "the report", effects[0], workflow.EffectRefuse)
		if f := effects[0][0]; f.Refuse.Code != code || f.Refuse.Status != 409 {
			t.Fatalf("the report answered %+v, want 409 %s", f.Refuse, code)
		}
		got, want := states[0], start()
		if len(got.Applied) != len(want.Applied)+1 || !slices.ContainsFunc(got.Applied, func(a workflow.Applied) bool { return a.Key == key }) {
			t.Fatalf("the report left applied %+v, want it spent", got.Applied)
		}
		if !reflect.DeepEqual(got.Tasks, want.Tasks) || !reflect.DeepEqual(got.Runs, want.Runs) || !reflect.DeepEqual(got.Rows, want.Rows) {
			t.Fatalf("the refused report changed the tasks, runs or rows:\ntasks %+v\nruns %+v\nrows %+v", got.Tasks, got.Runs, got.Rows)
		}
	}
}

// takeOwnStart is the one-merge trace of Faults/MergeTakenOffMain.lean (oneMerge): m, the one task that
// merges, needs x and waits at its merge's gate; x runs at its implementation step. x's own pull
// request #31 is in state xPull, and the loader gives the state #31 for x's report; m's own #32 is in
// state mPull.
func takeOwnStart(xPull, mPull string) workflow.State {
	impl := func(claim string) workflow.LineStep {
		return workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: claim, Implements: true,
			Type: workflow.TypeImplementation}
	}
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, Attests: true, MovedAt: 100,
		PullRequest: workflow.PullRequest{State: xPull, Head: "x1", Repo: "o/r", Number: 31, Task: "x"},
		Tasks: []workflow.Task{
			{ID: "x", Line: []workflow.LineStep{impl("LEG-7/impl-x")}, At: 1, State: workflow.TaskRunning, PassedHead: "x1",
				JoinedHead: "x1", JoinedInputs: []workflow.Input{{Key: "head:x", Head: "x1"}}, ReadComparedKnown: true,
				PullState: xPull, PullHead: "x1", PullRepo: "o/r", PullNumber: 31},
			{ID: "m", Line: []workflow.LineStep{impl("LEG-7/impl-m"), {Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"}},
				At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation, Needs: []string{"x"}, PassedHead: "m1",
				JoinedHead: "m1", JoinedInputs: []workflow.Input{{Key: "head:m", Head: "m1"}, {Key: "x", Head: "x1"}}, JoinAttempt: 1,
				ReadCompared: []workflow.Input{{Key: "x", Head: "x1"}}, ReadComparedKnown: true,
				PullState: mPull, PullHead: "m1", PullRepo: "o/r", PullNumber: 32},
		},
		Runs: []workflow.Run{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-x", Entry: 1, Given: true},
			{Task: "m", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-m", Entry: 1, Given: true}},
		Rows: []workflow.Row{{Task: "m", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-m", Commit: "m1", Completed: 90,
			Record: "rec-m", Version: 1}},
	}
}

// takeOwnReport is x's implementer completing at x1 (xDone).
func takeOwnReport() workflow.Report {
	return workflow.Report{Key: "impl-x", Claim: "LEG-7/impl-x", Role: workflow.Implementer, Task: "x", Generation: 3,
		Serving: 3, Entry: 1, Commit: "x1", Body: "{}", Record: "rec-x", Version: 1, Session: "s-x"}
}

// takeOwnCheck holds Go's answer to x's report: x done, m at its merge in state want, and either the take of
// take alone or, where take is nil, m's merger owed and no merge taken.
func takeOwnCheck(t *testing.T, s workflow.State, effects []workflow.Effect, want workflow.TaskState, take *workflow.PullRequestKey) {
	t.Helper()
	if x, m := s.Tasks[0], s.Tasks[1]; x.State != workflow.TaskDone || m.State != want || m.At != 2 {
		t.Fatalf("x is %s and m is %s at %d, want x done and m %s at 2", x.State, m.State, m.At, want)
	}
	var takes []workflow.PullRequestKey
	owed := false
	for _, f := range effects {
		if f.Kind == workflow.EffectTakeMerge {
			takes = append(takes, f.Merge)
		}
		owed = owed || f.Kind == workflow.EffectOweTask && f.Owe.Task == "m" && f.Owe.Role == workflow.Merger
	}
	if take == nil && (len(takes) != 0 || !owed) || take != nil && (!slices.Equal(takes, []workflow.PullRequestKey{*take}) || owed) {
		t.Fatalf("the step took %v and owed m's merger %v, want the take %v (none where nil)", takes, owed, take)
	}
}

func stepCases() []stepCase {
	back := caseRun("a", 2, workflow.Implementer, 2)
	back.MovedBack = true
	// The tester of entry 1 was still at work when the issue moved back to implementing; the
	// implementer's pass at h2 entered testing again on entry 2, no move back, still owed.
	l15 := caseAt(3, false)
	l15.Tasks[0].Pass = 1
	l15.MovedAt = 180
	l15.Runs = []workflow.Run{caseRun("a", 1, workflow.Planner, 1), caseRun("a", 2, workflow.Implementer, 1), back,
		caseRun("a", 3, workflow.Tester, 1), caseRun("a", 3, workflow.Tester, 2)}
	l15.Rows[1].Version, l15.Rows[1].Completed = 2, 180
	l15.Applied = []workflow.Applied{{Key: "implementer-2", Report: caseImplBody}, {Key: "planner", Report: `{"head":"h0"}`}}
	l15.Owed = []workflow.Owed{{Effect: 7, Claim: genClaim(workflow.Tester), Task: "a", Place: 3, Role: workflow.Tester, Entry: 2}}
	l15.LastEffect = 8

	auditing := caseAt(0, false)
	auditing.Tasks = []workflow.Task{{ID: "a", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{
		{Phase: workflow.StepPhase, Role: genAuditor, Claim: genClaim(genAuditor)},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
	}}}
	auditing.Runs = []workflow.Run{caseRun("a", 1, genAuditor, 1)}
	auditing.Rows, auditing.Applied = nil, nil

	testerPass := caseReport("tester-pass", workflow.Tester, 1, workflow.VerdictPass, "tests pass", caseTestBody)
	testerFail := caseReport("tester-fail", workflow.Tester, 1, workflow.VerdictFail, "tests fail", caseFailBody)

	failA := caseReport("c-fail", workflow.Tester, 1, workflow.VerdictFail, "tests fail", caseFailBody)
	failA.Task, failA.Commit, failA.FailedTasks = "c", "c1", []string{"a"}
	failA.Read = workflow.AttestationRead{Task: "c", Position: 1, Entry: 1, Attempt: 1, Head: "c1",
		Inputs: []workflow.Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}}
	// The restore path: c's tester run is the boot's open of a run a restore left uncounted, entry 0,
	// while the claim serves entry 1 and the route's read names the run's entry 0. Rule 8 compares
	// entry 0 with nothing, and so does rule 14c; the pass is taken.
	runZero := caseAttesting()
	runZero.Runs = slices.Clone(runZero.Runs)
	runZero.Runs[2].Entry = 0
	passRunZero := caseReport("c-pass", workflow.Tester, 1, workflow.VerdictPass, "tests pass", caseTestBody)
	passRunZero.Task, passRunZero.Commit = "c", "c1"
	passRunZero.Read = workflow.AttestationRead{Task: "c", Position: 1, Entry: 0, Attempt: 1, Head: "c1",
		Inputs: []workflow.Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}}

	selectedC := caseAttesting()
	selectedC.Tasks[2].AttestationTargets = []string{"a"}
	passC := caseReport("c-pass", workflow.Tester, 1, workflow.VerdictPass, "tests pass", `{"head":"c1","verdict":"pass"}`)
	passC.Task, passC.Commit, passC.Read = "c", "c1", failA.Read
	failB := failA
	failB.FailedTasks = []string{"b"}
	noTargetsC := caseAttesting()
	noTargetsC.Tasks[2].AttestationTargets = []string{}

	ownPlusListed := caseAttesting()
	ownPlusListed.Tasks = ownPlusListed.Tasks[:3]
	c := &ownPlusListed.Tasks[2]
	c.Line = append(slices.Clone(ownPlusListed.Tasks[1].Line), c.Line...)
	c.At, c.PassedHead, c.JoinedHead = 2, "c1", "c1"
	c.Needs, c.AttestationTargets = []string{"a"}, []string{"a"}
	c.JoinedInputs = []workflow.Input{{Key: "a", Head: "a1"}}
	ownPlusListed.Runs = append(ownPlusListed.Runs[:2], caseRun("c", 2, workflow.Tester, 1))
	passOwnPlusListed := passC
	passOwnPlusListed.Read.Position = 2
	passOwnPlusListed.Read.Inputs = []workflow.Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}
	failListed := passOwnPlusListed
	failListed.Verdict, failListed.FailedTasks, failListed.Body = workflow.VerdictFail, []string{"a"}, caseFailBody

	listedRejoin := func(wait string) workflow.State {
		s := caseAttesting()
		s.Tasks = s.Tasks[:3]
		s.Tasks[0].PassedHead = "a2"
		c := &s.Tasks[2]
		c.Line = []workflow.LineStep{
			s.Tasks[1].Line[0],
			{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Attests: true},
			c.Line[0],
		}
		c.At, c.Wait, c.PassedHead, c.JoinedHead = 3, wait, "c1", "c1"
		c.Needs, c.AttestationTargets = []string{"a"}, []string{"a"}
		c.JoinedInputs = []workflow.Input{{Key: "a", Head: "a1"}}
		s.Runs = append(s.Runs[:2], caseRun("c", 2, workflow.Reviewer, 1), caseRun("c", 3, workflow.Tester, 1))
		s.Rows = append(s.Rows, workflow.Row{Task: "c", Place: 2, Role: workflow.Reviewer, Completed: 150,
			Commit: "c1", Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "c1"}})
		s.Evidence = []workflow.Attestation{
			{Task: "a", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: workflow.VerdictPass},
			{Task: "c", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "c1", ReadHead: "c1", Verdict: workflow.VerdictPass},
		}
		if wait == workflow.WaitAttestation {
			s.Evidence = append(s.Evidence, workflow.Attestation{Task: "a", Attester: "c", Position: 3, Entry: 1,
				Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: workflow.VerdictFail})
		}
		return s
	}
	staleListedReport := passOwnPlusListed
	staleListedReport.Read.Position = 3
	checkListedRejoin := func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		t.Helper()
		c := states[0].Tasks[2]
		if c.At != 2 || c.Wait != workflow.WaitJoin || c.PassedHead != "c1" ||
			!slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectJoin && f.Join.Task == "c" && f.Join.Place == 2 && f.Join.Attempt == 2
			}) {
			t.Fatalf("C did not rejoin at review after A passed %s: %+v, effects %+v", states[0].Tasks[0].PassedHead, c, effects[0])
		}
	}

	earlyCritic := caseAttesting()
	earlyCritic.Tasks = earlyCritic.Tasks[:3]
	early := &earlyCritic.Tasks[2]
	early.Line = []workflow.LineStep{
		{Phase: workflow.StepPhase, Role: genCritic, Claim: genClaim(genCritic), Type: workflow.TypeReview, Attests: true},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
		early.Line[0],
	}
	early.Needs, early.AttestationTargets = []string{"b"}, []string{"b"}
	early.JoinedHead, early.JoinedInputs = "c1", []workflow.Input{{Key: "b", Head: "b1"}}
	earlyCritic.Runs = append(earlyCritic.Runs[:2], caseRun("c", 1, genCritic, 1))
	earlyCritic.Runs[2].ReviewType = true
	passCritic := caseReport("critic-pass", genCritic, 1, workflow.VerdictPass, "review passed", "")
	passCritic.Task, passCritic.Commit = "c", "c1"

	rejoinLateTester := listedRejoin("")
	rejoinLateTester.Tasks[2].Line = slices.Clone(early.Line)
	rejoinLateTester.Evidence = nil

	storedEarlyTester := func() workflow.State {
		s := caseAttesting()
		s.Tasks = s.Tasks[:3]
		s.Tasks[0].PassedHead, s.Tasks[0].JoinedHead = "a2", "a2"
		c := &s.Tasks[2]
		c.Line = []workflow.LineStep{c.Line[0], s.Tasks[1].Line[0]}
		c.At, c.State, c.PassedHead, c.JoinedHead = 2, workflow.TaskPassed, "c1", "c1"
		c.Needs, c.AttestationTargets = []string{"a"}, []string{"a"}
		c.JoinedInputs = []workflow.Input{{Key: "a", Head: "a1"}}
		s.Runs = append(s.Runs[:3], caseRun("c", 2, workflow.Implementer, 2))
		s.Evidence = []workflow.Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1,
			SourceHead: "a1", ReadHead: "a1", Verdict: workflow.VerdictPass}}
		return s
	}
	passFallback := passC
	passFallback.Entry, passFallback.Commit = 2, "c2"
	passFallback.Read = workflow.AttestationRead{Task: "c", Position: 1, Entry: 2, Attempt: 2, Head: "c2",
		Inputs: []workflow.Input{{Key: "a", Head: "a2"}}}

	refusesFailedTask := func(start workflow.State, code string) func(*testing.T, []workflow.State, [][]workflow.Effect) {
		return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			t.Helper()
			wantKinds(t, "the failed-task report", effects[0], workflow.EffectRefuse)
			if got := effects[0][0].Refuse.Code; got != code {
				t.Fatalf("the failed-task report was refused with %q, want %q", got, code)
			}
			want := start
			want.LastEffect++
			if !reflect.DeepEqual(states[0], want) {
				t.Fatal("the refused report changed workflow state beyond issuing the refusal")
			}
		}
	}

	reviewPull := workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", Repo: "o/r", Number: 7, MergeState: workflow.MergeStateClean}
	linkedRejects := caseReviewing(workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}, reviewPull, false)
	linkedRejects.Linked = []workflow.PullRequest{{State: workflow.PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9,
		Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "l1", Body: "fix the linked one"}}}
	// The same linked request for changes on a draft: the round leaves the draft out (mergesInRound),
	// so the approval of the own pull request moves the task on to its retro.
	draftRejects := caseReviewing(workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}, reviewPull, false)
	draftRejects.Linked = []workflow.PullRequest{{State: workflow.PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9, Draft: true,
		Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "l1", Body: "fix the linked one"}}}

	conflicting := caseReviewing(workflow.ReviewDecision{}, workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", Repo: genRepo,
		Number: 42, ConflictingHead: "h2"}, false)
	conflicting.Owed = []workflow.Owed{{Effect: 1, Claim: genClaim(workflow.Reviewer), Task: "a", Place: 4, Role: workflow.Reviewer, Entry: 1}}
	conflicting.LastEffect = 1

	merger := caseReport("merger", workflow.Merger, 1, "", "merged", "")
	merger.Commit = "m1"
	repeat := merger
	repeat.Key, repeat.Serving, repeat.Entry, repeat.ClaimHolds = "merger-again", 0, 0, "this claim holds no task at all"

	heldPull := func(head string) workflow.PullRequest {
		return workflow.PullRequest{State: workflow.PullRequestOpen, Head: head, Repo: genRepo, Number: 42, Branch: "legion/LEG-7",
			WorkingCopy: `"$LEGION_WORKSPACE"`}
	}
	held := caseAt(2, false)
	held.PullRequest, held.Implementer = heldPull("h1"), genClaim(workflow.Implementer)
	unread := caseReport("implementer", workflow.Implementer, 1, "", "implemented", caseImplBody)
	unread.GitHubUnread = true
	pullAt := func(at core.Time, head string) workflow.Event {
		return workflow.NewPullRequest(at, workflow.PullRequestEvent{Task: "a", PullRequest: heldPull(head), Tells: true})
	}
	// heldOnMain is held with its passed head h0 on main outside its own pull request (PassedHeadOnMain).
	heldOnMain := caseAt(2, false)
	heldOnMain.PullRequest, heldOnMain.Implementer = heldPull("h1"), genClaim(workflow.Implementer)
	heldOnMain.Tasks[0].PassedHead, heldOnMain.Tasks[0].PassedHeadOnMain = "h0", true
	settledAt := func(at core.Time, state string) workflow.Event {
		pr := heldPull("h7")
		pr.State = state
		return workflow.NewPullRequest(at, workflow.PullRequestEvent{Task: "a", PullRequest: pr, Tells: true})
	}

	noPull := caseAt(2, false)
	noPull.PullRequest = workflow.PullRequest{}
	closedPull := caseAt(2, false)
	closedPull.PullRequest = workflow.PullRequest{State: workflow.PullRequestClosed, Repo: genRepo, Number: 42}
	// The pull request #42 of the held-completion webhooks at h7: merged into another issue's branch, merged to main,
	// and closed without merging.
	mergedOtherH7 := workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h7", Repo: genRepo, Number: 42, MergedIntoIssueBase: true}
	mergedMainH7 := workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h7", Repo: genRepo, Number: 42}
	closedH7 := workflow.PullRequest{State: workflow.PullRequestClosed, Head: "h7", Repo: genRepo, Number: 42}
	implemented := caseReport("implementer", workflow.Implementer, 1, "", "implemented", caseImplBody)
	mergedOther := caseAt(2, false)
	mergedOther.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h7", Repo: genRepo, Number: 42,
		MergedIntoIssueBase: true}
	mergedToMain := caseAt(2, false)
	mergedToMain.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h7", Repo: genRepo, Number: 42}
	mergedInto := caseAt(2, false)
	mergedInto.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h2", Repo: genRepo, Number: 42,
		MergedIntoIssueBase: true}

	testingOpen := caseAt(3, false)
	testingOpen.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "todo"}}
	// ungivenAcceptance is caseWorkerAcceptance with task b, a's acceptance run never given.
	ungivenAcceptance := func() workflow.State {
		s := caseWorkerAcceptance(true)
		s.Runs[1].Given = false
		return s
	}
	busy := caseAt(3, false)
	busy.Tasks = append(busy.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning,
		Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)}}})
	highEntry := caseAt(3, false)
	highEntry.Entries = []workflow.RoleEntry{{Role: workflow.Reviewer, Entry: 9}}
	resent := l15
	stale := caseReport("stale", workflow.Tester, 1, workflow.VerdictPass, "tests pass", caseTestBody)
	stale.Commit = "old"
	// The task's own pull request is the state's, as the loader gives both for an event of the task.
	merged := caseAt(3, false)
	merged.Tasks[0].Line = append(merged.Tasks[0].Line[:3:3], workflow.LineStep{
		Phase: workflow.Merging, Role: workflow.Merger, Claim: genClaim(workflow.Merger)})
	merged.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Repo: "o/r", Number: 7}
	merged.Tasks[0].PullState, merged.Tasks[0].PullRepo, merged.Tasks[0].PullNumber = workflow.PullRequestMerged, "o/r", 7
	heldMerge := merged
	heldMerge.CloseHeld = true
	otherBase := merged
	otherBase.PullRequest.MergedIntoIssueBase = true
	otherBase.Tasks = slices.Clone(merged.Tasks)
	otherBase.Tasks[0].PullMergedIntoIssueBase = true
	treeMerge := merged
	treeMerge.Beneath = []string{"LEG-8"}

	// INFRA-6532, the copy's FlagOutlivesHead: a at its implementer, its passed head on main by another
	// route (PassedHeadOnMain), passes at h2; at h1 the pass records a new passed head.
	passedAgain := func(head string) workflow.State {
		s := caseAt(2, false)
		s.Attests = true
		s.Tasks[0].PassedHead, s.Tasks[0].PassedHeadOnMain = head, true
		return s
	}
	implPass := caseReport("implementer", workflow.Implementer, 1, "", "implemented", caseImplBody)

	cases := []stepCase{
		{
			name: "merge_and_retro_held_by_child", start: treeMerge, events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "tree holds merge", effects[0], workflow.EffectNotice, workflow.EffectNotice, workflow.EffectEndStep)
				if states[0].Tasks[0].State != workflow.TaskHeldForChildren ||
					!strings.Contains(effects[0][1].Notice.Why, "before its merge and its retro") {
					t.Fatalf("tree hold state/effects: %+v %+v", states[0].Tasks[0], effects[0])
				}
			},
		},
		{
			name: "merged_pull_taken", start: merged, events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "take merge", effects[0], workflow.EffectNotice, workflow.EffectTakeMerge, workflow.EffectEndStep)
				if states[0].Tasks[0].State != workflow.TaskVerifying || effects[0][1].Merge.Number != 7 {
					t.Fatalf("take merge state/effects: %+v %+v", states[0].Tasks[0], effects[0])
				}
			},
		},
		{
			name: "merged_pull_close_held", start: heldMerge, events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "held merge", effects[0], workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectNotice, workflow.EffectTellCloseHolds, workflow.EffectEndStep)
				if states[0].Tasks[0].State != workflow.TaskRunning || effects[0][3].Merge.Number != 7 {
					t.Fatalf("held merge state/effects: %+v %+v", states[0].Tasks[0], effects[0])
				}
			},
		},
		{
			name: "merged_other_issue_base", start: otherBase, events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "other issue base", effects[0], workflow.EffectNotice, workflow.EffectEndStep)
				if states[0].Tasks[0].State != workflow.TaskRunning || states[0].Tasks[0].At != 4 {
					t.Fatalf("other issue base state: %+v", states[0].Tasks[0])
				}
			},
		},
		{
			// x's own #31 merged to main, m's own #32 open: m's merger is owed, no merge taken.
			name: "take_merge_own_pull_request", start: takeOwnStart(workflow.PullRequestMerged, workflow.PullRequestOpen),
			events: []workflow.Event{workflow.NewReport(200, takeOwnReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				takeOwnCheck(t, states[0], effects[0], workflow.TaskRunning, nil)
			},
		},
		{
			// m's own #32 merged to main while the state holds x's open #31: the move takes #32.
			name: "take_merge_own_pull_request_merged", start: takeOwnStart(workflow.PullRequestOpen, workflow.PullRequestMerged),
			events: []workflow.Event{workflow.NewReport(200, takeOwnReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				takeOwnCheck(t, states[0], effects[0], workflow.TaskVerifying, &workflow.PullRequestKey{Repo: "o/r", Number: 32})
			},
		},
		{
			name: "busy_agent_holds_start", start: busy, events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "busy agent", effects[0], workflow.EffectAwaitAgent, workflow.EffectOpen, workflow.EffectNotice, workflow.EffectEndStep)
				if states[0].Tasks[0].Wait != workflow.WaitAgent || effects[0][0].Owe.Entry != 0 {
					t.Fatalf("busy agent state and owe: %+v %+v", states[0].Tasks[0], effects[0][0].Owe)
				}
			},
		},
		{
			name: "recorded_entry_sets_floor", start: highEntry, events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, _ []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "recorded entry", effects[0], workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectNotice, workflow.EffectEndStep)
				if effects[0][0].Owe.Entry != 10 {
					t.Fatalf("entry = %d, want 10", effects[0][0].Owe.Entry)
				}
			},
		},
		{
			name: "stale_entry_resent_without_open", start: resent, events: []workflow.Event{workflow.NewReport(200, stale)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "resent entry", effects[0], workflow.EffectOweEntry, workflow.EffectRefuse)
				if !effects[0][0].Owe.Resent || !reflect.DeepEqual(states[0].Owed, resent.Owed) ||
					effects[0][1].Refuse.Code != "HANDOFF_STALE_ENTRY" {
					t.Fatalf("resent entry state/effects: %+v %+v", states[0], effects[0])
				}
			},
		},
		{
			name:  "l15_behind_entry_answers",
			start: l15,
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-entry-1", workflow.Tester, 1, workflow.VerdictPass,
				"tests pass", caseTestBody))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the report behind its entry", effects[0], workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectNotice, workflow.EffectEndStep)
				s, closed, owed, finished := states[0], effects[0][0].Close, effects[0][1].Owe, effects[0][3].Notice
				if s.Tasks[0].At != 4 || s.MovedAt != 200 || owed.Role != workflow.Reviewer || closed.Episode != 7 ||
					closed.Outcome != core.Advanced || finished.Kind != workflow.NoticePhaseFinished ||
					finished.Role != workflow.Tester || finished.Place != 3 {
					t.Fatalf("the report behind its entry left task a at %d, moved at %d, owed %q, closed %+v and told %+v; want 4, 200, the reviewer, episode 7 advanced and the tester's place 3 finished",
						s.Tasks[0].At, s.MovedAt, owed.Role, closed, finished)
				}
			},
		},
		{
			// No task stops (NoStop, cc1283c4): the auditor's fail names no step and no step of the type
			// implementation stands before it, so its step runs again itself.
			name:   "n3_failed_report_runs_its_step_again",
			start:  auditing,
			events: []workflow.Event{workflow.NewReport(200, caseReport("auditor-fail", genAuditor, 1, workflow.VerdictFail, "audited", ""))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				task, end := states[0].Tasks[0], effects[0][len(effects[0])-1]
				if task.State != workflow.TaskRunning || task.At != 1 || task.Pass != auditing.Tasks[0].Pass+1 ||
					end.Kind != workflow.EffectEndStep ||
					end.Step.Result != workflow.ResultFailed || end.Step.ReturnedTo != 1 ||
					slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
						return f.Kind == workflow.EffectOpen && f.Open.Kind != workflow.ObligationStep
					}) {
					t.Fatalf("the fail left task a %+v and answered %+v; want it running again at step 1, "+
						"its run ended failed returning to 1, and no obligation but a step opened", task, effects[0])
				}
			},
		},
		{
			name:   "attest_failure_returns_input",
			start:  caseAttesting(),
			events: []workflow.Event{workflow.NewReport(200, failA)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the attester's failure of input a", effects[0], workflow.EffectTell, workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectEndStep)
				s, tell, owed := states[0], effects[0][0].Tell, effects[0][1].Owe
				if tell.Claim != "LEG-7/impl-d" || tell.Task != "d" || owed.Task != "a" || owed.Failed.Input != "a" || owed.Failed.Head != "a1" ||
					!owed.MovedBack || s.Tasks[0].State != workflow.TaskRunning || s.Tasks[2].Wait != workflow.WaitAttestation || len(s.Told) != 1 {
					t.Fatalf("the failure told %+v, owed %+v and left a %s, c waiting %q, %d told; want d told, a's work owed back with its failure at a1, a running, c waiting for attestation and one head told",
						tell, owed, s.Tasks[0].State, s.Tasks[2].Wait, len(s.Told))
				}
			},
		},
		{
			name:   "attest_explicit_target",
			start:  selectedC,
			events: []workflow.Event{workflow.NewReport(200, passC)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				want := []workflow.Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1,
					SourceHead: "a1", ReadHead: "c1", Verdict: workflow.VerdictPass, Report: "rec-c-pass"}}
				if got := states[0].Evidence; !slices.Equal(got, want) {
					t.Fatalf("the pass recorded evidence %+v, want %+v", got, want)
				}
				if !slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectEndStep && f.Step.Task == "c" && f.Step.Result == workflow.ResultPassed
				}) {
					t.Fatalf("the pass answered %+v, want the end of c's passed step", effects[0])
				}
			},
		},
		{
			name:   "early_critic_attests_no_work",
			start:  earlyCritic,
			events: []workflow.Event{workflow.NewReport(200, passCritic)},
			check: func(t *testing.T, states []workflow.State, _ [][]workflow.Effect) {
				if got := states[0]; len(got.Evidence) != 0 || got.Tasks[2].At != 2 {
					t.Fatalf("critic's pass recorded %+v and moved c to %d, want no evidence and place 2", got.Evidence, got.Tasks[2].At)
				}
			},
		},
		{
			name:   "attest_own_and_listed_work",
			start:  ownPlusListed,
			events: []workflow.Event{workflow.NewReport(200, passOwnPlusListed)},
			check: func(t *testing.T, states []workflow.State, _ [][]workflow.Effect) {
				want := []workflow.Attestation{
					{Task: "a", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: workflow.VerdictPass, Report: "rec-c-pass"},
					{Task: "c", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "c1", ReadHead: "c1", Verdict: workflow.VerdictPass, Report: "rec-c-pass"},
				}
				if got := states[0].Evidence; !slices.Equal(got, want) {
					t.Fatalf("evidence = %+v, want %+v", got, want)
				}
			},
		},
		{
			name:   "attest_listed_failure_keeps_own_work",
			start:  ownPlusListed,
			events: []workflow.Event{workflow.NewReport(200, failListed)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				a, c := states[0].Tasks[0], states[0].Tasks[2]
				if a.State != workflow.TaskRunning || a.Pass != 1 || c.At != 2 || c.Wait != workflow.WaitAttestation ||
					!slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
						return f.Kind == workflow.EffectOweTask && f.Owe.Task == "a" && f.Owe.Failed.Input == "a"
					}) {
					t.Fatalf("listed failure kept a %s at pass %d, c at step %d waiting for %q, with effects %+v", a.State, a.Pass, c.At, c.Wait, effects[0])
				}
			},
		},
		{
			name:   "repair_of_failed_listed_input_reruns_earlier_attester",
			start:  listedRejoin(workflow.WaitAttestation),
			events: []workflow.Event{workflow.NewSettle(300)},
			check:  checkListedRejoin,
		},
		{
			name: "changed_listed_input_rejoins_at_current_place_before_implementation",
			start: func() workflow.State {
				s := listedRejoin("")
				c := &s.Tasks[2]
				c.At = 2
				c.Line[0], c.Line[2] = c.Line[2], c.Line[0]
				return s
			}(),
			events: []workflow.Event{workflow.NewSettle(300)},
			check:  checkListedRejoin,
		},
		{
			name:   "changed_listed_input_rejoins_before_report",
			start:  listedRejoin(""),
			events: []workflow.Event{workflow.NewSettle(300)},
			check:  checkListedRejoin,
		},
		{
			name:   "stale_listed_input_read_refuses_and_rejoins",
			start:  listedRejoin(""),
			events: []workflow.Event{workflow.NewReport(300, staleListedReport)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				checkListedRejoin(t, states, effects)
				if len(states[0].Applied) != 0 || !slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectRefuse && f.Refuse.Code == "ATTESTATION_STALE_READ"
				}) {
					t.Fatalf("the stale report was not refused unspent: %+v", effects[0])
				}
			},
		},
		{
			name: "changed_listed_input_already_at_joined_head_still_rejoins",
			start: func() workflow.State {
				s := listedRejoin("")
				s.Tasks[0].PassedHead = "c1"
				return s
			}(),
			events: []workflow.Event{workflow.NewReport(300, staleListedReport)},
			check:  checkListedRejoin,
		},
		{
			name:   "moved_listed_head_rejoins_tester_not_early_critic",
			start:  rejoinLateTester,
			events: []workflow.Event{workflow.NewReport(300, staleListedReport)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				c := states[0].Tasks[2]
				if c.At != 3 || c.Wait != workflow.WaitJoin || c.PassedHead != "c1" ||
					!slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
						return e.Kind == workflow.EffectJoin && e.Join.Task == "c" && e.Join.Place == 3 && e.Join.Role == workflow.Tester
					}) || slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectOweTask && e.Owe.Task == "c"
				}) {
					t.Fatalf("C should rejoin at its tester without restarting an earlier step: %+v, effects %+v", c, effects[0])
				}
			},
		},
		{
			name:   "stored_early_tester_rejoins_after_implementation",
			start:  storedEarlyTester(),
			events: []workflow.Event{workflow.NewSettle(200)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				c := states[0].Tasks[2]
				if c.At != 1 || c.Wait != workflow.WaitJoin || !slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectJoin && e.Join.Task == "c" && e.Join.Role == workflow.Tester
				}) {
					t.Fatalf("C did not rejoin at its only tester: %+v, effects %+v", c, effects[0])
				}
			},
		},
		{
			name: "stored_early_tester_pass_preserves_completed_implementation",
			start: func() workflow.State {
				s := storedEarlyTester()
				c := &s.Tasks[2]
				c.At, c.State, c.JoinAttempt, c.JoinedHead, c.PullHead = 1, workflow.TaskRunning, 2, "c2", "c2"
				c.JoinedInputs = []workflow.Input{{Key: "a", Head: "a2"}, {Key: "read:c.attestation-replay", Head: "2"}}
				s.PullRequest.Head = "c2"
				s.Runs = append(s.Runs, caseRun("c", 1, workflow.Tester, 2))
				return s
			}(),
			events: []workflow.Event{workflow.NewReport(300, passFallback)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				c := states[0].Tasks[2]
				if c.At != 2 || c.State != workflow.TaskPassed || c.PassedHead != "c1" ||
					slices.ContainsFunc(effects[0], func(e workflow.Effect) bool {
						return e.Kind == workflow.EffectOweTask && e.Owe.Task == "c"
					}) {
					t.Fatalf("C did not preserve its already passed implementation: %+v, effects %+v", c, effects[0])
				}
			},
		},
		{
			name:   "attest_explicit_target_refuses_unselected_need",
			start:  selectedC,
			events: []workflow.Event{workflow.NewReport(200, failB)},
			check:  refusesFailedTask(selectedC, "FAILED_TASK_INVALID"),
		},
		{
			name:   "attest_explicit_empty_refuses_failed_need",
			start:  noTargetsC,
			events: []workflow.Event{workflow.NewReport(200, failA)},
			check:  refusesFailedTask(noTargetsC, "FAILED_TASKS_UNEXPECTED"),
		},
		{
			name:   "attest_pass_against_a_run_of_entry_0",
			start:  runZero,
			events: []workflow.Event{workflow.NewReport(200, passRunZero)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if slices.ContainsFunc(effects[0], func(f workflow.Effect) bool { return f.Kind == workflow.EffectRefuse }) {
					t.Fatalf("the pass against a run of entry 0 answered %+v; want it taken", effects[0])
				}
				if c := states[0].Tasks[2]; c.State != workflow.TaskPassed && c.State != workflow.TaskDone {
					t.Fatalf("the pass left c %s; want it passed", c.State)
				}
			},
		},
		{
			name:   "review_linked_changes_return",
			start:  linkedRejects,
			events: []workflow.Event{workflow.NewReport(200, caseReviewer())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the round a linked pull request rejects", effects[0], workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectNotice, workflow.EffectEndStep)
				s, owed, ended := states[0], effects[0][0].Owe, effects[0][3].Step
				if owed.Reason != "fix the linked one" || owed.Place != 2 || !owed.MovedBack || s.Tasks[0].Pass != linkedRejects.Tasks[0].Pass+1 ||
					ended.Result != workflow.ResultFailed || ended.ReturnedTo != 2 {
					t.Fatalf("the rejected round owed %+v, ended %+v and left Pass %d; want the implementer owed with the linked review's words, the reviewer's run ended failed to place 2, Pass raised by one",
						owed, ended, s.Tasks[0].Pass)
				}
			},
		},
		{
			name:   "review_linked_draft_left_out",
			start:  draftRejects,
			events: []workflow.Event{workflow.NewReport(200, caseReviewer())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the round a linked draft's request for changes is left out of", effects[0], workflow.EffectOweTask,
					workflow.EffectOpen, workflow.EffectNotice, workflow.EffectEndStep)
				if s, owed := states[0], effects[0][0].Owe; owed.Place != 5 || owed.MovedBack || s.Tasks[0].At != 5 ||
					s.Tasks[0].Pass != draftRejects.Tasks[0].Pass {
					t.Fatalf("the round with a linked draft owed %+v and left a at %d, Pass %d; want the retro owed at place 5, not moved back, Pass unchanged",
						owed, s.Tasks[0].At, s.Tasks[0].Pass)
				}
			},
		},
		{
			name:   "techread_defers_stuck_notice",
			start:  conflicting,
			events: []workflow.Event{workflow.NewReport(200, caseReviewer())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the undecided completion at the conflicting head", effects[0], workflow.EffectClose, workflow.EffectRound,
					workflow.EffectReadMergeState)
				want := workflow.DeferredStuck{Repo: genRepo, Number: 42, Head: "h2", Record: "rec-review", Version: 1}
				if got := states[0].Rows[3].Decision.Deferred; got != want || effects[0][2].Read != (workflow.PullRequestKey{Repo: genRepo, Number: 42}) {
					t.Fatalf("the completion deferred %+v and read %+v; want %+v and %s#42", got, effects[0][2].Read, want, genRepo)
				}
			},
		},
		{
			name:   "merger_receipt_answers_repeat",
			start:  caseVerifying(),
			events: []workflow.Event{workflow.NewReport(200, merger), workflow.NewReport(300, repeat)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the merger's completion at verifying", effects[0], workflow.EffectClose, workflow.EffectJudgeClose)
				want := []workflow.MergerReceipt{{Claim: genClaim(workflow.Merger), Commit: "m1", Generation: 3, Entry: 1, Task: "a"}}
				refused := states[0]
				refused.LastEffect++
				words := "this completion of LEG-7 was already received: the daemon recorded it as the merger's completion of generation 3; this call changed nothing"
				answer := []workflow.Effect{{ID: refused.LastEffect, Kind: workflow.EffectRefuse,
					Refuse: workflow.Refusal{Status: 409, Code: "HANDOFF_ALREADY_RECORDED", Words: words}}}
				if s := states[0]; len(s.MergerOwed) != 0 || !reflect.DeepEqual(s.Receipts, want) || !reflect.DeepEqual(effects[1], answer) ||
					!reflect.DeepEqual(states[1], refused) {
					t.Fatalf("the completion left MergerOwed %v and receipts %+v, and its repeat answered %+v; want the merger no longer owed, %+v kept, and the repeat refused 409 HANDOFF_ALREADY_RECORDED %q, unspent",
						s.MergerOwed, s.Receipts, effects[1], want, words)
				}
			},
		},
		{
			name:   "held_completion_resumes",
			start:  held,
			events: []workflow.Event{workflow.NewReport(200, unread), pullAt(300, "h3"), pullAt(400, "h2")},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the completion GitHub could not be read for", effects[0], workflow.EffectNotice)
				wantKinds(t, "the pull request at another head", effects[1], workflow.EffectNotice)
				wantKinds(t, "the pull request at the completion's commit", effects[2], workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectNotice, workflow.EffectEndStep)
				if states[1].Tasks[0].At != 2 || states[2].Tasks[0].At != 3 || effects[1][0].Notice.Kind != workflow.NoticePullRequestMissing ||
					states[2].MovedAt != 400 {
					t.Fatalf("the held completion stood at %d after the other head and %d after its own, told %q, moved at %d; want 2, 3, pull-request-missing and 400",
						states[1].Tasks[0].At, states[2].Tasks[0].At, effects[1][0].Notice.Kind, states[2].MovedAt)
				}
			},
		},
		{
			// LEGION 2026-12-18 09:36Z, the copy's HeldCompletion.Cases.held_then_applied: the implementer's
			// completion with no pull request known yet is held, not refused, and the pull request's webhook at
			// its commit, which the loader reads as task a's (atPullRequest), moves it on.
			name:    "held_completion_no_pull_request",
			start:   noPull,
			events:  []workflow.Event{workflow.NewReport(200, implemented), pullAt(300, "h2")},
			between: loadedAt(heldPull("h2")),
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the completion with no pull request known yet", effects[0])
				wantKinds(t, "the pull request at the completion's commit", effects[1], workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectNotice, workflow.EffectEndStep)
				if states[0].Tasks[0].At != 2 || states[0].MovedAt != 200 || len(states[0].Rows) != 2 || states[0].Rows[1].Commit != "h2" ||
					states[1].Tasks[0].At != 3 {
					t.Fatalf("the completion left a at %d, moved at %d, with rows %+v, and the pull request left a at %d; want 2, 200, the implementer's row at h2, and 3",
						states[0].Tasks[0].At, states[0].MovedAt, states[0].Rows, states[1].Tasks[0].At)
				}
			},
		},
		{
			// LEGION 2026-12-18 09:36Z, the copy's HeldCompletion.Cases.closed_refused: the implementer's completion
			// on a pull request closed without merging is refused with that reason and records nothing.
			name:   "closed_pull_request_refused",
			start:  closedPull,
			events: []workflow.Event{workflow.NewReport(200, implemented)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the completion on a closed pull request", effects[0], workflow.EffectRefuse)
				want := closedPull
				want.LastEffect = 1
				words := "pull request " + genRepo + "#42 of task a is closed without merging, so this completion cannot move the task; nothing was recorded. " +
					"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again."
				if r := effects[0][0].Refuse; r.Status != 409 || r.Code != "HANDOFF_NO_PULL_REQUEST" || r.Words != words || !reflect.DeepEqual(states[0], want) {
					t.Fatalf("the completion was answered %+v and left %+v; want 409 HANDOFF_NO_PULL_REQUEST %q and the state as it was but for LastEffect 1",
						r, states[0], words)
				}
			},
		},
		{
			// LEGION 2026-12-18 16:29Z, the copy's HeldCompletion.Cases.merged_other_head_ends_hold: the completion held
			// at h2 ends when the pull request, which the loader reads as task a's, merges into another issue's branch at
			// h7: the implementer is owed again at place 2 with the words naming h7 and no report, and the held run ends
			// failed, returned to place 2.
			name:  "held_completion_merged_other_head",
			start: noPull,
			events: []workflow.Event{workflow.NewReport(200, implemented),
				workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", Tells: true, PullRequest: mergedOtherH7})},
			between: loadedAt(mergedOtherH7),
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the merge at another head", effects[1], workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectEndStep)
				words := "pull request " + genRepo + "#42 of task a is merged at head h7, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " +
					"If h7 holds your work, complete again with a report whose head is h7; otherwise open a pull request of the task's branch to its base and complete again."
				o, end := effects[1][0].Owe, effects[1][2].Step
				if o.Place != 2 || o.Role != workflow.Implementer || o.Reason != words || o.Report != (workflow.Handoff{}) ||
					end.Result != workflow.ResultFailed || end.ReturnedTo != 2 || states[1].Tasks[0].At != 2 {
					t.Fatalf("the merge at h7 owed %+v and ended %+v, leaving a at %d; want the implementer owed at 2 with %q and no report, the held run failed and returned to 2",
						o, end, states[1].Tasks[0].At, words)
				}
			},
		},
		{
			// LEGION 2026-12-18 20:12Z, the copy's HeldCompletion.Cases.merged_to_main_applies: the completion held at h2
			// ends when the pull request, which the loader reads as task a's, merges to main at h7 by applying the task's
			// step as work on main: a moves on to place 3, its passed head h7, and the implementer's row keeps h2.
			name:  "held_completion_merged_to_main",
			start: noPull,
			events: []workflow.Event{workflow.NewReport(200, implemented),
				workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", Tells: true, PullRequest: mergedMainH7})},
			between: loadedAt(mergedMainH7),
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				for _, f := range effects[1] {
					if f.Kind == workflow.EffectRefuse || f.Kind == workflow.EffectOweTask && f.Owe.Role == workflow.Implementer {
						t.Fatalf("the merge to main at h7 emitted %+v; want the hold ended as work on main, with no refusal and no implementer owed", f)
					}
				}
				if a := states[1].Tasks[0]; a.At != 3 || a.PassedHead != "h7" {
					t.Fatalf("the merge to main at h7 left a at %d with passed head %q; want 3 and h7", a.At, a.PassedHead)
				}
			},
		},
		{
			// The copy's applyOnMain: the loader computes PassedHeadOnMain at the passed head (WF-OM1), so the end of
			// a hold as work on main keeps the fact only at the passed head it was computed at. a holds its completion
			// at h2, its passed head h0 on main outside its own pull request; that pull request merged to main at h7
			// ends the hold at passed head h7, which the loader never read, and the fact falls.
			name:   "held_on_main_merged_drops_on_main_fact",
			start:  heldOnMain,
			events: []workflow.Event{workflow.NewReport(200, unread), settledAt(300, workflow.PullRequestMerged)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[0].Tasks[0]; a.At != 2 {
					t.Fatalf("the completion GitHub could not be read for left a at %d; want it held at 2", a.At)
				}
				if a := states[1].Tasks[0]; a.At != 3 || a.PassedHead != "h7" || a.PassedHeadOnMain {
					t.Fatalf("the merge to main at h7 left a at %d with passed head %q and PassedHeadOnMain %v; want 3, h7 and false",
						a.At, a.PassedHead, a.PassedHeadOnMain)
				}
			},
		},
		{
			// Its control: the pull request closed without merging ends the hold at h0, the head on main the fact was
			// computed at, where it stays.
			name:   "held_on_main_closed_keeps_on_main_fact",
			start:  heldOnMain,
			events: []workflow.Event{workflow.NewReport(200, unread), settledAt(300, workflow.PullRequestClosed)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[1].Tasks[0]; a.At != 3 || a.PassedHead != "h0" || !a.PassedHeadOnMain {
					t.Fatalf("the close left a at %d with passed head %q and PassedHeadOnMain %v; want 3, h0 and true",
						a.At, a.PassedHead, a.PassedHeadOnMain)
				}
			},
		},
		{
			// LEGION 2026-12-18 17:48Z, the copy's HeldCompletion.Cases.closed_after_hold_ends_hold: the completion held
			// at h2 ends when the pull request, which the loader reads as task a's, closes without merging: the
			// implementer is owed again at place 2 with the closed-without-merging words and no report, and the held run
			// ends failed, returned to place 2.
			name:  "held_completion_closed",
			start: noPull,
			events: []workflow.Event{workflow.NewReport(200, implemented),
				workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", Tells: true, PullRequest: closedH7})},
			between: loadedAt(closedH7),
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the close", effects[1], workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectEndStep)
				words := "pull request " + genRepo + "#42 of task a is closed without merging, so this completion cannot move the task; nothing was recorded. " +
					"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again."
				o, end := effects[1][0].Owe, effects[1][2].Step
				if o.Place != 2 || o.Reason != words || o.Report != (workflow.Handoff{}) || end.Result != workflow.ResultFailed ||
					end.ReturnedTo != 2 || states[1].Tasks[0].At != 2 {
					t.Fatalf("the close owed %+v and ended %+v, leaving a at %d; want the implementer owed at 2 with %q and no report, the held run failed and returned to 2",
						o, end, states[1].Tasks[0].At, words)
				}
			},
		},
		{
			// LEGION 2026-12-18 15:40Z, the copy's HeldCompletion.Cases.merged_other_head_refused: a pull request merged
			// into another issue's branch at h7 holds no completion at h2; it is refused with words naming h7.
			name:   "merged_other_head_refused",
			start:  mergedOther,
			events: []workflow.Event{workflow.NewReport(200, implemented)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the completion at another head than the merged one", effects[0], workflow.EffectRefuse)
				want := mergedOther
				want.LastEffect = 1
				words := "pull request " + genRepo + "#42 of task a is merged at head h7, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " +
					"If h7 holds your work, complete again with a report whose head is h7; otherwise open a pull request of the task's branch to its base and complete again."
				if r := effects[0][0].Refuse; r.Status != 409 || r.Code != "HANDOFF_NO_PULL_REQUEST" || r.Words != words || !reflect.DeepEqual(states[0], want) {
					t.Fatalf("the completion was answered %+v and left %+v; want 409 HANDOFF_NO_PULL_REQUEST %q and the state as it was but for LastEffect 1",
						r, states[0], words)
				}
			},
		},
		{
			// A pull request merged to main at h7 holds no completion at h2; it is refused with words naming h7
			// and the route that works (tell the architect, stop_task, plan version).
			name:   "merged_to_main_other_head_refused",
			start:  mergedToMain,
			events: []workflow.Event{workflow.NewReport(200, implemented)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the completion at another head than the one merged to main", effects[0], workflow.EffectRefuse)
				want := mergedToMain
				want.LastEffect = 1
				words := "pull request " + genRepo + "#42 of task a is merged at head h7, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " +
					"If h7 holds your work, complete again with a report whose head is h7; otherwise tell your architect what h7 lacks: it stops task a with stop_task, then gives a plan version with a new task in its place for that work."
				if r := effects[0][0].Refuse; r.Status != 409 || r.Code != "HANDOFF_NO_PULL_REQUEST" || r.Words != words || !reflect.DeepEqual(states[0], want) {
					t.Fatalf("the completion was answered %+v and left %+v; want 409 HANDOFF_NO_PULL_REQUEST %q and the state as it was but for LastEffect 1",
						r, states[0], words)
				}
			},
		},
		{
			// LEGION 2026-12-18 15:40Z, the copy's HeldCompletion.Cases.merged_own_head_applies: at the merged head the
			// completion applies, whichever branch the pull request merged into.
			name:   "merged_into_issue_branch_applies",
			start:  mergedInto,
			events: []workflow.Event{workflow.NewReport(200, implemented)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the completion at the merged head", effects[0], workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectNotice, workflow.EffectEndStep)
				if states[0].Tasks[0].At != 3 {
					t.Fatalf("the completion at the merged head left a at %d, want 3", states[0].Tasks[0].At)
				}
			},
		},
		{
			name:   "tree_open_child_holds_start",
			start:  testingOpen,
			events: []workflow.Event{workflow.NewReport(200, testerFail)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the tester's fail with an open child", effects[0], workflow.EffectAwaitChildren, workflow.EffectNotice,
					workflow.EffectEndStep)
				s := states[0]
				if s.Tasks[0].State != workflow.TaskAwaitingChildren || s.ChildrenWait.Start != workflow.Implementing ||
					s.ChildrenWaitedAt != 200 || effects[0][1].Notice.Kind != workflow.NoticeAwaitingChildren || !s.Runs[0].BeforeWait {
					t.Fatalf("the fail left task a %s, the wait %+v at %d, told %q; want it awaiting children at implementing since 200, every run before the wait",
						s.Tasks[0].State, s.ChildrenWait, s.ChildrenWaitedAt, effects[0][1].Notice.Kind)
				}
			},
		},
		{
			// cybermonklabs/legion#9982, the copy's Witnesses/OwnHeadRead.lean merged_head_is_read: c passed at
			// head-c, its pass carrying its join's input a@head-a, its pull request merged at head-c, and no read
			// of head-c. A merge proves no head: the settle keeps c passed and asks the read.
			name:   "merged_head_is_read",
			start:  mergedUnreadHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged head no read covered", effects[0], workflow.EffectReadInputs)
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed || effects[0][0].Inputs.Task != "c" {
					t.Fatalf("the settle left c %s and asked the read of %q; want c passed and its read asked", c.State,
						effects[0][0].Inputs.Task)
				}
			},
		},
		{
			// LEGION 2026-12-16 22:36Z, the copy's read_lacking_input_returns: the read of c's head lacks a and c's
			// pull request is open: the settle returns c to its implementation step, its start owed.
			name:   "read_lacking_input_returns",
			start:  lackingReadHead(workflow.PullRequestOpen),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a head whose read lacks an input", effects[0], workflow.EffectOweTask, workflow.EffectOpen)
				if c := states[0].Tasks[1]; c.State != workflow.TaskRunning || c.Pass != 1 {
					t.Fatalf("the settle left c %s at Pass %d; want it returned, running at Pass 1", c.State, c.Pass)
				}
			},
		},
		{
			// LEGION 22:42Z, the copy's read_lacking_input_keeps_passed: the same, c's pull request merged: c
			// stands as on main, neither done nor returned, and no read is asked again.
			name:   "merged_outside_stands",
			start:  lackingReadHead(workflow.PullRequestMerged),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged head whose read lacks an input", effects[0])
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed || c.Pass != 0 {
					t.Fatalf("the settle left c %s at Pass %d; want it passed, not returned", c.State, c.Pass)
				}
			},
		},
		{
			// LEGION 2026-12-18 00:51Z and 03:00Z, the copy's onMain: the same as merged_outside_stands, but c's own pull
			// request is open and a person put its passed head on main by another route (PassedHeadOnMain). c's work
			// is on main, so it stands: neither done nor returned. The comparison sees the field only where the codec
			// writes it: with a false placeholder the copy returns c while Go keeps it.
			name:   "on_main_outside_pull_request_stands",
			start:  onMainOutsideHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a head on main by another route whose read lacks an input", effects[0])
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed || c.Pass != 0 {
					t.Fatalf("the settle left c %s at Pass %d; want it passed, not returned", c.State, c.Pass)
				}
			},
		},
		{
			// LEGION 22:53Z, the copy's merge_gate_lacking_returns: m merges and waits at the merge's gate, the read
			// of its head lacking a: the gate stays shut and the settle returns m to its implementation step.
			name:   "merge_gate_lacking_returns",
			start:  gateLackingHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a gate whose read lacks an input", effects[0], workflow.EffectOweTask, workflow.EffectOpen)
				if m := states[0].Tasks[1]; m.State != workflow.TaskRunning || m.At != 1 || m.Pass != 1 || m.Wait != "" {
					t.Fatalf("the settle left m %s at %d, Pass %d, wait %q; want it returned to 1 at Pass 1", m.State, m.At,
						m.Pass, m.Wait)
				}
			},
		},
		{
			// LEGION 2026-12-17 04:13Z, the copy's Witnesses/MergedGate.lean merged_lacking_moves: the same, m's own
			// pull request merged to main, as the issue's: m stands as merged at the gate, and its merge takes the
			// merge already made: m is verifying at its merge.
			name:   "merged_gate_lacking_moves",
			start:  gateMergedHead(false, true),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged gate whose read lacks an input", effects[0], workflow.EffectNotice,
					workflow.EffectTakeMerge, workflow.EffectEndStep)
				if m := states[0].Tasks[1]; m.State != workflow.TaskVerifying || m.At != 2 {
					t.Fatalf("the settle left m %s at %d; want it verifying at its merge, 2", m.State, m.At)
				}
			},
		},
		{
			// The spec's R24 at v105, the copy's issue_base_lacking_returns: m's pull request merged into another
			// issue's branch, which is no merge of its work: the settle returns m as merge_gate_lacking_returns.
			name:   "issue_base_gate_lacking_returns",
			start:  gateMergedHead(true, true),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a gate merged into another issue's branch", effects[0], workflow.EffectOweTask,
					workflow.EffectOpen)
				if m := states[0].Tasks[1]; m.State != workflow.TaskRunning || m.At != 1 || m.Pass != 1 {
					t.Fatalf("the settle left m %s at %d, Pass %d; want it returned to 1 at Pass 1", m.State, m.At, m.Pass)
				}
			},
		},
		{
			// The copy's Witnesses/MergedGateUnloaded.lean unloaded_takes_merge: as merged_gate_lacking_moves with no
			// pull request of the issue in the state: the move reads m's own pull request, so it takes m's merge, #7.
			name:   "merged_gate_unloaded_takes_merge",
			start:  gateMergedHead(false, false),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged gate with no pull request loaded", effects[0], workflow.EffectNotice,
					workflow.EffectTakeMerge, workflow.EffectEndStep)
				if m := states[0].Tasks[1]; m.State != workflow.TaskVerifying || m.At != 2 ||
					effects[0][1].Merge != (workflow.PullRequestKey{Repo: "o/r", Number: 7}) {
					t.Fatalf("the settle left m %s at %d and took %v; want it verifying at its merge, 2, taking o/r#7", m.State, m.At,
						effects[0][1].Merge)
				}
			},
		},
		{
			// Main's #9982 rule 7b (22fa0ba1, workflow/attestation.go:867-871, read through onMain), the copy's
			// Witnesses/MergedGate.lean merged_unread_moves: m at its merge's gate, its own pull request #7 merged
			// to main and loaded as the issue's, no read of its head h, a done: the gate asks no read of merged
			// work, and m stands as merged: verifying at its merge. A Go that asks the read at the gate
			// (attest.go mergeAttested before 7b) answers read_attestations first.
			name:   "merged_gate_no_read_moves",
			start:  gateMergedUnread(false),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged gate with no read of its head", effects[0], workflow.EffectNotice,
					workflow.EffectTakeMerge, workflow.EffectEndStep)
				if m := states[0].Tasks[1]; m.State != workflow.TaskVerifying || m.At != 2 {
					t.Fatalf("the settle left m %s at %d; want it verifying at its merge, 2", m.State, m.At)
				}
			},
		},
		{
			// Rule 7b, the copy's Witnesses/Main9982.lean merged_gate_asks_no_read: the same with o running, so the
			// gate stays shut: no read of m's merged head is asked, and nothing moves.
			name:   "merged_gate_shut_asks_no_read",
			start:  gateMergedUnread(true),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a shut merged gate with no read of its head", effects[0])
				if m := states[0].Tasks[1]; m.State != workflow.TaskRunning || m.At != 1 || m.Wait != workflow.WaitAttestation {
					t.Fatalf("the settle left m %s at %d waiting %q; want it waiting for attestation at 1", m.State, m.At, m.Wait)
				}
			},
		},
		{
			// LEGION's decision with CHECK of 2026-12-18 15:28Z (INFRA-3570), the copy's Faults/FirstStartRejoin.lean
			// waits: a first start is a start, not a return. a passed with its head ha; d needs a, attests it, and
			// waits before its first step. The settle's first rejoin clause leaves d (t.At != 0, attest.go:967-969),
			// so d stays at place 0 for the engine's start (workflow.startReady), at Pass 0, and no join names it.
			// A Go without the guard (3e5132c7) rejoins d at its testing place with Pass 1.
			name:   "first_start_not_rejoined",
			start:  firstStartWaits(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if d := states[0].Tasks[1]; d.At != 0 || d.State != workflow.TaskRunning || d.Wait != "" || d.Pass != 0 {
					t.Fatalf("the settle left d %s at %d waiting %q with Pass %d; want it running at 0, waiting for nothing, Pass 0",
						d.State, d.At, d.Wait, d.Pass)
				}
				for _, e := range effects[0] {
					if e.Kind == workflow.EffectJoin && e.Join.Task == "d" {
						t.Fatalf("the settle asked a join of d (attempt %d, reason %q); want none", e.Join.Attempt, e.Join.Reason)
					}
				}
			},
		},
		{
			// A first start is a start, not a return, in either state the settle's first rejoin clause reads
			// (Step.lean guards both states with «at» != 0): x is done at h; q needs x, attests it, implements
			// nothing, its own pull request merged to main, its join stale (x at h0), passed before its first step.
			// The settle leaves q. A Go that guards only the running state rejoins it.
			name:   "first_start_guard_passed_at_0",
			start:  firstStartGuard(workflow.TaskPassed, 0),
			events: []workflow.Event{workflow.NewSettle(100)},
			check:  firstStartGuardLeft(workflow.TaskPassed, 0),
		},
		{
			// The same state past its first step: the stale join rejoins q, its join attempt raised and its join asked.
			name:   "first_start_guard_passed_at_1",
			start:  firstStartGuard(workflow.TaskPassed, 1),
			events: []workflow.Event{workflow.NewSettle(100)},
			check:  firstStartGuardRejoined,
		},
		{
			// q running before its first step, waiting for nothing: the settle leaves it for the engine's start.
			name:   "first_start_guard_running_at_0",
			start:  firstStartGuard(workflow.TaskRunning, 0),
			events: []workflow.Event{workflow.NewSettle(100)},
			check:  firstStartGuardLeft(workflow.TaskRunning, 0),
		},
		{
			// q running at its first step, waiting for nothing: the stale join rejoins it.
			name:   "first_start_guard_running_at_1",
			start:  firstStartGuard(workflow.TaskRunning, 1),
			events: []workflow.Event{workflow.NewSettle(100)},
			check:  firstStartGuardRejoined,
		},
		{
			// LEGION 2026-12-18 17:14Z, the copy's Faults/LateReportTaken.lean controls: the review returned a, then
			// a's own pull request merged, then c's reviewer reports at c1 with its row uncompleted (late). Main takes
			// such a report (workflow/attestation.go:43-45 at 689380f4), and so does the narrowed row 7
			// (attest.go's !late): the step records it, refusing nothing, and the copy answers the rest of its
			// effects. A Go whose row 7 reads no late (3e5132c7) refuses it FAILED_INPUTS_ON_MAIN.
			name:   "late_report_of_merged_input_taken",
			start:  lateReportOfMergedInput(false),
			events: []workflow.Event{workflow.NewReport(200, lateReviewReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				stepped := false
				for _, e := range effects[0] {
					if e.Kind == workflow.EffectRefuse {
						t.Fatalf("the late report was refused %s; want it taken", e.Refuse.Code)
					}
					stepped = stepped || e.Kind == workflow.EffectReportStep
				}
				if !stepped {
					t.Fatalf("the late report's effects = %+v, want the report's step", effects[0])
				}
			},
		},
		{
			// The control of late_report_of_merged_input_taken: the same state with the reviewer's row completed, so
			// the report is current and row 7 still refuses it (LEGION 2026-12-17 22:48Z, (i)(a)).
			name:   "current_report_of_merged_input_refused",
			start:  lateReportOfMergedInput(true),
			events: []workflow.Event{workflow.NewReport(200, lateReviewReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if len(effects[0]) != 1 || effects[0][0].Kind != workflow.EffectRefuse || effects[0][0].Refuse.Code != "FAILED_INPUTS_ON_MAIN" {
					t.Fatalf("the current report's effects = %+v, want one refusal FAILED_INPUTS_ON_MAIN", effects[0])
				}
			},
		},
		{
			// t's late merger completion of entry 0, where t's line gives the merger no place, under the merger's one
			// claim: the run that claim names is m's, of another task, so the report is read on no run and refused,
			// leaving m's merge row and step alone. A Go that reads the role's newest run takes m's merge row.
			name:   "place_zero_report_shared_claim_refused",
			start:  placeZeroOwnRun("merger", "merger", true),
			events: []workflow.Event{workflow.NewReport(200, placeZeroLateMerger("merger"))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				placeZeroMergeUntouched(t, states[0], effects[0])
				if len(effects[0]) != 1 || effects[0][0].Kind != workflow.EffectRefuse || effects[0][0].Refuse.Code != "HANDOFF_NOT_CURRENT_PHASE" {
					t.Errorf("the report's effects = %+v, want one refusal HANDOFF_NOT_CURRENT_PHASE", effects[0])
				}
			},
		},
		{
			// The same report under a claim of t's own run, m's run claimed by none: it completes t's own row at
			// place 0 and names t's step, and leaves m's alone.
			name:   "place_zero_report_own_claim_takes_own_row",
			start:  placeZeroOwnRun("c", "", true),
			events: []workflow.Event{workflow.NewReport(200, placeZeroLateMerger("c"))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				placeZeroMergeUntouched(t, states[0], effects[0])
				taken := false
				for _, row := range states[0].Rows {
					taken = taken || row.Task == "t" && row.Place == 0 && row.Role == workflow.Merger && row.Completed == 200
				}
				if !taken {
					t.Errorf("the rows = %+v, want t's own row at place 0 completed at 200", states[0].Rows)
				}
			},
		},
		{
			// The merger's one claim names t's own entry (1): the report is read on t's own run, but the entry check
			// reads the merger's newest run, m's of entry 2, and no merger runs at t's phase, so it is refused
			// HANDOFF_NOT_CURRENT_PHASE, unspent, nothing written. A Go that checks the entry against the report's
			// own run takes t's row.
			name:   "place_zero_report_shared_claim_names_own_entry",
			start:  placeZeroOwnRun("merger", "merger", true),
			events: []workflow.Event{workflow.NewReport(200, placeZeroLateMergerAt("merger", 1))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				placeZeroMergeUntouched(t, states[0], effects[0])
				placeZeroRefusedUnspent(t, states[0], effects[0], "HANDOFF_NOT_CURRENT_PHASE")
			},
		},
		{
			// A run can start between the route's read of a report and the core's apply: t's late tester pass names
			// t's entry 1 after m's test step started at entry 2 under the same claim. The entry check reads the
			// tester's newest run, m's, and no tester runs at t's phase, so the pass is refused
			// HANDOFF_NOT_CURRENT_PHASE, unspent, nothing written. A Go that checks the entry against the report's
			// own run completes t's row and spends the key.
			name:   "place_zero_report_newer_run_started_before_apply",
			start:  placeZeroRace(),
			events: []workflow.Event{workflow.NewReport(200, placeZeroLateTester())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				placeZeroRefusedUnspent(t, states[0], effects[0], "HANDOFF_NOT_CURRENT_PHASE")
			},
		},
		{
			// The control: t's merger run is the role's newest (m's merge run has not started), under the merger's
			// one claim at no entry. The read before the fix took it too, and it still completes t's own row and
			// leaves m's alone.
			name:   "place_zero_report_own_run_is_newest",
			start:  placeZeroOwnRun("merger", "merger", false),
			events: []workflow.Event{workflow.NewReport(200, placeZeroLateMerger("merger"))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				placeZeroMergeUntouched(t, states[0], effects[0])
				taken := false
				for _, row := range states[0].Rows {
					taken = taken || row.Task == "t" && row.Place == 0 && row.Role == workflow.Merger && row.Completed == 200
				}
				if !taken {
					t.Errorf("the rows = %+v, want t's own row at place 0 completed at 200", states[0].Rows)
				}
			},
		},
		{
			// At place 0 the step's worker is the claim of the role's newest run, of any task. t's report under its
			// own claim c is read on t's own run, but the merger's newest run is m's under the merger's claim, so it
			// is refused HANDOFF_NOT_THE_STEPS_WORKER, unspent, nothing written. A Go whose worker check reads only the
			// report's own run takes t's row.
			name:   "place_zero_report_newest_run_of_another_claim_refused",
			start:  placeZeroOwnRun("c", "merger", true),
			events: []workflow.Event{workflow.NewReport(200, placeZeroLateMerger("c"))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				placeZeroMergeUntouched(t, states[0], effects[0])
				placeZeroRefusedUnspent(t, states[0], effects[0], "HANDOFF_NOT_THE_STEPS_WORKER")
			},
		},
		{
			// LEGION's decision of 2026-12-18 20:16Z (#10082), the copy's Faults/OnMainStaleJoinSkips.lean controls:
			// ClassifyB's state (TestAnAttesterWhoseOwnPullRequestMergedIsJoinedAgainWhenItsInputPassesAgain,
			// infra-6532/classify-reach-tests 4fe0f349) at the settle after a's pass at head-a1. b tests a, passed at
			// Pass 0, its join holding a at head-a, its own pull request merged to main. The settle's stale-join rejoin
			// takes b, as main's engine does (workflow/attestation.go:672-677 at 689380f4): running at its test,
			// waiting for its join at attempt 2, Pass 1, its pull request merged and passed head kept. A Go whose
			// rejoin skips a task on main (!onMain(t), core/workflow/attest.go) leaves b passed at Pass 0.
			name:   "on_main_stale_join_rejoins",
			start:  onMainStaleJoin(),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				b := states[0].Tasks[1]
				if b.At != 1 || b.State != workflow.TaskRunning || b.Wait != workflow.WaitJoin || b.Pass != 1 ||
					b.JoinAttempt != 2 || b.PullState != workflow.PullRequestMerged || b.PassedHead != "head-b" {
					t.Errorf("the settle left b %s at %d waiting %q, Pass %d, attempt %d, pull request %q, passed head %q; "+
						"want it running at 1, waiting for its join, Pass 1, attempt 2, merged, head-b",
						b.State, b.At, b.Wait, b.Pass, b.JoinAttempt, b.PullState, b.PassedHead)
				}
				asked := false
				for _, e := range effects[0] {
					asked = asked || e.Kind == workflow.EffectJoin && e.Join.Task == "b" && e.Join.Attempt == 2
				}
				if !asked {
					t.Errorf("the settle asked no join of b at attempt 2")
				}
			},
		},
		{
			// LEGION's decision of 2026-12-19 02:28:59Z (#10082), the copy's Faults/OnMainWaitingPasses.lean controls:
			// m tests a and failed it before it ever passed (passed head ""), so it waits for its attestation, its join
			// holding a at head-a, its own pull request merged to main; a passed again at head-a1, and no read of that
			// head and no run of a stands in this generation. The settle's waiting rejoin takes m, as main's engine
			// does (workflow/attestation.go:719 at 6ad3bb3e): running at its test, waiting for its join at attempt 2,
			// Pass 1, merged, passed head ""; the settle's last pass returns a. A Go whose waiting rejoin skips a task on
			// main (!onMain(t), core/workflow/attest.go:1030 at 0d2156a2) moves m on: passed at head "".
			name:   "on_main_waiting_rejoins",
			start:  onMainWaiting(workflow.PullRequestMerged),
			events: []workflow.Event{workflow.NewSettle(300)},
			check:  waitingRejoined(workflow.PullRequestMerged),
		},
		{
			// The control of on_main_waiting_rejoins: m's own pull request open, so its work is not on main. The
			// waiting rejoin takes m as it always did.
			name:   "off_main_waiting_rejoins",
			start:  onMainWaiting(workflow.PullRequestOpen),
			events: []workflow.Event{workflow.NewSettle(300)},
			check:  waitingRejoined(workflow.PullRequestOpen),
		},
		{
			// LEGION's decision of 2026-12-19 04:37:14Z (#10082 design row 3), the copy's Faults/OweLeavesPlace.lean
			// fires_a: a stands at its testing place 3 again, the tester's start owed there at entry 2 refused, and the
			// old tester claim reports entry 1. Rule 7a refuses it HANDOFF_RUN_SUPERSEDED, unspent: nothing changes and
			// the owe stays with a at place 3. A Go with no rule 7a takes it, moves a to 4 and leaves the owe behind.
			name:   "lost_role_stale_report_superseded",
			start:  lostRoleStale(),
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-pass", workflow.Tester, 1, workflow.VerdictPass, "tests pass", caseTestBody))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if len(effects[0]) != 1 || effects[0][0].Kind != workflow.EffectRefuse || effects[0][0].Refuse.Code != "HANDOFF_RUN_SUPERSEDED" {
					t.Fatalf("the stale report answered %+v, want one refusal HANDOFF_RUN_SUPERSEDED", effects[0])
				}
				if s := states[0]; len(s.Applied) != 1 || s.Tasks[0].At != 3 || len(s.Owed) != 1 || s.Owed[0].Entry != 2 {
					t.Fatalf("the refusal left applied %v, a at %d, owed %+v; want the key unspent, a at 3, the entry-2 owe", s.Applied,
						s.Tasks[0].At, s.Owed)
				}
			},
		},
		{
			// The control of lost_role_stale_report_superseded: the tester's run of entry 2 in the record, its report of
			// entry 2 is taken as before the decision: the owe closed and a moved on to 4.
			name:   "lost_role_current_run_taken",
			start:  lostRoleCurrent(),
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-pass-2", workflow.Tester, 2, workflow.VerdictPass, "tests pass", caseTestBody))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[0].Tasks[0]; a.At != 4 {
					t.Fatalf("the current report left a at %d, want it moved on to 4", a.At)
				}
			},
		},
		{
			// LEGION 2026-12-19 04:37:14Z: a task that leaves a place moots each start still owed to it there, no longer
			// wanted. a passes its testing step at entry 2 with its start of entry 1 still owed at place 3: the move on
			// moots that owe and nothing of place 3 stays owed. A Go that moots nothing on leaving keeps it.
			name:   "lost_role_move_moots_left_owe",
			start:  lostRoleLeftOwe(),
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-pass-2", workflow.Tester, 2, workflow.VerdictPass, "tests pass", caseTestBody))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				mooted := false
				for _, f := range effects[0] {
					mooted = mooted || f.Kind == workflow.EffectMoot && f.Moot.By == core.NoLongerWanted && f.Moot.Episode == 8
				}
				if !mooted {
					t.Errorf("the move on mooted no owe of place 3 no longer wanted: %v", kinds(effects[0]))
				}
				for _, o := range states[0].Owed {
					if o.Task == "a" && o.Place == 3 {
						t.Errorf("a left place 3 and %+v stays owed there", o)
					}
				}
			},
		},
		{
			// The copy's Faults/OweLeavesPlace.lean fires_b: a's checker start at place 1 refused at entry 2, b waiting
			// for its agent at its own checker step, b's checker claim reports a pass. b has no current run at its
			// place, so rule 9a refuses the report HANDOFF_NOT_CURRENT_STEP, unspent, whatever a's start. A Go whose
			// run of rule 9a counts any task at the role moves b on to x.
			name:   "lost_role_other_task_not_current",
			start:  lostRolePair(workflow.WaitAgent),
			events: []workflow.Event{workflow.NewReport(200, lostRoleReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if len(effects[0]) != 1 || effects[0][0].Kind != workflow.EffectRefuse || effects[0][0].Refuse.Code != "HANDOFF_NOT_CURRENT_STEP" {
					t.Fatalf("b's report answered %+v, want one refusal HANDOFF_NOT_CURRENT_STEP", effects[0])
				}
				if s := states[0]; len(s.Applied) != 0 || s.Tasks[1].At != 1 || s.Tasks[1].State != workflow.TaskRunning || len(s.Owed) != 1 {
					t.Fatalf("the refusal left applied %v, b %s at %d, owed %+v; want the key unspent, b running at 1, a's owe",
						s.Applied, s.Tasks[1].State, s.Tasks[1].At, s.Owed)
				}
			},
		},
		{
			// The control of lost_role_other_task_not_current: b runs its own checker step, so its report is current
			// as before the decision: b moves on to x.
			name:   "lost_role_other_task_current_control",
			start:  lostRolePair(""),
			events: []workflow.Event{workflow.NewReport(200, lostRoleReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if b := states[0].Tasks[1]; b.At != 2 {
					t.Fatalf("b's report left b at %d, want it moved on to x", b.At)
				}
			},
		},
		{
			// The copy's Faults/OtherPlaceReport.lean other_place_report_cleared: a stands at its first testing place
			// (role other), and the tester's run of its second testing place reports a fail. Rule 9a refuses it
			// HANDOFF_NOT_CURRENT_STEP, unspent. A Go that reads current by phase alone returns a to place 1 with its
			// pass raised.
			name:   "other_place_report_refused",
			start:  otherPlaceTesting(1),
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-fail", workflow.Tester, 1, workflow.VerdictFail, "tests fail", caseTestBody))},
			check:  refusedNotCurrentStep,
		},
		{
			// The control of other_place_report_refused: the tester's fail of the place a stands at runs that step again.
			name:   "other_place_report_control",
			start:  otherPlaceTesting(2),
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-fail", workflow.Tester, 1, workflow.VerdictFail, "tests fail", caseTestBody))},
			check:  ranAgainAt(2),
		},
		{
			// The copy's custom_place_report_cleared: a walks `other next`, both at step, and z runs next at its own
			// place; next's run of a's place 2 fails a while a stands at place 1. A Go whose runsAt reads z takes it.
			name:   "custom_place_report_refused",
			start:  customPlace(1, ""),
			events: []workflow.Event{workflow.NewReport(200, caseReport("next-fail", "next", 1, workflow.VerdictFail, "next fails a", ""))},
			check:  refusedNotCurrentStep,
		},
		{
			// The copy's waiting_report_cleared: a waits for its agent at next's place 2, so it has no current run there,
			// while z runs next. A Go whose runsAt reads z takes the report of a's run there.
			name:   "waiting_task_report_refused",
			start:  customPlace(2, workflow.WaitAgent),
			events: []workflow.Event{workflow.NewReport(200, caseReport("next-fail", "next", 1, workflow.VerdictFail, "next fails a", ""))},
			check:  refusedNotCurrentStep,
		},
		{
			// The control of both: a at next's place 2 with its run open, z running next: the fail runs the step again.
			name:   "custom_place_report_control",
			start:  customPlace(2, ""),
			events: []workflow.Event{workflow.NewReport(200, caseReport("next-fail", "next", 1, workflow.VerdictFail, "next fails a", ""))},
			check:  ranAgainAt(2),
		},
		{
			// The copy's same_phase_report_cleared: a stands at its qa test, place 2,
			// and the tester reports again on its own run of place 1, whose row it completed. A Go that reads current
			// by phase alone completes the tester's row and moves a from the qa test.
			name:   "same_phase_report_refused",
			start:  testedOnceAt2(),
			events: []workflow.Event{workflow.NewReport(200, caseReport("tester-again", workflow.Tester, 1, workflow.VerdictPass, "tests pass", caseTestBody))},
			check:  refusedNotCurrentStep,
		},
		{
			// Its control: the qa's own pass of the place a stands at ends a at its last step.
			name:   "same_phase_report_control",
			start:  testedOnceAt2(),
			events: []workflow.Event{workflow.NewReport(200, caseReport("qa-pass", "qa", 1, workflow.VerdictPass, "qa passes", ""))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[0].Tasks[0]; a.State != workflow.TaskDone || a.At != 2 {
					t.Fatalf("the qa's pass left a %s at %d, want it done at 2", a.State, a.At)
				}
			},
		},
		{
			// The copy's no_run_role_cleared: a tester, no role of a's line, passes a on a
			// claim that runs no run. A Go that reads current by phase alone takes it.
			name:   "no_run_role_report_refused",
			start:  otherOnlyAt(1),
			events: []workflow.Event{workflow.NewReport(200, noRunTesterReport())},
			check:  refusedNotCurrentStep,
		},
		{
			// Its control: the other role's own fail of the place a stands at runs it again.
			name:   "no_run_role_report_control",
			start:  otherOnlyAt(1),
			events: []workflow.Event{workflow.NewReport(200, caseReport("other-fail", "other", 1, workflow.VerdictFail, "other fails a", ""))},
			check:  ranAgainAt(1),
		},
		{
			// A task at place 0 stands at no place of its line, so rule 9a does not read its report: the copy
			// and Go answer it by the rules after 9a, as before.
			name:  "no_run_role_place0_outside_rule9a",
			start: otherOnlyAt(0),
			events: []workflow.Event{workflow.NewReport(200, func() workflow.Report {
				r := noRunTesterReport()
				r.Body, r.Record, r.Version, r.Session = "", "", 0, ""
				return r
			}())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				for _, f := range effects[0] {
					if f.Kind == workflow.EffectRefuse && f.Refuse.Code == "HANDOFF_NOT_CURRENT_STEP" {
						t.Fatalf("the report of a task at place 0 was refused %s, want rule 9a to leave it to the rules after it", f.Refuse.Code)
					}
				}
			},
		},
		{
			// The copy's Faults/ApprovalAfterRejoin.lean: the settle joins c again at its reviewer, and the rejoin
			// clears that step's round as an entry does, keeping of the row's report only the completion's time (and
			// verdict), which the settle's rejoin reads; a linked pull request's decision goes too. A Go whose rejoin
			// keeps the round keeps commit c1, record c-review and the request for changes.
			name:   "rejoin_clears_round",
			start:  rejoinRoundBefore(true),
			events: []workflow.Event{workflow.NewSettle(200)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				want := workflow.Row{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Completed: 50}
				if got := states[0].Rows[0]; !reflect.DeepEqual(got, want) {
					t.Errorf("c's reviewer's row after the rejoin = %+v, want %+v", got, want)
				}
				if d := states[0].Linked[0].Decision; !reflect.DeepEqual(d, workflow.ReviewDecision{}) {
					t.Errorf("the linked pull request's decision after the rejoin = %+v, want none", d)
				}
			},
		},
		{
			// A request for changes during the rejoin's join, then a held approval, through the settle: after the
			// rejoin a maintainer requested changes again (a returned, c waiting for its attestation), then approved c1
			// while c waited, and a passed again. c's row holds only the kept completion, no report on this join, so the
			// settle joins c again at attempt 3, the person's approval held on its row. A Go whose settle passes a
			// person's approval on the kept completion moves c on; one that does not rejoin on it leaves c waiting.
			name:   "rejoin_unreported_person_approval_rejoins",
			start:  rejoinRoundWaiting(workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "c1", Body: "ok", Person: true}),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if c := states[0].Tasks[1]; c.State != workflow.TaskRunning || c.Wait != workflow.WaitJoin || c.JoinAttempt != 3 {
					t.Errorf("after a passed again c = state %s, wait %q, attempt %d; want it joined again at attempt 3", c.State, c.Wait, c.JoinAttempt)
				}
				if d := states[0].Rows[0].Decision; d.State != workflow.DecisionApproved || !d.Person {
					t.Errorf("c's reviewer's row's decision after the rejoin = %+v, want the person's approval held", d)
				}
			},
		},
		{
			// The held approval's end: after that rejoin c's join ended and its reviewer, on the new join (entry 2),
			// reports at c1: the held approval decides the round on that report, and c passes.
			name:   "rejoin_held_approval_decides",
			start:  rejoinRoundHeld(false),
			events: []workflow.Event{workflow.NewReport(400, rejoinRoundReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed {
					t.Errorf("after c's reviewer's report on the new join c = state %s, wait %q; want it passed on the held approval", c.State, c.Wait)
				}
			},
		},
		{
			// The head check, the control of rejoin_held_approval_decides: the new join moved c's head to c2, and its
			// reviewer reports at c2. The held approval of c1 approves nothing there: c stays at its reviewer.
			name:   "rejoin_held_approval_moved_head_control",
			start:  rejoinRoundHeld(true),
			events: []workflow.Event{workflow.NewReport(400, rejoinRoundReportAt("c2"))},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if c := states[0].Tasks[1]; c.State != workflow.TaskRunning || c.At != 1 || c.Wait != "" {
					t.Errorf("after c's reviewer's report at the moved head c = state %s, place %d, wait %q; want it running at its reviewer", c.State, c.At, c.Wait)
				}
			},
		},
		{
			// The control of rejoin_unreported_person_approval_rejoins, the rejoin on a request for changes: with the
			// second request for changes as c's decision the settle joins c again on the kept completion, at attempt 3,
			// the request for changes cleared.
			name:   "rejoin_2a_recovery_control",
			start:  rejoinRoundWaiting(workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "c1", Body: "again", Person: true}),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if c := states[0].Tasks[1]; c.Wait != workflow.WaitJoin || c.JoinAttempt != 3 {
					t.Errorf("after a passed again c = wait %q, attempt %d; want it joined again at attempt 3", c.Wait, c.JoinAttempt)
				}
				if d := states[0].Rows[0].Decision; d.State != "" {
					t.Errorf("c's reviewer's row's decision after the rejoin = %+v, want none", d)
				}
			},
		},
		{
			// The rejoined reviewer's report, control: c's join ended and its reviewer, on the new join (entry 2),
			// completes at c1 on the row the rejoin cleared: with no decision the round is undecided, a stays passed,
			// c runs at its reviewer.
			name:   "rejoined_report_undecided_control",
			start:  rejoinRoundJoined(workflow.ReviewDecision{}),
			events: []workflow.Event{workflow.NewReport(300, rejoinRoundReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a, c := states[0].Tasks[0], states[0].Tasks[1]; a.State != workflow.TaskPassed || a.Pass != 1 || c.State != workflow.TaskRunning {
					t.Errorf("after c's reviewer's report a = state %s, pass %d, c = state %s; want a passed at pass 1 and c running", a.State, a.Pass, c.State)
				}
			},
		},
		{
			// The rejoined reviewer's report, other control: the reviewer's own approval of c1, then its completion,
			// passes c.
			name:   "rejoined_own_approval_control",
			start:  rejoinRoundJoined(workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "c1", Body: "lgtm"}),
			events: []workflow.Event{workflow.NewReport(300, rejoinRoundReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed {
					t.Errorf("after the reviewer's own approval and report c = state %s; want it passed", c.State)
				}
			},
		},
		{
			// LEGION 2026-12-19 11:30:16Z (option (a)), the copy's FirstJoinRules.fj_settle_rejoins and
			// Faults/FirstJoinStalls.lean (ClassifyJoinWait's case (iii), ProgressProof's fj_moves): a request for changes at
			// x's first join sent a back and wrote x's attestation wait with no joined head; a passed again at a1. The settle
			// rejoins x: running at its review, waiting for its join at attempt 2, Pass 1, its join carried, since its step
			// never ran. A Go without the rule skips x at its reviewer's guard, waiting for its attestation for good.
			name:   "first_join_sent_back_rejoins",
			start:  firstJoinSentBack(workflow.TaskPassed, ""),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				x := states[0].Tasks[1]
				if x.State != workflow.TaskRunning || x.Wait != workflow.WaitJoin || x.At != 1 || x.JoinAttempt != 2 ||
					x.Pass != 1 {
					t.Errorf("the settle left x %s at %d waiting %q, attempt %d, Pass %d; want it running at 1, waiting "+
						"for its join at attempt 2, Pass 1", x.State, x.At, x.Wait, x.JoinAttempt, x.Pass)
				}
				var carried []bool
				for _, e := range effects[0] {
					if e.Kind == workflow.EffectJoin && e.Join.Task == "x" {
						carried = append(carried, e.Join.Carried)
					}
				}
				if !slices.Equal(carried, []bool{true}) {
					t.Errorf("the settle's joins of x are carried %v; want one carried join", carried)
				}
			},
		},
		{
			// Control, FirstJoinRules.joined_waits: the same state with x's joined head x0. The rule takes only a task with
			// no joined head, so the settle leaves x waiting for its attestation, with or without the rule.
			name:   "first_join_joined_head_waits",
			start:  firstJoinSentBack(workflow.TaskPassed, "x0"),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[1]; x.Wait != workflow.WaitAttestation || x.JoinAttempt != 1 || x.Pass != 0 {
					t.Errorf("the settle left x waiting %q, attempt %d, Pass %d; want it still waiting for its attestation "+
						"at attempt 1, Pass 0", x.Wait, x.JoinAttempt, x.Pass)
				}
			},
		},
		{
			// Control, FirstJoinRules.ran_waits: the same state with a run of x at its review. Its step ran, so this is no
			// first join, and the settle leaves x waiting for its attestation, with or without the rule.
			name: "first_join_ran_waits",
			start: func() workflow.State {
				s := firstJoinSentBack(workflow.TaskPassed, "")
				s.Runs = append(s.Runs, workflow.Run{Task: "x", Place: 1, Role: workflow.Reviewer, Claim: "LEG-9/rev",
					Entry: 1, Given: true})
				return s
			}(),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[1]; x.Wait != workflow.WaitAttestation || x.JoinAttempt != 1 || x.Pass != 0 {
					t.Errorf("the settle left x waiting %q, attempt %d, Pass %d; want it still waiting for its attestation "+
						"at attempt 1, Pass 0", x.Wait, x.JoinAttempt, x.Pass)
				}
			},
		},
		{
			// Control, FirstJoinRules.not_ready_waits: the same state with a back at its implementation. x's join is not
			// ready, so the settle leaves x waiting for its attestation, with or without the rule.
			name:   "first_join_input_back_waits",
			start:  firstJoinSentBack(workflow.TaskRunning, ""),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[1]; x.Wait != workflow.WaitAttestation || x.JoinAttempt != 1 || x.Pass != 0 {
					t.Errorf("the settle left x waiting %q, attempt %d, Pass %d; want it still waiting for its attestation "+
						"at attempt 1, Pass 0", x.Wait, x.JoinAttempt, x.Pass)
				}
			},
		},
		{
			// #11141 beside the rule, the copy's FirstJoinRules.unguarded_refuted: the same state with a third task v
			// that verifies. Nothing re-attests while a task verifies, so the settle holds x for that verifying, its
			// carried rejoin as any other, and asks no join.
			name:   "first_join_held_while_verifying",
			start:  firstJoinBeside(workflow.TaskVerifying),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[1]; x.State != workflow.TaskRunning || x.Wait != workflow.WaitVerifying ||
					x.JoinAttempt != 1 || x.Pass != 0 {
					t.Errorf("the settle left x %s waiting %q, attempt %d, Pass %d; want it running, waiting for the "+
						"verifying at attempt 1, Pass 0", x.State, x.Wait, x.JoinAttempt, x.Pass)
				}
				for _, e := range effects[0] {
					if e.Kind == workflow.EffectJoin {
						t.Errorf("the settle asked a join of %s while v verifies; want none", e.Join.Task)
					}
				}
			},
		},
		{
			// Control, FirstJoinRules.unguarded_control: the same state with v running, so no task verifies, and the
			// settle rejoins x, its join carried.
			name:   "first_join_rejoins_beside_running",
			start:  firstJoinBeside(workflow.TaskRunning),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[1]; x.State != workflow.TaskRunning || x.Wait != workflow.WaitJoin ||
					x.JoinAttempt != 2 || x.Pass != 1 {
					t.Errorf("the settle left x %s waiting %q, attempt %d, Pass %d; want it running, waiting for its join "+
						"at attempt 2, Pass 1", x.State, x.Wait, x.JoinAttempt, x.Pass)
				}
				var carried []bool
				for _, e := range effects[0] {
					if e.Kind == workflow.EffectJoin && e.Join.Task == "x" {
						carried = append(carried, e.Join.Carried)
					}
				}
				if !slices.Equal(carried, []bool{true}) {
					t.Errorf("the settle's joins of x are carried %v; want one carried join", carried)
				}
			},
		},
		{
			// LEGION 2026-12-17 06:33Z, the copy's Witnesses/UnreadReturn.lean no_run_returns: c passed with its
			// pull request open, no read of head-c, and no run of c in the current generation (a re-admission
			// carried it): its read can never be asked, so the settle returns c to its implementation step.
			name:   "unread_no_run_returns",
			start:  noRunHead(workflow.PullRequestOpen),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a passed task with no run in the generation", effects[0], workflow.EffectOweTask,
					workflow.EffectOpen)
				if c := states[0].Tasks[1]; c.State != workflow.TaskRunning || c.At != 1 || c.Pass != 1 {
					t.Fatalf("the settle left c %s at %d, Pass %d; want it returned to 1 at Pass 1", c.State, c.At, c.Pass)
				}
			},
		},
		{
			// The copy's merged_no_run_stands: the same, c's pull request merged to main: c stands as on main,
			// neither returned nor done, and nothing is emitted.
			name:   "unread_merged_no_run_stands",
			start:  noRunHead(workflow.PullRequestMerged),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged passed task with no run in the generation", effects[0])
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed || c.Pass != 0 {
					t.Fatalf("the settle left c %s at Pass %d; want it passed, not returned", c.State, c.Pass)
				}
			},
		},
		{
			// LEGION 2026-12-17 08:05Z, the copy's gate_no_run_returns: m merges and waits at the merge's gate, its
			// pull request open, no read of its head and no run of m: the gate stays shut and the settle returns m.
			name:   "unread_gate_no_run_returns",
			start:  gateNoRunHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a gate with no run in the generation", effects[0], workflow.EffectOweTask,
					workflow.EffectOpen)
				if m := states[0].Tasks[1]; m.State != workflow.TaskRunning || m.At != 1 || m.Pass != 1 || m.Wait != "" {
					t.Fatalf("the settle left m %s at %d, Pass %d, wait %q; want it returned to 1 at Pass 1", m.State, m.At,
						m.Pass, m.Wait)
				}
			},
		},
		{
			// LEGION 08:05Z, the copy's attester_no_run_rejoins: t implements nothing, passed, no read of its head
			// and no run of t: the settle rejoins t, its join asked at attempt 1.
			name:   "unread_attester_no_run_rejoins",
			start:  attesterNoRunHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a passed attester with no run in the generation", effects[0], workflow.EffectJoin)
				if a := states[0].Tasks[1]; a.State != workflow.TaskRunning || a.Wait != workflow.WaitJoin || a.Pass != 1 ||
					a.JoinAttempt != 1 {
					t.Fatalf("the settle left t %s, wait %q, Pass %d, attempt %d; want it rejoined at attempt 1", a.State,
						a.Wait, a.Pass, a.JoinAttempt)
				}
			},
		},
		{
			name:   "sign_off_moves_on",
			start:  caseSignedOff(),
			events: []workflow.Event{workflow.NewSettle(300), workflow.NewSettle(400)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of the sign-off", effects[0], workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectEndStep)
				wantKinds(t, "a second settle", effects[1])
				if at, report := states[0].Tasks[0].At, effects[0][0].Owe.Report; at != 6 || report.Word != "review" || report.Role != workflow.Reviewer ||
					effects[0][2].Step.Place != 5 || effects[0][2].Step.Result != workflow.ResultPassed {
					t.Fatalf("the sign-off left task a at %d, owed with %+v, ending %+v; want its retro, 6, owed with the review's report, and the acceptance's run, 5, ended passed",
						at, report, effects[0][2].Step)
				}
			},
		},
		{
			name: "sign_off_held",
			start: func() workflow.State {
				s := caseSignedOff()
				s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "todo"}}
				return s
			}(),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a sign-off an open child holds", effects[0])
				if states[0].Tasks[0].At != 5 {
					t.Fatalf("the held sign-off left task a at %d, want its acceptance, 5", states[0].Tasks[0].At)
				}
			},
		},
		{
			name: "sign_off_attesting_silent",
			start: func() workflow.State {
				s := caseSignedOff()
				s.Attests, s.Tasks[0].Wait = true, workflow.WaitAttestation
				s.Tasks[0].Line = s.Tasks[0].Line[:6]
				return s
			}(),
			events: []workflow.Event{workflow.NewSettle(300)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the attestation settle of the sign-off", effects[0], workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectEndStep)
				if states[0].Tasks[0].At != 6 {
					t.Fatalf("the attesting sign-off left task a at %d, want its retro, 6", states[0].Tasks[0].At)
				}
			},
		},
		{
			name: "sign_off_event_moves",
			start: func() workflow.State {
				s := caseSignedOff()
				s.Rows = s.Rows[:len(s.Rows)-1]
				return s
			}(),
			events: []workflow.Event{workflow.NewSignOff(300, ""), workflow.NewSignOff(400, "")},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the sign-off", effects[0], workflow.EffectOweTask, workflow.EffectOpen, workflow.EffectEndStep)
				wantKinds(t, "a second sign-off", effects[1], workflow.EffectRefuse)
				if states[0].Tasks[0].At != 6 || effects[1][0].Refuse.Code != "SIGNOFF_OUTSIDE_ACCEPTING" {
					t.Fatalf("the sign-off left task a at %d and the second answered %+v; want its retro, 6, and SIGNOFF_OUTSIDE_ACCEPTING",
						states[0].Tasks[0].At, effects[1][0].Refuse)
				}
			},
		},
		{
			// worker_report_to_other_acceptance_refused with its run recording Reviewing (core/workflow's
			// TestAWorkerReportCannotCompleteAnotherTasksAcceptance/reviewing): the
			// report reads the run's recorded phase, yet the row it would complete is still a's acceptance, so it is refused.
			name: "worker_report_to_other_acceptance_refused_reviewing_run",
			start: func() workflow.State {
				s := caseWorkerAcceptance(true)
				s.Runs[1].Phase = workflow.Reviewing
				return s
			}(),
			events: []workflow.Event{workflow.NewReport(300, caseWorkerAcceptanceReport(true))},
			check:  checkAcceptanceReportRefused,
		},
		{
			name: "sign_off_event_refused",
			start: func() workflow.State {
				s := caseSignedOff()
				s.Beneath = []string{"LEG-9", "LEG-10"}
				return s
			}(),
			events: []workflow.Event{workflow.NewSignOff(300, ""), workflow.NewSignOff(310, "z"), workflow.NewSignOff(320, "a")},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				for i, code := range []string{"SIGNOFF_CHILD_IN_WORKFLOW", "TASK_NOT_AT_PHASE", "SIGNOFF_CHILD_IN_WORKFLOW"} {
					wantKinds(t, "a refused sign-off", effects[i], workflow.EffectRefuse)
					if effects[i][0].Refuse.Code != code {
						t.Fatalf("sign-off %d answered %+v, want %s", i+1, effects[i][0].Refuse, code)
					}
				}
			},
		},
		{
			name: "sign_off_event_waiting",
			start: func() workflow.State {
				s := caseSignedOff()
				s.Tasks[0].At, s.Tasks[0].State = 4, workflow.TaskAwaitingChildren
				s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "todo"}}
				return s
			}(),
			events: []workflow.Event{workflow.NewSignOff(300, "")},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the sign-off of a waiting issue", effects[0], workflow.EffectRefuse)
				if effects[0][0].Refuse.Code != "WAITING_ON_CHILDREN" {
					t.Fatalf("the sign-off answered %+v, want WAITING_ON_CHILDREN", effects[0][0].Refuse)
				}
			},
		},
		{
			// core/workflow's TestAWorkerReportCannotCompleteItsAcceptance (rule 10a): a worker's report to its task's own
			// acceptance, of a non-owner role a stored line can present, is refused, spent, with no row change, no move and
			// no start.
			name:   "worker_report_to_own_acceptance_refused",
			start:  caseWorkerAcceptance(false),
			events: []workflow.Event{workflow.NewReport(300, caseWorkerAcceptanceReport(false))},
			check:  checkAcceptanceReportRefused,
		},
		{
			// core/workflow's TestAWorkerReportCannotCompleteAnotherTasksAcceptance (rule 10a): task b has no place for the
			// role, so its report resolves through the role's highest-entry run to task a's acceptance, and is refused.
			name:   "worker_report_to_other_acceptance_refused",
			start:  caseWorkerAcceptance(true),
			events: []workflow.Event{workflow.NewReport(300, caseWorkerAcceptanceReport(true))},
			check:  checkAcceptanceReportRefused,
		},
		{
			// Rule 10a comes before rule 11: worker_report_to_own_acceptance_refused on a tree that lingers is still
			// refused ACCEPTANCE_IS_SIGN_OFF. Were 10a read after the lingering tree's refusal, the report would be
			// answered TREE_LINGERING.
			name: "worker_report_to_own_acceptance_refused_lingering",
			start: func() workflow.State {
				s := caseWorkerAcceptance(false)
				s.Lingers = true
				return s
			}(),
			events: []workflow.Event{workflow.NewReport(300, caseWorkerAcceptanceReport(false))},
			check:  checkAcceptanceReportRefused,
		},
		{
			// Rule 10 comes before rule 10a: worker_report_to_other_acceptance_refused with a's acceptance run never
			// given. b's report resolves through the role's highest-entry run to a's acceptance, whose phase it reads, not
			// b's implementing; such a report has left its phase only where it ran unreported, which a run never given
			// did not, so rule 10 refuses it HANDOFF_NOT_CURRENT_PHASE, spent. Were 10a read before rule 10, the report
			// would be answered ACCEPTANCE_IS_SIGN_OFF.
			name:   "worker_report_to_other_acceptance_not_left",
			start:  ungivenAcceptance(),
			events: []workflow.Event{workflow.NewReport(300, caseWorkerAcceptanceReport(true))},
			check:  checkReportRefusedUnchanged(ungivenAcceptance, "worker-acceptance", "HANDOFF_NOT_CURRENT_PHASE"),
		},
		{
			// The entry into an owner's acceptance clears the completion of an earlier visit before holdsStart reads the
			// move (enter), so it clears it where an open child holds the start too (childrenHold): task a, on the
			// default line with the owner's acceptance after its tester (place 4), signed that acceptance off at 150 on an
			// earlier visit, and its tester's pass moves it into the acceptance while the issue's child LEG-8 is open. a
			// waits there for the children, and the acceptance's row holds no completion, so no settle after the wait
			// reads the earlier sign-off as this visit's. Were the clear made after holdsStart, or only where it holds
			// no start, the row would keep its completion of 150.
			name: "children_hold_clears_stale_acceptance",
			start: func() workflow.State {
				s := caseAt(3, false)
				s.Tasks[0].Line = slices.Insert(s.Tasks[0].Line, 3,
					workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: genOwner, Type: "acceptance", Owner: true})
				s.MovedAt = 160
				s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "todo"}}
				s.Runs = append(s.Runs, workflow.Run{Task: "a", Place: 4, Role: workflow.Architect, Claim: genOwner})
				s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 4, Role: workflow.Architect, Completed: 150})
				return s
			}(),
			events: []workflow.Event{workflow.NewReport(200, testerPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the tester's pass into an acceptance an open child holds", effects[0], workflow.EffectAwaitChildren,
					workflow.EffectNotice, workflow.EffectEndStep)
				s := states[0]
				if a := s.Tasks[0]; a.At != 4 || a.State != workflow.TaskAwaitingChildren || s.ChildrenWait.Start != workflow.Accepting {
					t.Fatalf("the pass left task a at %d (%s), the wait %+v; want it awaiting its children at its acceptance, 4",
						a.At, a.State, s.ChildrenWait)
				}
				i := slices.IndexFunc(s.Rows, func(row workflow.Row) bool {
					return row.Task == "a" && row.Place == 4 && row.Role == workflow.Architect
				})
				if i < 0 || s.Rows[i].Completed != 0 {
					t.Fatalf("the acceptance's rows after the held entry are %+v, want a's row at 4 kept with its earlier sign-off cleared",
						s.Rows)
				}
			},
		},
		{
			// api's TestHandoffCompleteRecordsALateCompletionOfReviewingWhileTheIssueIsAccepting, in the core: task a stands
			// at its owner's acceptance, unsigned, and its reviewer's late report of reviewing, its claim and entry matching,
			// is taken. The reviewer's row completes; the acceptance stays unsigned and the task stays there. A guard on
			// the task's or issue's standing alone would refuse this report.
			name: "late_review_report_at_acceptance",
			start: func() workflow.State {
				s := caseSignedOff()
				s.Rows = s.Rows[:len(s.Rows)-1]
				s.Rows[len(s.Rows)-1] = workflow.Row{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer),
					Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2"}}
				return s
			}(),
			events: []workflow.Event{workflow.NewReport(300, caseReviewer())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				for _, f := range effects[0] {
					if f.Kind == workflow.EffectRefuse {
						t.Fatalf("the reviewer's late report was refused: %+v", f.Refuse)
					}
				}
				if a := states[0].Tasks[0]; a.At != 5 || a.State != workflow.TaskRunning || a.Wait != "" {
					t.Fatalf("the late report left task a at %d (%s, wait %q), want it at its acceptance, 5", a.At, a.State, a.Wait)
				}
				for _, row := range states[0].Rows {
					if row.Task == "a" && row.Place == 4 && row.Role == workflow.Reviewer && row.Completed != 300 {
						t.Fatalf("the reviewer's row after its late report is %+v, want it completed at 300", row)
					}
					if row.Task == "a" && row.Place == 5 && row.Completed != 0 {
						t.Fatalf("the acceptance's row after the late report is %+v, want it unsigned", row)
					}
				}
			},
		},
		{
			// TestARoundMovesTheSignedOffTaskBeforeTheAttestationMove (core/workflow): each round of the settle runs the
			// owner's sign-off pass before the attestation pass, so a's sign-off move is emitted before b's attestation move.
			name:   "sign_off_round_order",
			start:  caseRoundOrder(),
			events: []workflow.Event{workflow.NewSettle(300), workflow.NewSettle(400)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a signed-off task and an attestation move", effects[0], workflow.EffectOweTask,
					workflow.EffectOpen, workflow.EffectEndStep, workflow.EffectAwaitAgent, workflow.EffectOpen, workflow.EffectEndStep)
				if effects[0][0].Owe.Task != "a" || effects[0][3].Owe.Task != "b" {
					t.Fatalf("the settle moved %q first and %q second, want a's sign-off move before b's attestation move",
						effects[0][0].Owe.Task, effects[0][3].Owe.Task)
				}
				wantKinds(t, "the settle after it", effects[1])
			},
		},
		{
			// TestAReturnIntoASignedOffAcceptanceLeavesTheTaskThere (core/workflow): the entry into an owner's acceptance
			// clears its row's completion, the sign-off of an earlier visit, so the step's settle leaves the task there;
			// a sign-off of this visit then moves it on.
			name:   "return_into_signed_off_acceptance",
			start:  caseTestedPastAcceptance(),
			events: []workflow.Event{workflow.NewReport(200, caseFailToAcceptance()), workflow.NewSignOff(300, "")},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[0].Tasks[0]; a.At != 2 || a.State != workflow.TaskRunning || a.Wait != "" {
					t.Fatalf("the return left task a at %d (%s, wait %q), want it running at its acceptance, 2", a.At, a.State, a.Wait)
				}
				for _, f := range effects[0] {
					if f.Kind == workflow.EffectEndStep && f.Step.Task == "a" && f.Step.Place == 2 {
						t.Fatalf("the return ended the acceptance's run: %+v", f)
					}
				}
				for _, row := range states[0].Rows {
					if row.Task == "a" && row.Place == 2 && row.Role == workflow.Architect && row.Completed != 0 {
						t.Fatalf("the acceptance's row after the return is %+v, want its completion cleared", row)
					}
				}
				if a := states[1].Tasks[0]; a.At != 3 {
					t.Fatalf("the sign-off of this visit left task a at %d, want its tester, 3", a.At)
				}
			},
		},
		{
			// TestARejoinedAcceptanceWaitsForAFreshSignOff (core/workflow): the rejoin of an acceptance-only task clears
			// its acceptance row's completion (rejoinedRow), the sign-off of the visit before the rejoin.
			name:   "rejoined_acceptance_clears_sign_off",
			start:  caseRejoinedAcceptance(),
			events: []workflow.Event{workflow.NewSettle(200)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				c := states[0].Tasks[1]
				if c.At != 1 || c.State != workflow.TaskRunning || c.Wait != workflow.WaitJoin || c.JoinAttempt != 2 ||
					!slices.Contains(kinds(effects[0]), workflow.EffectJoin) {
					t.Fatalf("the settle left c at %d (%s, wait %q, attempt %d) with %v, want it joined again at its acceptance at attempt 2",
						c.At, c.State, c.Wait, c.JoinAttempt, kinds(effects[0]))
				}
				for _, row := range states[0].Rows {
					if row.Task == "c" && row.Place == 1 && row.Role == workflow.Architect && row.Completed != 0 {
						t.Fatalf("c's acceptance row after the rejoin is %+v, want its completion cleared", row)
					}
				}
			},
		},
		{
			// Main's merged #9982 (22fa0ba1) row 2, the copy's Witnesses/Main9982.lean inputs_changed_is_read_again:
			// the read of head-c compared a@head-a and found it, and a passed again at head-a2: the read stands for
			// nothing c needs now, so c is neither done nor returned, and head-c is read again.
			name:   "inputs_changed_is_read_again",
			start:  inputsChangedHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a read whose inputs changed", effects[0], workflow.EffectReadInputs)
				if c := states[0].Tasks[1]; c.State != workflow.TaskPassed || c.Pass != 0 || effects[0][0].Inputs.Task != "c" {
					t.Fatalf("the settle left c %s at Pass %d and asked the read of %q; want c passed and its read asked",
						c.State, c.Pass, effects[0][0].Inputs.Task)
				}
			},
		},
		{
			// Row 15, the copy's read_digest_is_no_input: m's record holds its read's answer and the digest read:m
			// beside it; its tester's report, whose read proves m@m1, is taken as it is without the key.
			name:   "read_digest_is_no_input",
			start:  mergingDigestHead(),
			events: []workflow.Event{workflow.NewReport(200, mergingReport())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the tester's report beside a read's digest", effects[0], workflow.EffectReadInputs,
					workflow.EffectEndStep)
				if m := states[0].Tasks[0]; m.Wait != workflow.WaitAttestation {
					t.Fatalf("the report left m waiting for %q; want the attestation", m.Wait)
				}
			},
		},
		{
			// Row 10, the copy's gate_attester_no_run_rejoins: m implements nothing (a tester that attests a, then
			// its merge), waits at its gate with no read and no run: the settle joins m again at attempt 1.
			name:   "gate_attester_no_run_rejoins",
			start:  gateAttesterNoRunHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a gate attester with no run in the generation", effects[0], workflow.EffectJoin)
				if m := states[0].Tasks[1]; m.State != workflow.TaskRunning || m.Wait != workflow.WaitJoin || m.Pass != 1 ||
					m.JoinAttempt != 1 {
					t.Fatalf("the settle left m %s, wait %q, Pass %d, attempt %d; want it rejoined at attempt 1", m.State,
						m.Wait, m.Pass, m.JoinAttempt)
				}
			},
		},
		{
			// Row 8b, the copy's no_run_transitive_input_running_waits: t needs n, done, which needs i, which runs
			// again: t's join is not ready, so the settle leaves t, passed with no read and no run, as it was.
			name:   "no_run_transitive_input_running_waits",
			start:  throughAttesterHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a passed task whose join is not ready", effects[0])
				if x := states[0].Tasks[2]; x.State != workflow.TaskPassed || x.Pass != 0 {
					t.Fatalf("the settle left t %s at Pass %d; want it passed, not returned", x.State, x.Pass)
				}
			},
		},
		{
			// Row 5, the copy's lacking_start_names_inputs: c needs a and b, both done, and the read of head-c, which
			// compared both, found neither: c returns, its start carrying both inputs for its implementer to merge.
			name:   "lacking_start_names_inputs",
			start:  lackingBothHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a read lacking two inputs", effects[0], workflow.EffectOweTask, workflow.EffectOpen)
				want := []workflow.Input{{Key: "a", Head: "head-a"}, {Key: "b", Head: "head-b"}}
				if f := effects[0][0].Owe.Failed; !slices.Equal(f.Lacking, want) || f.Unread || f.Head != "head-c" {
					t.Fatalf("the return carries %+v; want head-c lacking %v", f, want)
				}
			},
		},
		{
			// Row 7b, the copy's merged_gate_asks_no_read: m's own pull request merged to main, no read of h, and o
			// runs, so the gate stays shut, and no read of h is asked.
			name:   "merged_gate_asks_no_read",
			start:  mergedShutGateHead(),
			events: []workflow.Event{workflow.NewSettle(100)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the settle of a merged gate another task keeps shut", effects[0])
			},
		},
		{
			// Row 12, the copy's merged_input_told_to_nobody: t fails a and c, both done; a's own pull request merged
			// to main and d, which needs a, runs: c goes back, and d is told nothing.
			name:   "merged_input_told_to_nobody",
			start:  integrationWithD(),
			events: []workflow.Event{workflow.NewReport(200, integrationFails())},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the failure of merged a and of c", effects[0], workflow.EffectOweTask, workflow.EffectOpen,
					workflow.EffectEndStep)
				if effects[0][0].Owe.Task != "c" {
					t.Fatalf("the failure owes %s; want c", effects[0][0].Owe.Task)
				}
			},
		},
		{
			// INFRA-6532, the copy's FlagOutlivesHead (ProgressProof's control_flag_outlives_head): the loader computes
			// PassedHeadOnMain at the passed head it read (WF-OM1), so a pass that records a new passed head drops it.
			name:   "pass_at_new_head_drops_on_main_fact",
			start:  passedAgain("h1"),
			events: []workflow.Event{workflow.NewReport(200, implPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[0].Tasks[0]; a.PassedHead != "h2" || a.PassedHeadOnMain {
					t.Fatalf("the pass left a at passed head %s, PassedHeadOnMain %v; want h2 and false", a.PassedHead,
						a.PassedHeadOnMain)
				}
			},
		},
		{
			// The control: the pass at the passed head the fact was read at keeps it.
			name:   "pass_at_same_head_keeps_on_main_fact",
			start:  passedAgain("h2"),
			events: []workflow.Event{workflow.NewReport(200, implPass)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if a := states[0].Tasks[0]; a.PassedHead != "h2" || !a.PassedHeadOnMain {
					t.Fatalf("the pass left a at passed head %s, PassedHeadOnMain %v; want h2 and true", a.PassedHead,
						a.PassedHeadOnMain)
				}
			},
		},
		// step_s6_test.go's TestStepWorkerLostStopsAtItsLimit: its two stops (the copy's S6Cases.worker_lost_stops
		// and worker_lost_stops_hours_later) and its control (S6Cases.worker_lost_reowes_other_step).
		lostTesterStops("worker_lost_stops_at_its_limit", 2000, 1000),
		lostTesterStops("worker_lost_stops_hours_later", 3*genHour, genHour+1000),
		{
			// The control: the same end with the earlier points kept of the claim's run of another step, place 2,
			// owes the entry again, with its open, since each run of a step counts from none, and keeps the end as
			// the first point of its own run.
			name:   "worker_lost_reowes_other_step",
			start:  lostTesterAt(2, 2000, 1000),
			events: []workflow.Event{lostTesterThird()},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the end whose earlier points are of another step's run", effects[0], workflow.EffectOweEntry,
					workflow.EffectOpen)
				if want := append(lostTesterAt(2, 2000, 1000).LostWorkers, lostTesterPoint(1, 3, 0)); !reflect.DeepEqual(states[0].LostWorkers, want) {
					t.Errorf("the end whose earlier points are of another step's run kept %+v, want %+v", states[0].LostWorkers, want)
				}
			},
		},
		{
			// The second control, at one place (S6Cases.worker_lost_reowes_other_entry): the earlier points are of
			// the tester's run of entry 1 and the end is of its run of entry 2, which a move entered again, so the
			// end owes that entry again, with its open, and keeps it as the first point of entry 2's run. A count
			// that drops the entry from a point's key stops this end instead.
			name:   "worker_lost_reowes_other_entry",
			start:  lostTesterReentered(),
			events: []workflow.Event{lostTesterThird()},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the end of the run entered again", effects[0], workflow.EffectOweEntry, workflow.EffectOpen)
				if o := effects[0][0].Owe; o.Entry != 2 || o.Place != 3 {
					t.Errorf("the end of the run entered again owed %+v, want entry 2 at place 3", o)
				}
				if want := append(lostTesterReentered().LostWorkers, lostTesterEntryPoint(1, 2, 0)); !reflect.DeepEqual(states[0].LostWorkers, want) {
					t.Errorf("the end of the run entered again kept %+v, want %+v", states[0].LostWorkers, want)
				}
			},
		},
		{
			// A fenced refusal leaves its fact unspent (Refusal.Unspent): the architect's move back read
			// generation 4 while the issue stands at 3, so the same request is judged again.
			name:   "backward_fenced_unspent",
			start:  s6Witness(3),
			events: []workflow.Event{staleArchitectBack()},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the architect's move back on a stale generation", effects[0], workflow.EffectRefuse)
				if f := effects[0][0].Refuse; f.Code != "BACKWARD_STALE_GENERATION" || !f.Unspent {
					t.Errorf("the architect's move back on a stale generation was refused %+v, want BACKWARD_STALE_GENERATION, unspent", f)
				}
			},
		},
		{
			// An ordinary refusal spends its fact: the tester's move back that names no phase.
			name:   "backward_refused_spent",
			start:  s6Witness(3),
			events: []workflow.Event{workflow.NewBackward(200, workflow.Backward{Task: "a", Role: workflow.Tester, Reason: "r", By: "t", Entry: 1})},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the tester's move back that names no phase", effects[0], workflow.EffectRefuse)
				if f := effects[0][0].Refuse; f.Code == "" || f.Unspent {
					t.Errorf("the tester's move back that names no phase was refused %+v, want a refusal that spends its fact", f)
				}
			},
		},
		{
			// The third fence: a tester's move back sent by a claim that does not work the step (the step's
			// worker is t) leaves its fact unspent, so the same request is judged again.
			name:  "backward_not_the_worker_unspent",
			start: s6Witness(3),
			events: []workflow.Event{workflow.NewBackward(200, workflow.Backward{Task: "a", Role: workflow.Tester,
				To: workflow.Implementing, Reason: "the head fails", By: "x", Entry: 1})},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the move back by a claim that does not work the step", effects[0], workflow.EffectRefuse)
				if f := effects[0][0].Refuse; f.Code != "BACKWARD_REFUSED" || !f.Unspent {
					t.Errorf("the move back by a claim that does not work the step was refused %+v, want BACKWARD_REFUSED, unspent", f)
				}
			},
		},
		retryEntersUnentered(false),
		retryEntersUnentered(true),
		{
			// S6Cases.retry_awaits_children: the tester's retry of its step while an open child holds the issue
			// holds the start for the children: the await_children effect carries the retry's reason as its owe's
			// and as the cause, and the task awaits its children.
			name:   "retry_awaits_children",
			start:  childOpenAt3(),
			events: []workflow.Event{workflow.NewRetry(200, workflow.Retry{Role: workflow.Tester, Claim: "t", Reason: "again"})},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the retry while a child is open", effects[0], workflow.EffectAwaitChildren, workflow.EffectNotice)
				if f := effects[0][0]; f.Owe.Reason != "again" || f.Notice.Why != "again" || f.Owe.Place != 3 {
					t.Errorf("the retry's await_children = %+v, want the retry's reason as its owe's and its cause at place 3", f)
				}
				if a := states[0].Tasks[0]; a.State != workflow.TaskAwaitingChildren || a.At != 3 {
					t.Errorf("the retry left task a %s at %d, want awaiting its children at 3", a.State, a.At)
				}
			},
		},
		{
			// S6Cases.moved_back_held_names_reason: the tester's move back to implementing while an open child
			// holds the issue holds the start there for the children: the await_children effect carries the
			// move's own reason as its owe's and the move's notice words as the cause.
			name:   "move_back_held_names_its_reason",
			start:  childOpenAt3(),
			events: []workflow.Event{childHeldBack()},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if len(effects[0]) == 0 {
					t.Fatal("the move back while a child is open emitted nothing, want its start held for the children")
				}
				if f := effects[0][0]; f.Kind != workflow.EffectAwaitChildren || f.Owe.Reason != "the head fails" ||
					f.Notice.Why != "moved back to implementing by the tester: the head fails" || !f.Owe.MovedBack || f.Owe.Place != 2 {
					t.Errorf("the held move back's first effect = %+v, want await_children of place 2 moved back, its owe "+
						"the move's reason and its cause the move's notice words", f)
				}
				if a := states[0].Tasks[0]; a.State != workflow.TaskAwaitingChildren || a.At != 2 {
					t.Errorf("the move back left task a %s at %d, want awaiting its children at 2", a.State, a.At)
				}
			},
		},
		{
			// S6Cases.moved_back_held_posts_nothing: the same move back posts no reason, where the move with no
			// child open (tester_moves_back) posts it.
			name:   "move_back_held_posts_no_reason",
			start:  childOpenAt3(),
			events: []workflow.Event{childHeldBack()},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				wantKinds(t, "the held move back", effects[0], workflow.EffectAwaitChildren, workflow.EffectNotice,
					workflow.EffectEndStep)
			},
		},
		{
			// The copy's Witnesses/SettleAgain.lean wAs and Faults/FinishOwed.lean: the issue's own pull request's
			// event moves w to passed; the settle's pass moves u to passed, so t's attestation is complete. The
			// settle repeats its pass until a pass changes nothing, so it makes t done.
			name:   "settle_fixpoint_finish_owed",
			start:  settleFixpointPre("hu", settleFixpointRead(settleFixpointPassed(settleFixpointImpl())), nil, nil),
			events: []workflow.Event{settleFixpointPasses(), workflow.NewSettle(5)},
			check:  settleFixpointLeft(1, 2, workflow.TaskDone, ""),
		},
		{
			// The copy's wBs and Faults/StaleJoinUnrejoined.lean: t tests and passed; u's join was answered at hj, so
			// once the pass moves u to passed t's join is ready and no longer current: the same settle rejoins t. The
			// settle's last pass (returnLacking) would rejoin t after a single pass of the attestations too, since t
			// has no run and its head is unreadable (rejoinsUnread); t's join before the end of w's run, which the
			// settle ends between the two, shows the settle of the attestations rejoined it.
			name: "settle_fixpoint_stale_join_unrejoined",
			start: settleFixpointPre("hj", settleFixpointPassed(settleFixpointTest()), nil,
				[]workflow.Attestation{{Task: "w", Attester: "t", Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt",
					Verdict: workflow.VerdictPass}}),
			events: []workflow.Event{settleFixpointPasses(), workflow.NewSettle(5)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				settleFixpointLeft(1, 2, workflow.TaskRunning, workflow.WaitJoin)(t, states, effects)
				join := slices.IndexFunc(effects[1], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectJoin && e.Join.Task == "t"
				})
				end := slices.IndexFunc(effects[1], func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectEndStep && e.Step.Task == "w" && e.Step.Result == workflow.ResultStopped
				})
				if join < 0 || end < 0 || join > end {
					t.Fatalf("the settle's effects %+v: want t's join before the end of w's run", effects[1])
				}
			},
		},
		{
			// The copy's wCs and Faults/AttestationReleasable.lean: t tests, waits for its attestation, its test
			// failed; once the pass moves u to passed t's join is ready and its work stands and failed: the same
			// settle rejoins t.
			name: "settle_fixpoint_attestation_releasable",
			start: settleFixpointPre("hu",
				workflow.Task{ID: "t", Line: []workflow.LineStep{settleFixpointTest()}, At: 1, State: workflow.TaskRunning,
					Wait: workflow.WaitAttestation, Needs: []string{"u"}, PassedHead: "h", JoinedHead: "h",
					JoinedInputs: []workflow.Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}}},
				[]workflow.Row{{Task: "t", Place: 1, Role: workflow.Tester, Claim: "q", Commit: "h",
					Verdict: workflow.VerdictFail, Completed: 3}},
				[]workflow.Attestation{{Task: "w", Attester: "t", Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt",
					Verdict: workflow.VerdictFail}}),
			events: []workflow.Event{settleFixpointPasses(), workflow.NewSettle(5)},
			check:  settleFixpointLeft(1, 2, workflow.TaskRunning, workflow.WaitJoin),
		},
		{
			// The copy's wHold: the pass moves a past its only place, passed, its attestation complete; the same
			// settle makes it done.
			name:   "settle_fixpoint_holds_removal",
			start:  settleFixpointHold(false),
			events: []workflow.Event{workflow.NewSettle(5)},
			check:  settleFixpointLeft(0, 0, workflow.TaskDone, ""),
		},
		{
			// wHold with b, which implements, needs a and waits for its attestation at its only step: the first pass
			// moves a, the second makes a done and moves b, the third makes b done. A settle of exactly two passes, or
			// of as many passes as tasks, leaves b passed.
			name:   "settle_fixpoint_three_passes",
			start:  settleFixpointHold(true),
			events: []workflow.Event{workflow.NewSettle(5)},
			check:  settleFixpointLeft(0, 1, workflow.TaskDone, ""),
		},
		{
			// The copy's wA (Witnesses/SettleAgain.lean): u failed w and its work is on main, so the first pass
			// rejoins u alone and t's join then waits on u; the pass after it is quiet.
			name:   "settle_fixpoint_rejoin_only",
			start:  settleFixpointFailed(settleFixpointPre("hu", settleFixpointPassed(settleFixpointImpl()), nil, nil)),
			events: []workflow.Event{settleFixpointPasses(), workflow.NewSettle(5)},
			check:  settleFixpointLeft(1, 1, workflow.TaskRunning, workflow.WaitJoin),
		},
	}
	cases = append(cases, pullRequestOwnRowCases()...)
	return append(cases, []stepCase{
		{
			// The copy's Witnesses/SiblingTesters.sD_finishes: w and v done, t passed with the read of its own head
			// standing for the inputs the loader gives it, v's attestation head among them, its head holding no
			// attestation key for v's pass of w: a tester's fence holds no sibling's head, so the settle makes t done.
			name:   "sibling_testers_sheet_state",
			start:  siblingTestersSheet(siblingTester),
			events: []workflow.Event{workflow.NewSettle(5)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[2]; x.State != workflow.TaskDone {
					t.Fatalf("the settle left t %s; want it done: a tester holds no sibling's head", x.State)
				}
			},
		},
		{
			// The control, Faults/SiblingHeadsWait.implCase: t implements, which keeps the fence, so it is not done.
			name:   "sibling_testers_implementer_keeps_fence",
			start:  siblingTestersSheet(siblingImplementer),
			events: []workflow.Event{workflow.NewSettle(5)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[2]; x.State == workflow.TaskDone {
					t.Fatalf("the settle made t done; a task that implements keeps the fence")
				}
			},
		},
		{
			// t implements and is then reviewed, and stands at its review step: the scope reads every step of its
			// line, so the fence keeps it and it is not done.
			name:   "sibling_testers_reviewed_implementer_keeps_fence",
			start:  siblingTestersSheet(siblingReviewedImplementer),
			events: []workflow.Event{workflow.NewSettle(5)},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if x := states[0].Tasks[2]; x.State == workflow.TaskDone {
					t.Fatalf("the settle made t done; a task that implements and is reviewed keeps the fence")
				}
			},
		},
	}...)
}

func settleFixpointImpl() workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true}
}

func settleFixpointTest() workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "q", Attests: true}
}

// settleFixpointPre is the copy's Witnesses/SettleAgain.lean preSpared: w implements and runs, its own pull
// request merged to main; u tests w, waits for its attestation, its test passed w, its own pull request merged at
// joined; t is the dependent of the case, with its rows and evidence.
func settleFixpointPre(joined string, t workflow.Task, rows []workflow.Row, evidence []workflow.Attestation) workflow.State {
	return workflow.State{
		Attests: true,
		Tasks: []workflow.Task{
			{ID: "w", Line: []workflow.LineStep{settleFixpointImpl()}, At: 1, State: workflow.TaskRunning,
				PassedHead: "hw", JoinedHead: "hw", JoinedInputs: []workflow.Input{{Key: "head:w", Head: "hw"}},
				PullState: workflow.PullRequestMerged, PullHead: "hw"},
			{ID: "u", Line: []workflow.LineStep{settleFixpointTest()}, At: 1, State: workflow.TaskRunning,
				Wait: workflow.WaitAttestation, Needs: []string{"w"}, AttestationTargets: []string{"w"}, PassedHead: "hu", JoinedHead: joined,
				JoinedInputs: []workflow.Input{{Key: "w", Head: "hw"}}, PullState: workflow.PullRequestMerged, PullHead: joined},
			t},
		Rows: append([]workflow.Row{
			{Task: "w", Place: 1, Role: workflow.Implementer, Claim: "i", Commit: "hw", Completed: 2},
			{Task: "u", Place: 1, Role: workflow.Tester, Claim: "q", Commit: "hu", Verdict: workflow.VerdictPass, Completed: 3}},
			rows...),
		Evidence: append(evidence, workflow.Attestation{Task: "w", Attester: "u", Position: 1, Entry: 2, SourceHead: "hw",
			ReadHead: "ru", Verdict: workflow.VerdictPass}),
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "hw"},
		Runs: []workflow.Run{{Task: "w", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "u", Place: 1, Role: workflow.Tester, Claim: "q", Entry: 2, Given: true}},
		RunningAgentsKnown: true,
		OpenRuns:           []workflow.OpenRun{{Task: "w", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1}},
	}
}

// settleFixpointPassed is the copy's tA on line: t needs u, passed, its join current at u's and w's passed heads,
// its own head read, the read comparing u at hu and w at hw.
func settleFixpointPassed(line workflow.LineStep) workflow.Task {
	return workflow.Task{ID: "t", Line: []workflow.LineStep{line}, At: 1, State: workflow.TaskPassed,
		Needs: []string{"u"}, PassedHead: "h", JoinedHead: "h",
		JoinedInputs:      []workflow.Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadCompared:      []workflow.Input{{Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true}
}

// settleFixpointRead is the copy's tAs: t's join and read also hold u's pass of w, read at ru.
func settleFixpointRead(t workflow.Task) workflow.Task {
	held := workflow.Input{Key: "attestation:w:u:1", Head: "ru"}
	t.JoinedInputs = append([]workflow.Input{held}, t.JoinedInputs...)
	t.ReadCompared = append([]workflow.Input{held}, t.ReadCompared...)
	return t
}

// settleFixpointPasses is the issue's own pull request's event at hw, for w.
func settleFixpointPasses() workflow.Event {
	return workflow.NewPullRequest(4, workflow.PullRequestEvent{Task: "w",
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "hw"}})
}

// settleFixpointFailed is the copy's pre: u's row and evidence fail w, in place of preSpared's pass.
func settleFixpointFailed(s workflow.State) workflow.State {
	s.Rows[1].Verdict = workflow.VerdictFail
	s.Evidence[len(s.Evidence)-1].Verdict = workflow.VerdictFail
	return s
}

// settleFixpointHold is the copy's wHold: a waits for its attestation at its only step, its row completed at h1, the
// read of its head standing for the inputs it needs, none. With b, b implements, needs a and waits for its
// attestation at its only step, its row completed at hb and its read of a at h1 standing.
func settleFixpointHold(withB bool) workflow.State {
	s := workflow.State{Issue: "LEG-1", Tree: "LEG-1", Generation: 1, Attests: true,
		Tasks: []workflow.Task{{ID: "a", Line: []workflow.LineStep{settleFixpointImpl()}, At: 1,
			State: workflow.TaskRunning, Wait: workflow.WaitAttestation, PassedHead: "h1", JoinedHead: "h1",
			JoinedInputs: []workflow.Input{{Key: "head:a", Head: "h1"}}, ReadComparedKnown: true}},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true}},
		Rows: []workflow.Row{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Commit: "h1", Completed: 2}}}
	if withB {
		s.Tasks = append(s.Tasks, workflow.Task{ID: "b", Line: []workflow.LineStep{settleFixpointImpl()}, At: 1,
			State: workflow.TaskRunning, Wait: workflow.WaitAttestation, Needs: []string{"a"}, PassedHead: "hb",
			JoinedHead: "hb", JoinedInputs: []workflow.Input{{Key: "a", Head: "h1"}, {Key: "head:b", Head: "hb"}},
			ReadCompared: []workflow.Input{{Key: "a", Head: "h1"}}, ReadComparedKnown: true})
		s.Runs = append(s.Runs, workflow.Run{Task: "b", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 2,
			Given: true})
		s.Rows = append(s.Rows, workflow.Row{Task: "b", Place: 1, Role: workflow.Implementer, Claim: "i", Commit: "hb",
			Completed: 3})
	}
	return s
}

// settleFixpointLeft checks that the settle, the case's event at index step, left the task at index task in state,
// waiting for wait.
func settleFixpointLeft(step, task int, state workflow.TaskState, wait string) func(*testing.T, []workflow.State, [][]workflow.Effect) {
	return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		if x := states[step].Tasks[task]; x.State != state || x.Wait != wait {
			t.Fatalf("the settle left %s %s, wait %q; want %s, wait %q", x.ID, x.State, x.Wait, state, wait)
		}
	}
}

// s6Witness is the copy's Witness.at_ (step_s6_test.go's s6At): task a running at place on the line
// planner, implementer, tester, reviewer, retro, merger, each step before it and its own entered once;
// its pull request open at h2, GitHub's merge state of it clean.
func s6Witness(place int64) workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: "p"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "v"},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: "i"},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "m"},
	}
	runs := make([]workflow.Run, 0, len(line))
	for i, step := range line[:min(int(place), len(line))] {
		entry := int64(1)
		if i == 4 {
			entry = 2
		}
		runs = append(runs, workflow.Run{Task: "a", Place: int64(i + 1), Role: step.Role, Claim: step.Claim, Entry: entry, Given: true})
	}
	return workflow.State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect",
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", MergeState: "clean"},
		Tasks:       []workflow.Task{{ID: "a", Line: line, At: place, State: workflow.TaskRunning}}, Runs: runs}
}

// lostTesterPoint is the nth point the core keeps of the tester's lost sessions at entry 1 of task a's
// step at place, ago before 5 hours, the time of lostTesterThird.
func lostTesterPoint(n, place int64, ago core.Time) workflow.LostWorker {
	return workflow.LostWorker{Claim: "t", Task: "a", Place: place, Entry: 1, At: 5*genHour - ago, N: n}
}

// lostTesterAt is task a at its tester's step keeping two points of the tester's lost sessions at
// place, firstAgo and secondAgo before the third.
func lostTesterAt(place int64, firstAgo, secondAgo core.Time) workflow.State {
	s := s6Witness(3)
	s.LostWorkers = []workflow.LostWorker{lostTesterPoint(1, place, firstAgo), lostTesterPoint(2, place, secondAgo)}
	return s
}

// lostTesterEntryPoint is the nth point the core keeps of the tester's lost sessions at entry of task
// a's step 3, ago before 5 hours.
func lostTesterEntryPoint(n, entry int64, ago core.Time) workflow.LostWorker {
	return workflow.LostWorker{Claim: "t", Task: "a", Place: 3, Entry: entry, At: 5*genHour - ago, N: n}
}

// lostTesterReentered is task a at its tester's step, which a move entered again (the tester's run of
// entry 2), keeping two points of the tester's lost sessions at the entry before it.
func lostTesterReentered() workflow.State {
	s := s6Witness(3)
	s.Runs = append(slices.Clone(s.Runs), workflow.Run{Task: "a", Place: 3, Role: workflow.Tester, Claim: "t", Entry: 2, Given: true})
	s.LostWorkers = []workflow.LostWorker{lostTesterEntryPoint(1, 1, 2000), lostTesterEntryPoint(2, 1, 1000)}
	return s
}

// lostTesterThird is the third end of the tester's session, at 5 hours, under the limit 3.
func lostTesterThird() workflow.Event {
	return workflow.NewWorkerLost(5*genHour, workflow.WorkerLost{Claim: "t", Role: workflow.Tester, Limit: 3})
}

// lostTesterStops is the third end of the tester's session at its step's run, the other two firstAgo
// and secondAgo before it: under the limit 3 it owes the entry no more, whenever the others fell; it tells
// the issue's architect that the restarts stopped, and keeps the third point.
func lostTesterStops(name string, firstAgo, secondAgo core.Time) stepCase {
	return stepCase{
		name:   name,
		start:  lostTesterAt(3, firstAgo, secondAgo),
		events: []workflow.Event{lostTesterThird()},
		check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			wantKinds(t, "the third end", effects[0], workflow.EffectNotice)
			if n := effects[0][0].Notice; n.Kind != workflow.NoticeRestartsStopped || n.To != "L-1/architect" || n.Task != "a" ||
				n.Place != 3 {
				t.Fatalf("the third end told %+v, want the architect's worker-restarts-stopped notice of task a at 3", n)
			}
			if want := append(lostTesterAt(3, firstAgo, secondAgo).LostWorkers, lostTesterPoint(3, 3, 0)); !reflect.DeepEqual(states[0].LostWorkers, want) {
				t.Errorf("the third end kept %+v, want %+v", states[0].LostWorkers, want)
			}
		},
	}
}

// retryEntersUnentered is step_s6_test.go's TestStepRetryOfAStepNoRunEnteredOwesItsStart at fresh (the
// copy's S6Cases.retry_enters_unentered): the retry of task a's tester's step, which no run entered,
// owes the step's start as a move's entry does, at a new entry 1, fresh as the retry asks, with its
// open, and the tester's run of entry 1 entered.
func retryEntersUnentered(fresh bool) stepCase {
	s := s6Witness(3)
	s.Runs = s.Runs[:2]
	name := "retry_enters_unentered"
	if fresh {
		name += "_fresh"
	}
	return stepCase{
		name:   name,
		start:  s,
		events: []workflow.Event{workflow.NewRetry(200, workflow.Retry{Role: workflow.Tester, Claim: "t", Reason: "again", Fresh: fresh})},
		check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			wantKinds(t, "the retry of a step no run entered", effects[0], workflow.EffectOweTask, workflow.EffectOpen)
			if o := effects[0][0].Owe; o.Entry != 1 || o.Fresh != fresh || o.Role != workflow.Tester || o.Place != 3 {
				t.Errorf("the retry owes %+v, want the tester's step 3 at a new entry 1, fresh %t", o, fresh)
			}
			if !slices.ContainsFunc(states[0].Runs, func(u workflow.Run) bool {
				return u.Task == "a" && u.Place == 3 && u.Role == workflow.Tester && u.Entry == 1
			}) {
				t.Errorf("the retry left the runs %+v, want the tester's run of entry 1 at place 3 entered", states[0].Runs)
			}
		},
	}
}

// childOpenAt3 is task a at its tester's step, place 3, while the Dispatch child L-11 of the issue is
// open.
func childOpenAt3() workflow.State {
	s := s6Witness(3)
	s.OpenChildren = []workflow.OpenChild{{Key: "L-11", Status: "backlog"}}
	return s
}

// childHeldBack is the tester's move back of task a to implementing, with its reason.
func childHeldBack() workflow.Event {
	return workflow.NewBackward(200, workflow.Backward{Task: "a", Role: workflow.Tester, To: workflow.Implementing,
		Reason: "the head fails", By: "t", Entry: 1})
}

// staleArchitectBack is the architect's move back of task a to implementing, read at generation 4.
func staleArchitectBack() workflow.Event {
	return workflow.NewBackward(200, workflow.Backward{Task: "a", Role: workflow.Architect, To: workflow.Implementing,
		Reason: "the head fails", Generation: 4})
}

// pullRequestOwnRowCases are the copy's Faults.PullRequestOwnRow states, which no generated line
// holds: task z at place 2 of [implementer, builder (implementing), merger], the only row the
// implementer's of place 1, completed at h2. A pull request event reads the builder's own row, which
// holds no completion, and records the pull request alone, open at h2, closed with z's work on
// main or off it, or merged at h3. The control: where the builder's own row is completed at h2 too,
// the event moves z on that row and ends the builder's run.
func pullRequestOwnRowCases() []stepCase {
	implementer := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true}
	builder := workflow.LineStep{Phase: workflow.Implementing, Role: "builder", Claim: "b"}
	merger := workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: "m"}
	tester := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"}
	z := func(onMain bool) workflow.Task {
		return workflow.Task{ID: "z", Line: []workflow.LineStep{implementer, builder, merger}, At: 2, State: workflow.TaskRunning,
			PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []workflow.Input{{Key: "head:z", Head: "h1"}},
			PullState: workflow.PullRequestOpen, PullHead: "h2", ReadComparedKnown: true, PassedHeadOnMain: onMain}
	}
	implRow := workflow.Row{Task: "z", Place: 1, Role: workflow.Implementer, Claim: "i", Commit: "h2", Completed: 100}
	builderRow := workflow.Row{Task: "z", Place: 2, Role: "builder", Claim: "b", Commit: "h2", Completed: 120}
	start := func(pr workflow.PullRequest, tasks []workflow.Task, rows ...workflow.Row) workflow.State {
		return workflow.State{Attests: true, RunningAgentsKnown: true, Generation: 3, Tasks: tasks, PullRequest: pr,
			Runs: []workflow.Run{
				{Task: "z", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true, Phase: workflow.Implementing},
				{Task: "z", Place: 2, Role: "builder", Claim: "b", Entry: 2, Given: true, Phase: workflow.Implementing}},
			OpenRuns: []workflow.OpenRun{{Generation: 3, Task: "z", Place: 2, Role: "builder", Claim: "b", Entry: 2}},
			Rows:     rows}
	}
	event := func(pr workflow.PullRequest) workflow.Event {
		return workflow.NewPullRequest(250, workflow.PullRequestEvent{Task: "z", PullRequest: pr})
	}
	pr := func(state, head string) workflow.PullRequest {
		return workflow.PullRequest{State: state, Head: head, Task: "z"}
	}
	recordsOnly := func(name string) func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			if a := states[0].Tasks[0]; len(effects[0]) != 0 || a.At != 2 || a.Wait != "" || a.Pass != 0 {
				t.Fatalf("%s: the event left z at %d waiting %q with pass %d and emitted %+v; want the pull request recorded alone",
					name, a.At, a.Wait, a.Pass, effects[0])
			}
		}
	}
	var cases []stepCase
	for _, c := range []struct {
		name  string
		pr    workflow.PullRequest
		tasks []workflow.Task
	}{
		{"pull_request_another_steps_row_open", pr(workflow.PullRequestOpen, "h2"), []workflow.Task{z(false)}},
		{"pull_request_another_steps_row_closed_on_main", pr(workflow.PullRequestClosed, "h2"),
			[]workflow.Task{z(true), {ID: "u", Line: []workflow.LineStep{tester}, State: workflow.TaskRunning}}},
		{"pull_request_another_steps_row_closed_off_main", pr(workflow.PullRequestClosed, "h2"), []workflow.Task{z(false)}},
		{"pull_request_another_steps_row_merged_elsewhere", pr(workflow.PullRequestMerged, "h3"), []workflow.Task{z(false)}},
	} {
		cases = append(cases, stepCase{name: c.name, start: start(c.pr, c.tasks, implRow), events: []workflow.Event{event(c.pr)},
			check: recordsOnly(c.name)})
	}
	open := pr(workflow.PullRequestOpen, "h2")
	return append(cases, stepCase{name: "pull_request_own_step_row_moves", start: start(open, []workflow.Task{z(false)}, implRow, builderRow),
		events: []workflow.Event{event(open)},
		check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			var ended bool
			for _, f := range effects[0] {
				ended = ended || f.Kind == workflow.EffectEndStep && f.Step.Role == "builder" && f.Step.Claim == "b" && f.Step.Entry == 2
			}
			if a := states[0].Tasks[0]; a.Wait != workflow.WaitAttestation || !ended {
				t.Fatalf("the builder's own row left z waiting %q and emitted %+v; want z waiting for attestation, the builder's run of entry 2 ended",
					a.Wait, effects[0])
			}
		}})
}

// The third task of siblingTestersSheet: a tester, a task that implements, or one that implements and is then
// reviewed.
const (
	siblingTester = iota
	siblingImplementer
	siblingReviewedImplementer
)

// siblingTestersSheet is the copy's Witnesses/SiblingTesters.sD, or Faults/SiblingHeadsWait.implCase for an
// implementer: w implements and is done at hw; v tests w, does not read t, and is done; t passed at h, the read of
// its own head standing for the inputs the loader gives it (record.StoredPlan.ReadInputs: its join's inputs and v's
// attestation of w at r), its join holding no attestation:w:v:1. A reviewed implementer stands at its review step,
// after its implementation.
func siblingTestersSheet(kind int) workflow.State {
	test := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "q", Attests: true}
	tester := workflow.Task{ID: "t", Line: []workflow.LineStep{test}, At: 1, State: workflow.TaskPassed,
		Needs: []string{"w"}, PassedHead: "h", JoinedHead: "h",
		JoinedInputs:      []workflow.Input{{Key: "head:t", Head: "h"}, {Key: "w", Head: "hw"}},
		ReadCompared:      []workflow.Input{{Key: "attestation:w:v:1", Head: "r"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true}
	switch kind {
	case siblingImplementer:
		tester.Line = []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i",
			Implements: true}}
	case siblingReviewedImplementer:
		tester.Line = []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i",
			Implements: true}, {Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "r"}}
		tester.At = 2
	}
	return workflow.State{Attests: true, RunningAgentsKnown: true,
		Tasks: []workflow.Task{
			{ID: "w", Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i",
				Implements: true}}, At: 1, State: workflow.TaskDone, PassedHead: "hw", JoinedHead: "hw",
				JoinedInputs: []workflow.Input{{Key: "head:w", Head: "hw"}}},
			{ID: "v", Line: []workflow.LineStep{test}, At: 1, State: workflow.TaskDone, Needs: []string{"w"},
				PassedHead: "hv", JoinedHead: "hv",
				JoinedInputs: []workflow.Input{{Key: "head:v", Head: "hv"}, {Key: "w", Head: "hw"}}},
			tester,
		},
		Evidence: []workflow.Attestation{
			{Task: "w", Attester: "t", Position: 1, Entry: 1, SourceHead: "hw", ReadHead: "rt", Verdict: workflow.VerdictPass},
			{Task: "w", Attester: "v", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "r", Verdict: workflow.VerdictPass}},
	}
}

// mergedUnreadHead is #9982's state: a is done at head-a; c needs a, passed at head-c, its record only
// the input its pass carried, its pull request merged at head-c; c's implementer ran at place 1. A read
// of head-c, where the record holds one, compared a@head-a, the inputs c needs now.
func mergedUnreadHead() workflow.State {
	line := []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}}
	return workflow.State{Attests: true,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 1, State: workflow.TaskDone, PassedHead: "head-a"},
			{ID: "c", Line: line, At: 1, State: workflow.TaskPassed, Needs: []string{"a"}, PassedHead: "head-c",
				JoinedHead: "head-c", JoinedInputs: []workflow.Input{{Key: "a", Head: "head-a"}},
				PullState: workflow.PullRequestMerged, PullHead: "head-c",
				ReadCompared: []workflow.Input{{Key: "a", Head: "head-a"}}, ReadComparedKnown: true},
		},
		Runs: []workflow.Run{{Task: "c", Place: 1, Role: workflow.Implementer, Claim: "impl-c", Entry: 1, Given: true}},
	}
}

// lackingReadHead: a is done at head-a; c needs a, passed at head-c, and the read of head-c lacks a; c's
// pull request is in state pull at head-c; c's implementer ran at place 1.
func lackingReadHead(pull string) workflow.State {
	s := mergedUnreadHead()
	s.Tasks[1].JoinedInputs = []workflow.Input{{Key: "head:c", Head: "head-c"}}
	s.Tasks[1].PullState = pull
	return s
}

// onMainOutsideHead: lackingReadHead with c's pull request open and c's passed head on main by another
// route (PassedHeadOnMain), the case R7 calls "a person merged it outside Legion's merge".
func onMainOutsideHead() workflow.State {
	s := lackingReadHead(workflow.PullRequestOpen)
	s.Tasks[1].PassedHeadOnMain = true
	return s
}

// gateLackingHead: a is done at head-a; m merges, needs a, and waits for attestation at the merge's
// gate, its implementer's row completed, the read of its head h lacking a; its pull request is open at h.
func gateLackingHead() workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}
	return workflow.State{Attests: true,
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskDone, PassedHead: "head-a"},
			{ID: "m", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation, Needs: []string{"a"},
				PassedHead: "h", JoinedHead: "h", JoinedInputs: []workflow.Input{{Key: "head:m", Head: "h"}},
				PullState: workflow.PullRequestOpen, PullHead: "h",
				ReadCompared: []workflow.Input{{Key: "a", Head: "head-a"}}, ReadComparedKnown: true,
				Line: []workflow.LineStep{impl, {Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}}},
		},
		Rows: []workflow.Row{{Task: "m", Place: 1, Role: workflow.Implementer, Completed: 1}},
		Runs: []workflow.Run{{Task: "m", Place: 1, Role: workflow.Implementer, Claim: "impl-m", Entry: 1, Given: true}},
	}
}

// gateMergedHead is gateLackingHead with m's own pull request #7 merged, into another issue's branch
// where intoBase, and, where loaded, as the issue's pull request.
func gateMergedHead(intoBase, loaded bool) workflow.State {
	s := gateLackingHead()
	s.Issue, s.Generation, s.Owner = "L-1", 1, "arch"
	s.Tasks[1].PullState, s.Tasks[1].PullMergedIntoIssueBase = workflow.PullRequestMerged, intoBase
	s.Tasks[1].PullRepo, s.Tasks[1].PullNumber = "o/r", 7
	s.Rows[0].Commit = "h"
	if loaded {
		s.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Head: "h", Repo: "o/r", Number: 7, Task: "m",
			MergedIntoIssueBase: intoBase}
	}
	return s
}

// gateMergedUnread is gateMergedHead(false, true) with no read of m's head h, and, where shut, a task o
// that implements and runs, so the gate stays shut: Witnesses/MergedGate.lean's and Main9982.lean's fixture.
func gateMergedUnread(shut bool) workflow.State {
	s := gateMergedHead(false, true)
	s.Tasks[1].JoinedInputs = nil
	if shut {
		impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}
		s.Tasks = append(s.Tasks, workflow.Task{ID: "o", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskRunning})
		s.Tasks[0].Needs = []string{"o"}
	}
	return s
}

// firstStartWaits is Faults/FirstStartRejoin.lean's firstStartCase "ha": on a plan that attests, a implements and
// passed at ha; d needs a, attests it (its one step tests), and waits before its first step.
func firstStartWaits() workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "ia", Implements: true}
	test := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t", Attests: true}
	return workflow.State{
		Issue: "L-13", Generation: 3, Attests: true,
		Tasks: []workflow.Task{
			{ID: "a", At: 1, State: workflow.TaskPassed, PassedHead: "ha", Line: []workflow.LineStep{impl}},
			{ID: "d", State: workflow.TaskRunning, Needs: []string{"a"}, Line: []workflow.LineStep{test}},
		},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "ia", Entry: 1, Given: true}},
		Rows: []workflow.Row{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "ia", Commit: "ha",
			Verdict: workflow.VerdictPass, Completed: 50}},
		LastEffect: 10,
	}
}

// firstStartGuard is the state of the first-start guard's cases: x implements and is done at its passed head h; q
// needs x and attests it (its one step tests), implements nothing, in state at place at, its own pull request merged
// to main at hq, its join holding x at h0, so stale. Neither holds a run, a wait or evidence.
func firstStartGuard(state workflow.TaskState, at int64) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl-x", Implements: true,
		Type: workflow.TypeImplementation}
	test := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "test-q", Attests: true,
		Type: workflow.TypeTesting}
	return workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 1, Owner: "LEG-1/architect", Attests: true, MovedAt: 50,
		RunningAgentsKnown: true,
		Tasks: []workflow.Task{
			{ID: "x", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskDone, PassedHead: "h",
				PullState: workflow.PullRequestMerged, PullHead: "h"},
			{ID: "q", Line: []workflow.LineStep{test}, At: at, State: state, Needs: []string{"x"},
				PassedHead: "hq", JoinedHead: "hq", JoinedInputs: []workflow.Input{{Key: "x", Head: "h0"}},
				JoinAttempt: 1, PullState: workflow.PullRequestMerged, PullHead: "hq"},
		},
	}
}

// firstStartGuardLeft checks that the settle left q as it was, in state at place at with Pass 0 and join attempt
// 1, and asked no join of it.
func firstStartGuardLeft(state workflow.TaskState, at int64) func(*testing.T, []workflow.State, [][]workflow.Effect) {
	return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		q := states[0].Tasks[1]
		if q.State != state || q.At != at || q.Pass != 0 || q.JoinAttempt != 1 || q.Wait != "" {
			t.Errorf("the settle left q %s at %d waiting %q, Pass %d, attempt %d; want it %s at %d, waiting for "+
				"nothing, Pass 0, attempt 1", q.State, q.At, q.Wait, q.Pass, q.JoinAttempt, state, at)
		}
		for _, e := range effects[0] {
			if e.Kind == workflow.EffectJoin && e.Join.Task == "q" {
				t.Errorf("the settle asked a join of q (attempt %d); want none", e.Join.Attempt)
			}
		}
	}
}

// firstStartGuardRejoined checks that the settle rejoined q: running, waiting for its join at attempt 2, Pass 1,
// with that join asked.
func firstStartGuardRejoined(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
	q := states[0].Tasks[1]
	if q.State != workflow.TaskRunning || q.Wait != workflow.WaitJoin || q.Pass != 1 || q.JoinAttempt != 2 {
		t.Errorf("the settle left q %s at %d waiting %q, Pass %d, attempt %d; want it running, waiting for its join, "+
			"Pass 1, attempt 2", q.State, q.At, q.Wait, q.Pass, q.JoinAttempt)
	}
	asked := false
	for _, e := range effects[0] {
		asked = asked || e.Kind == workflow.EffectJoin && e.Join.Task == "q" && e.Join.Attempt == 2
	}
	if !asked {
		t.Errorf("the settle asked no join of q at attempt 2")
	}
}

// lateReportOfMergedInput is Faults/LateReportTaken.lean's lateState, and with completed its currentState: a
// implements, passed at a1, its own pull request merged; c attests a, waits for attestation at its reviewer's place
// after the review returned a (its evidence holds c's fail of a), its pull request open at c1; the reviewer's row
// requested changes at c1 and is not completed, or with completed is completed at 50 and c waits for nothing.
func lateReportOfMergedInput(completed bool) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true,
		Type: workflow.TypeImplementation}
	review := workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "v", Attests: true,
		Type: workflow.TypeReview}
	merge := workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}
	c := workflow.Task{ID: "c", Line: []workflow.LineStep{review, merge}, At: 1, State: workflow.TaskRunning,
		Needs: []string{"a"}, AttestationTargets: []string{"a"}, Wait: workflow.WaitAttestation, JoinedHead: "c1",
		JoinedInputs: []workflow.Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: workflow.PullRequestOpen, PullHead: "c1"}
	row := workflow.Row{Task: "c", Place: 1, Role: workflow.Reviewer, Record: "rec-rev",
		Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "c1", Body: "fix a"}}
	if completed {
		c.Wait, row.Completed = "", 50
	}
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "c1", Repo: "o/r", Number: 12, Task: "c",
			MergeState: "clean"},
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskPassed, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []workflow.Input{{Key: "head:a", Head: "a1"}}, PullState: workflow.PullRequestMerged, PullHead: "a1"},
			c,
		},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Entry: 1, Given: true}},
		Rows: []workflow.Row{row},
		Evidence: []workflow.Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "c1", Verdict: workflow.VerdictFail}},
	}
}

// lostRoleStale is Faults/OweLeavesPlace.lean's stale: a at its testing place 3 again, the tester's start owed there
// at entry 2 refused (its role or model gone, #10082 design row 3, so no run of entry 2), the tester's run of entry 1
// still in the record.
func lostRoleStale() workflow.State {
	s := caseAt(3, false)
	s.Owed = []workflow.Owed{{Effect: 9, Claim: genClaim(workflow.Tester), Task: "a", Place: 3, Role: workflow.Tester, Entry: 2}}
	s.LastEffect = 9
	return s
}

// lostRoleCurrent is lostRoleStale with the tester's run of entry 2 in the record: a runs its step.
func lostRoleCurrent() workflow.State {
	s := lostRoleStale()
	s.Runs = append(s.Runs, caseRun("a", 3, workflow.Tester, 2))
	return s
}

// lostRoleLeftOwe is a at its testing place 3, the tester's run of entry 2 current and owed, and the start of entry 1
// there still owed beside it.
func lostRoleLeftOwe() workflow.State {
	s := lostRoleCurrent()
	s.Owed = []workflow.Owed{
		{Effect: 8, Claim: genClaim(workflow.Tester), Task: "a", Place: 3, Role: workflow.Tester, Entry: 1},
		{Effect: 9, Claim: genClaim(workflow.Tester), Task: "a", Place: 3, Role: workflow.Tester, Entry: 2}}
	return s
}

// lostRolePair is Faults/OweLeavesPlace.lean's pair: a at its checker step, its start owed at entry 2 and its run of
// entry 1 in the record; b at its own checker step, waiting for bWait, its checker's run of entry 1 the last there.
func lostRolePair(bWait string) workflow.State {
	checker := func(claim string) workflow.LineStep {
		return workflow.LineStep{Phase: workflow.StepPhase, Role: "checker", Claim: claim}
	}
	x := workflow.LineStep{Phase: workflow.StepPhase, Role: "x", Claim: genIssue + "/x"}
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{checker(genIssue + "/checker-a")}, At: 1, State: workflow.TaskRunning},
			{ID: "b", Line: []workflow.LineStep{checker(genIssue + "/checker-b"), x}, At: 1, State: workflow.TaskRunning, Wait: bWait}},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: "checker", Claim: genIssue + "/checker-a", Entry: 1, Given: true},
			{Task: "b", Place: 1, Role: "checker", Claim: genIssue + "/checker-b", Entry: 1, Given: true}},
		Owed:       []workflow.Owed{{Effect: 9, Claim: genIssue + "/checker-a", Task: "a", Place: 1, Role: "checker", Entry: 2}},
		LastEffect: 9}
}

// otherPlaceTesting is Faults/OtherPlaceReport.lean's testingAt: task a at its testing place at of `other tester`, the
// other role's run of entry 1 at place 1 and the tester's at place 2.
func otherPlaceTesting(at int64) workflow.State {
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{{ID: "a", At: at, State: workflow.TaskRunning, Line: []workflow.LineStep{
			{Phase: workflow.Testing, Role: "other", Claim: genClaim("other"), Type: workflow.TypeTesting},
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Type: workflow.TypeTesting}}}},
		Runs: []workflow.Run{caseRun("a", 1, "other", 1), caseRun("a", 2, workflow.Tester, 1)}}
}

// customPlace is Faults/OtherPlaceReport.lean's customAt: task a at place at of `other next`, both at step, waiting
// for wait, with next's run of entry 1 at place 2 (and the other role's at place 1 where a stands there); task z runs
// next at its own place on its own claim, its run of entry 2.
func customPlace(at int64, wait string) workflow.State {
	runs := []workflow.Run{caseRun("a", 2, "next", 1)}
	if at == 1 {
		runs = []workflow.Run{caseRun("a", 1, "other", 1), caseRun("a", 2, "next", 1)}
	}
	runs = append(runs, workflow.Run{Task: "z", Place: 1, Role: "next", Claim: genIssue + "/next-z", Entry: 2, Given: true})
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", At: at, State: workflow.TaskRunning, Wait: wait, Line: []workflow.LineStep{
				{Phase: workflow.StepPhase, Role: "other", Claim: genClaim("other")},
				{Phase: workflow.StepPhase, Role: "next", Claim: genClaim("next")}}},
			{ID: "z", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{
				{Phase: workflow.StepPhase, Role: "next", Claim: genIssue + "/next-z"}}}},
		Runs: runs}
}

// testedOnceAt2 is task a at its qa test, place 2 of `tester qa`, its tester's run of place 1 reported and its qa's run
// open.
func testedOnceAt2() workflow.State {
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{{ID: "a", At: 2, State: workflow.TaskRunning, Line: []workflow.LineStep{
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)},
			{Phase: workflow.Testing, Role: "qa", Claim: genClaim("qa")}}}},
		Runs: []workflow.Run{caseRun("a", 1, workflow.Tester, 1), caseRun("a", 2, "qa", 1)},
		Rows: []workflow.Row{{Task: "a", Place: 1, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Commit: "h2",
			Verdict: workflow.VerdictPass, Completed: 90}}}
}

// otherOnlyAt is task a at place at of its one testing step, the role other's, with that role's run of entry 1: the
// tester has no place on a's line.
func otherOnlyAt(at int64) workflow.State {
	return workflow.State{Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{{ID: "a", At: at, State: workflow.TaskRunning, Line: []workflow.LineStep{
			{Phase: workflow.Testing, Role: "other", Claim: genClaim("other")}}}},
		Runs: []workflow.Run{caseRun("a", 1, "other", 1)}}
}

// noRunTesterReport is a tester's pass on a, of no entry, from a claim that runs no run.
func noRunTesterReport() workflow.Report {
	r := caseReport("tester-no-run", workflow.Tester, 0, workflow.VerdictPass, "tests pass", caseTestBody)
	r.Claim = genIssue + "/x"
	return r
}

// refusedNotCurrentStep holds the answer to rule 9a's one refusal, the key unspent and the tasks as they were.
func refusedNotCurrentStep(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
	t.Helper()
	if len(effects[0]) != 1 || effects[0][0].Kind != workflow.EffectRefuse || effects[0][0].Refuse.Code != "HANDOFF_NOT_CURRENT_STEP" {
		t.Fatalf("the report answered %+v, want one refusal HANDOFF_NOT_CURRENT_STEP", effects[0])
	}
	if s := states[0]; len(s.Applied) != 0 || s.Tasks[0].Pass != 0 {
		t.Fatalf("the refusal left applied %v and a's pass %d, want the key unspent and no pass counted", s.Applied, s.Tasks[0].Pass)
	}
}

// ranAgainAt holds a fail of the place a stands at: a runs that step again at place with its pass raised.
func ranAgainAt(place int64) func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
	return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		t.Helper()
		if a := states[0].Tasks[0]; a.At != place || a.Pass != 1 || a.State != workflow.TaskRunning {
			t.Fatalf("the fail left a %s at %d, pass %d; want it running at %d, pass 1", a.State, a.At, a.Pass, place)
		}
	}
}

// lostRoleReport is the checker claim of b's run reporting a pass.
func lostRoleReport() workflow.Report {
	return workflow.Report{Key: "checker-b-1", Claim: genIssue + "/checker-b", Role: "checker", Task: "b", Generation: 3,
		Serving: 3, Entry: 1, Commit: "h2", Verdict: workflow.VerdictPass, Record: "rec-b", Version: 1, Session: "s-b"}
}

// rejoinRoundBefore is the copy's Faults/ApprovalAfterRejoin.lean beforeState: a implements and passed again at a1 after
// a maintainer's request for changes returned it; c reviews a and waits for its attestation, its reviewer's row
// completed at c1 and holding that request for changes. linked adds a linked pull request with a request for changes.
func rejoinRoundBefore(linked bool) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true, Type: workflow.TypeImplementation}
	review := workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "v", Attests: true, Type: workflow.TypeReview}
	s := workflow.State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "c1", Repo: "o/r", Number: 12, Task: "c", MergeState: workflow.MergeStateClean},
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskPassed, Pass: 1, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []workflow.Input{{Key: "head:a", Head: "a1"}}, PullState: workflow.PullRequestOpen, PullHead: "a1"},
			{ID: "c", Line: []workflow.LineStep{review}, At: 1, State: workflow.TaskRunning, Needs: []string{"a"}, Wait: workflow.WaitAttestation,
				JoinedHead: "c1", JoinedInputs: []workflow.Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1, PullState: workflow.PullRequestOpen, PullHead: "c1"},
		},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Entry: 1, Given: true}},
		Rows: []workflow.Row{{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Commit: "c1", Summary: "review", Record: "c-review",
			Version: 1, Report: `{"review":1}`, Session: "s-rev", Completed: 50,
			Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "c1", Body: "fix a", Person: true}}},
		Evidence: []workflow.Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "c1", Verdict: workflow.VerdictFail, Report: "c-review"}},
	}
	if linked {
		s.Linked = []workflow.PullRequest{{State: workflow.PullRequestOpen, Head: "l1", Repo: "o/l", Number: 3,
			Decision: workflow.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "l1", Person: true}}}
	}
	return s
}

// rejoinRoundAfter is rejoinRoundBefore as the copy's settle leaves it: c joined again at attempt 2, its pass raised,
// its reviewer's row cleared but for the completion's time (rejoinedRow).
func rejoinRoundAfter() workflow.State {
	s := rejoinRoundBefore(false)
	s.Tasks[1].Wait, s.Tasks[1].Pass, s.Tasks[1].JoinAttempt = workflow.WaitJoin, 1, 2
	s.Rows = []workflow.Row{{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Completed: 50}}
	s.LastEffect = 1
	return s
}

// rejoinRoundWaiting is rejoinRoundAfter after the engine's writes of a request for changes during the rejoin's
// join: a second request for changes returned a and put c in its attestation wait over its join wait, a review
// recorded d as c's decision, and a passed again at a1.
func rejoinRoundWaiting(d workflow.ReviewDecision) workflow.State {
	s := rejoinRoundAfter()
	s.Tasks[0].Pass = 2
	s.Tasks[1].Wait = workflow.WaitAttestation
	s.Rows[0].Decision = d
	s.Evidence = []workflow.Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 2, SourceHead: "a1",
		ReadHead: "c1", Verdict: workflow.VerdictFail}}
	return s
}

// rejoinRoundJoined is rejoinRoundAfter after c's join ended and its reviewer started on the new join (entry 2), d
// being c's decision then.
func rejoinRoundJoined(d workflow.ReviewDecision) workflow.State {
	s := rejoinRoundAfter()
	s.Tasks[1].Wait = ""
	s.Runs = append(s.Runs, workflow.Run{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
	s.Rows[0].Decision = d
	return s
}

// rejoinRoundHeld is the state of rejoinRoundWaiting with a person's approval at c1, as the copy's settle leaves it
// (c joined again at attempt 3, the approval held on its row), after c's join ended and its reviewer started on
// the new join (entry 2); moved, the join moved c's pull request's head to c2. The state is the Go step's, as both
// copies start from it.
func rejoinRoundHeld(moved bool) workflow.State {
	s, _ := workflow.Step(rejoinRoundWaiting(workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "c1", Body: "ok", Person: true}),
		workflow.NewSettle(300))
	s.Tasks = slices.Clone(s.Tasks)
	s.Tasks[1].Wait = ""
	if moved {
		s.PullRequest.Head, s.Tasks[1].PullHead, s.Tasks[1].JoinedHead = "c2", "c2", "c2"
	}
	s.Runs = append(slices.Clone(s.Runs), workflow.Run{Task: "c", Place: 1, Role: workflow.Reviewer, Claim: "v", Entry: 2, MovedBack: true, Given: true})
	return s
}

// rejoinRoundReport is c's reviewer's report on the new join, at c1, bringing no decision of its own.
func rejoinRoundReport() workflow.Report { return rejoinRoundReportAt("c1") }

// rejoinRoundReportAt is rejoinRoundReport at head.
func rejoinRoundReportAt(head string) workflow.Report {
	return workflow.Report{Key: "c-review-2", Claim: "v", Role: workflow.Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 2,
		Commit: head, Summary: "review", Body: `{"review":2}`, Record: "c-review-2", Version: 2, Session: "s-rev"}
}

// firstJoinSentBack is the copy's FirstJoinRules.fjState: a implements, in state aState with Pass 1 and its passed
// head a1; x implements nothing, needs a, reviews (attesting) then accepts, runs at its review and waits for its
// attestation at join attempt 1 with the joined head joined; x's reviewer's row holds a person's request for changes at
// a1 and no completion; a's fail evidence by x is at entry 0.
func firstJoinSentBack(aState workflow.TaskState, joined string) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-9/impl", Implements: true,
		Type: workflow.TypeImplementation}
	review := workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "LEG-9/rev", Attests: true,
		Type: workflow.TypeReview}
	accept := workflow.LineStep{Phase: workflow.Accepting, Role: workflow.Architect, Claim: "LEG-9/architect",
		Type: "acceptance", Owner: true}
	return workflow.State{Issue: "LEG-9", Tree: "LEG-9", Generation: 2, Owner: "LEG-9/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "a1", Number: 9, Task: "x"},
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: aState, Pass: 1, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []workflow.Input{{Key: "head:a", Head: "a1"}}, PullState: workflow.PullRequestOpen,
				PullHead: "a1"},
			{ID: "x", Line: []workflow.LineStep{review, accept}, At: 1, State: workflow.TaskRunning,
				Wait: workflow.WaitAttestation, Needs: []string{"a"}, JoinedHead: joined, JoinAttempt: 1,
				PullState: workflow.PullRequestOpen, PullHead: "a1"}},
		Rows: []workflow.Row{{Task: "x", Place: 1, Role: workflow.Reviewer, Decision: workflow.ReviewDecision{
			State: workflow.DecisionChangesRequested, Head: "a1", Body: "a is wrong", Person: true}}},
		Evidence: []workflow.Attestation{{Task: "a", Attester: "x", Position: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "a1", Verdict: workflow.VerdictFail}},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "LEG-9/impl", Entry: 1, Given: true},
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "LEG-9/impl", Entry: 2, Given: true}},
	}
}

// firstJoinBeside is the copy's FirstJoinRules.verifyingCase and runningCase: firstJoinSentBack with a passed again,
// beside a third task v that implements, at its one place, in state vState.
func firstJoinBeside(vState workflow.TaskState) workflow.State {
	s := firstJoinSentBack(workflow.TaskPassed, "")
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-9/impl", Implements: true,
		Type: workflow.TypeImplementation}
	s.Tasks = append(s.Tasks, workflow.Task{ID: "v", Line: []workflow.LineStep{impl}, At: 1, State: vState})
	return s
}

// lateReviewReport is Faults/LateReportTaken.lean's lateReport: c's reviewer's report of that review, at c1.
func lateReviewReport() workflow.Report {
	return workflow.Report{Key: "rev-late", Claim: "v", Role: workflow.Reviewer, Task: "c", Generation: 3, Serving: 3,
		Entry: 1, Commit: "c1", Summary: "review", Body: `{"review":1}`, Record: "rec-rev",
		Version: 1, Session: "s-rev"}
}

// placeZeroOwnRun is Faults/PlaceZeroOwnRun.lean's state: a version took t's merge off its line while t was stopped,
// so t runs again at its implementer step and holds its merger run of entry 1 under tClaim at place 0, recorded at
// merging; m stands at its merge, whose merger run of entry 2 under mClaim is open with no row where withM, and
// unstarted (so t's run is the merger's newest) where not.
func placeZeroOwnRun(tClaim, mClaim string, withM bool) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true,
		Type: workflow.TypeImplementation}
	implM := impl
	implM.Claim = "i2"
	runs := []workflow.Run{
		{Task: "t", Place: 0, Role: workflow.Merger, Claim: tClaim, Entry: 1, Given: true, Phase: workflow.Merging},
		{Task: "t", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true, Phase: workflow.Implementing},
	}
	if withM {
		runs = append(runs, workflow.Run{Task: "m", Place: 2, Role: workflow.Merger, Claim: mClaim, Entry: 2, Given: true, Phase: workflow.Merging})
	}
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "t", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskRunning},
			{ID: "m", Line: []workflow.LineStep{implM, {Phase: workflow.Merging, Role: workflow.Merger, Claim: mClaim}}, At: 2,
				State: workflow.TaskRunning},
		},
		Runs: runs,
	}
}

// placeZeroLateMerger is Faults/PlaceZeroOwnRun.lean's lateMerger: t's late merger completion under claim, of entry
// 0, naming t.
func placeZeroLateMerger(claim string) workflow.Report {
	return workflow.Report{Key: "late-merger", Claim: claim, Role: workflow.Merger, Task: "t", Generation: 3, Serving: 3,
		Commit: "t1", Summary: "merged", Record: "rec-t", Version: 1, Session: "s-t"}
}

// placeZeroLateMergerAt is placeZeroLateMerger naming entry, the report's served entry.
func placeZeroLateMergerAt(claim string, entry int64) workflow.Report {
	r := placeZeroLateMerger(claim)
	r.Entry = entry
	return r
}

// placeZeroMergeUntouched fails t where the step wrote m's merge row or named m's step.
func placeZeroMergeUntouched(t *testing.T, s workflow.State, effects []workflow.Effect) {
	t.Helper()
	for _, row := range s.Rows {
		if row.Task == "m" {
			t.Errorf("the step wrote m's row %+v; t's report is no report of m's run", row)
		}
	}
	for _, e := range effects {
		if e.Kind == workflow.EffectReportStep && e.Step.Task == "m" {
			t.Errorf("the step reported m's step %+v; t's report is no report of m's run", e.Step)
		}
	}
}

// placeZeroRefusedUnspent fails t where the step did anything but refuse code: a row written, the key spent, or an
// effect beside the one refusal.
func placeZeroRefusedUnspent(t *testing.T, s workflow.State, effects []workflow.Effect, code string) {
	t.Helper()
	if len(effects) != 1 || effects[0].Kind != workflow.EffectRefuse || effects[0].Refuse.Code != code {
		t.Errorf("the report's effects = %+v, want one refusal %s", effects, code)
	}
	if len(s.Rows) != 0 || len(s.Applied) != 0 {
		t.Errorf("the refusal left rows %+v and applied %v, want no row and the key unspent", s.Rows, s.Applied)
	}
}

// placeZeroRace is a version that took t's test step off its line: t runs again at its implementer step and holds
// its tester run of entry 1 under claim c at place 0, recorded at testing. m stands at its test step, whose tester run
// of entry 2 under the same claim has started, given and not reported.
func placeZeroRace() workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true,
		Type: workflow.TypeImplementation}
	implM := impl
	implM.Claim = "i2"
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "t", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskRunning},
			{ID: "m", Line: []workflow.LineStep{implM, {Phase: workflow.Testing, Role: workflow.Tester, Claim: "c"}}, At: 2,
				State: workflow.TaskRunning},
		},
		Runs: []workflow.Run{
			{Task: "t", Place: 0, Role: workflow.Tester, Claim: "c", Entry: 1, Given: true, Phase: workflow.Testing},
			{Task: "t", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true, Phase: workflow.Implementing},
			{Task: "m", Place: 2, Role: workflow.Tester, Claim: "c", Entry: 2, Given: true, Phase: workflow.Testing},
		},
	}
}

// placeZeroLateTester is t's late tester pass under claim c, naming t's entry 1, with its report.
func placeZeroLateTester() workflow.Report {
	return workflow.Report{Key: "late-tester", Claim: "c", Role: workflow.Tester, Task: "t", Generation: 3, Serving: 3,
		Entry: 1, Commit: "t1", Verdict: workflow.VerdictPass, Summary: "passed", Record: "rec-t", Version: 1, Session: "s-t",
		Body: "tested"}
}

// onMainStaleJoin is Faults/OnMainStaleJoinSkips.lean's classState, ClassifyB's state at the settle after a's pass
// at head-a1: a implements and passed again at head-a1, its own head read; b tests a, passed at Pass 0, its join
// holding a at head-a and its evidence a pass of a at head-a, its own pull request merged to main.
func onMainStaleJoin() workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl-a", Implements: true,
		Type: workflow.TypeImplementation}
	test := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "test-b", Attests: true,
		Type: workflow.TypeTesting}
	return workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 1, Owner: "LEG-1/architect", Attests: true, MovedAt: 100,
		RunningAgentsKnown: true,
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskPassed, Pass: 1, PassedHead: "head-a1",
				JoinedHead: "head-a1", JoinedInputs: []workflow.Input{{Key: "head:a", Head: "head-a1"}},
				PullState: workflow.PullRequestOpen, PullHead: "head-a1"},
			{ID: "b", Line: []workflow.LineStep{test}, At: 1, State: workflow.TaskPassed, Needs: []string{"a"},
				PassedHead: "head-b", JoinedHead: "head-b", JoinedInputs: []workflow.Input{{Key: "a", Head: "head-a"}},
				JoinAttempt: 1, PullState: workflow.PullRequestMerged, PullHead: "head-b"},
		},
		Evidence: []workflow.Attestation{{Task: "a", Attester: "b", Position: 1, Entry: 1, SourceHead: "head-a",
			ReadHead: "head-b", Verdict: workflow.VerdictPass, Report: "test-b-report"}},
		Runs: []workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "impl-a", Entry: 2, Given: true},
			{Task: "b", Place: 1, Role: workflow.Tester, Claim: "test-b", Entry: 1, Given: true}},
	}
}

// onMainWaiting is Faults/OnMainWaitingPasses.lean's waitState pull: a implements and passed again at head-a1, with no
// read of that head and no run in this generation; m tests a, never passed, and waits for its attestation after its
// fail of a at head-a, its join holding a at head-a, its own pull request in pull.
func onMainWaiting(pull string) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl-a", Implements: true,
		Type: workflow.TypeImplementation}
	test := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "test-m", Attests: true,
		Type: workflow.TypeTesting}
	return workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 2, Owner: "LEG-1/architect", Attests: true, MovedAt: 100,
		RunningAgentsKnown: true,
		Tasks: []workflow.Task{
			{ID: "a", Line: []workflow.LineStep{impl}, At: 1, State: workflow.TaskPassed, Pass: 1, PassedHead: "head-a1",
				JoinedHead: "head-a1", JoinedInputs: []workflow.Input{{Key: "head:a", Head: "head-a1"}},
				PullState: workflow.PullRequestOpen, PullHead: "head-a1"},
			{ID: "m", Line: []workflow.LineStep{test}, At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation,
				Needs: []string{"a"}, JoinedHead: "head-m", JoinedInputs: []workflow.Input{{Key: "a", Head: "head-a"}},
				JoinAttempt: 1, PullState: pull, PullHead: "head-m"},
		},
		Evidence: []workflow.Attestation{{Task: "a", Attester: "m", Position: 1, Entry: 1, SourceHead: "head-a",
			ReadHead: "head-m", Verdict: workflow.VerdictFail, Report: "test-m-report"}},
		Rows: []workflow.Row{{Task: "m", Place: 1, Role: workflow.Tester, Claim: "test-m", Completed: 50,
			Verdict: workflow.VerdictFail, Report: "test-m-report"}},
		Runs: []workflow.Run{{Task: "m", Place: 1, Role: workflow.Tester, Claim: "test-m", Entry: 1, Given: true}},
	}
}

// waitingRejoined checks onMainWaiting(pull) after a settle: m rejoined (running at its test, waiting for its join at
// attempt 2, Pass 1, its pull request in pull, passed head ""), its join asked at attempt 2, and a returned to its
// implementation (running, Pass 2).
func waitingRejoined(pull string) func(*testing.T, []workflow.State, [][]workflow.Effect) {
	return func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
		m := states[0].Tasks[1]
		if m.At != 1 || m.State != workflow.TaskRunning || m.Wait != workflow.WaitJoin || m.Pass != 1 ||
			m.JoinAttempt != 2 || m.PullState != pull || m.PassedHead != "" {
			t.Errorf("the settle left m %s at %d waiting %q, Pass %d, attempt %d, pull request %q, passed head %q; "+
				"want it running at 1, waiting for its join, Pass 1, attempt 2, %s, passed head \"\"",
				m.State, m.At, m.Wait, m.Pass, m.JoinAttempt, m.PullState, m.PassedHead, pull)
		}
		asked := false
		for _, e := range effects[0] {
			asked = asked || e.Kind == workflow.EffectJoin && e.Join.Task == "m" && e.Join.Attempt == 2
		}
		if !asked {
			t.Errorf("the settle asked no join of m at attempt 2")
		}
		if a := states[0].Tasks[0]; a.State != workflow.TaskRunning || a.Pass != 2 {
			t.Errorf("the settle left a %s at Pass %d; want it returned: running, Pass 2", a.State, a.Pass)
		}
	}
}

// noRunHead is mergedUnreadHead with c's pull request in state pull and no run of c: the plan
// carried into a generation that holds none.
func noRunHead(pull string) workflow.State {
	s := mergedUnreadHead()
	s.Tasks[1].PullState = pull
	s.Runs = nil
	return s
}

// gateNoRunHead is gateLackingHead with no read of m's head and no run of m: the plan carried into a
// generation that holds none.
func gateNoRunHead() workflow.State {
	s := gateLackingHead()
	s.Tasks[1].JoinedInputs = nil
	s.Runs = nil
	return s
}

// attesterNoRunHead: a is done at head-a; t implements nothing, attests at its one place, needs a, and
// passed at head-t with its join's input a@head-a, no read of head-t and no run of t.
func attesterNoRunHead() workflow.State {
	s := mergedUnreadHead()
	s.Tasks[1] = workflow.Task{ID: "t", Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester,
		Claim: "tester", Attests: true}}, At: 1, State: workflow.TaskPassed, Needs: []string{"a"}, PassedHead: "head-t",
		JoinedHead: "head-t", JoinedInputs: []workflow.Input{{Key: "a", Head: "head-a"}}}
	s.Runs = nil
	return s
}

// inputsChangedHead is lackingReadHead with the read of head-c holding a@head-a, c's pull request open,
// and a passed again at head-a2.
func inputsChangedHead() workflow.State {
	s := mergedUnreadHead()
	s.Tasks[0].PassedHead = "head-a2"
	s.Tasks[1].JoinedInputs = []workflow.Input{{Key: "a", Head: "head-a"}, {Key: "head:c", Head: "head-c"}}
	s.Tasks[1].PullState = workflow.PullRequestOpen
	return s
}

// mergingDigestHead is the copy's merging withDigest: LEG-7 on an attesting plan of one task, m, which
// implemented at m1 and stands at its testing step, which attests its own work; its record holds the
// answer of the read of m1 and, beside it, the digest of the inputs that read compared.
func mergingDigestHead() workflow.State {
	return workflow.State{Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "m1", Number: 12, Task: "m"}, MovedAt: 100,
		Tasks: []workflow.Task{{ID: "m", Line: []workflow.LineStep{
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer", Implements: true},
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester", Attests: true},
			{Phase: workflow.Retro, Role: workflow.Implementer, Claim: "LEG-7/implementer"},
			{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"},
		}, At: 2, State: workflow.TaskRunning, PassedHead: "m1", JoinedHead: "m1",
			JoinedInputs: []workflow.Input{{Key: "head:m", Head: "m1"}, {Key: "read:m", Head: "digest-m"}},
			PullState:    workflow.PullRequestOpen, PullHead: "m1"}},
		Runs: []workflow.Run{
			{Task: "m", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/implementer", Entry: 1, Given: true},
			{Task: "m", Place: 2, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true}}}
}

// mergingReport is the copy's mReport: m's tester passes at m1, its read proving m@m1.
func mergingReport() workflow.Report {
	return workflow.Report{Key: "m-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "m", Generation: 3, Serving: 3,
		Entry: 1, Commit: "m1", Verdict: workflow.VerdictPass, Summary: "tests pass", Body: caseTestBody,
		Record: "rec-m", Version: 1, Session: "s-tester",
		Read: workflow.AttestationRead{Task: "m", Position: 2, Head: "m1", Entry: 1, Inputs: []workflow.Input{{Key: "m", Head: "m1"}}}}
}

// gateAttesterNoRunHead is the copy's gateAttesterNoRun: a done; m implements nothing (its tester attests
// a, then it merges) and waits for attestation at place 1, its gate, its pull request open, with no read
// of its head and no run of m in the generation.
func gateAttesterNoRunHead() workflow.State {
	s := mergedUnreadHead()
	s.Tasks[1] = workflow.Task{ID: "m", Line: []workflow.LineStep{
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "tester", Attests: true},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}}, At: 1, State: workflow.TaskRunning,
		Wait: workflow.WaitAttestation, Needs: []string{"a"}, PassedHead: "head-m", JoinedHead: "head-m",
		JoinedInputs: []workflow.Input{{Key: "a", Head: "head-a"}}, PullState: workflow.PullRequestOpen, PullHead: "head-m"}
	s.Runs = nil
	return s
}

// throughAttesterHead is the copy's throughAttester TaskRunning: i implements and runs; n implements
// nothing, is done and needs i; t implements, needs n, and passed at head-t with no read and no run.
func throughAttesterHead() workflow.State {
	impl := []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "impl", Implements: true}}
	return workflow.State{Attests: true, Tasks: []workflow.Task{
		{ID: "i", Line: impl, At: 1, State: workflow.TaskRunning, PassedHead: "head-i"},
		{ID: "n", Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "tester", Attests: true}},
			At: 1, State: workflow.TaskDone, Needs: []string{"i"}, PassedHead: "head-n"},
		{ID: "t", Line: impl, At: 1, State: workflow.TaskPassed, Needs: []string{"n"}, PassedHead: "head-t", JoinedHead: "head-t",
			PullState: workflow.PullRequestOpen, PullHead: "head-t"}}}
}

// lackingBothHead is the copy's lacking_start_names_inputs state: a done at head-a and b at head-b; c
// needs both, passed at head-c, and the read of head-c, which compared both, found neither.
func lackingBothHead() workflow.State {
	s := lackingReadHead(workflow.PullRequestOpen)
	b := s.Tasks[0]
	b.ID, b.PassedHead = "b", "head-b"
	c := s.Tasks[1]
	c.Needs, c.ReadCompared = []string{"a", "b"}, []workflow.Input{{Key: "a", Head: "head-a"}, {Key: "b", Head: "head-b"}}
	s.Tasks = []workflow.Task{s.Tasks[0], b, c}
	return s
}

// mergedShutGateHead is the copy's shutGate PullRequestMerged: m at its merge's gate with no read of h,
// its own pull request merged to main and the issue's, while o, which implements, runs.
func mergedShutGateHead() workflow.State {
	return gateMergedUnread(true)
}

// integrationWithD is the copy's integration PullRequestMerged: t implements nothing, reads a and c, both
// done, and runs its one tester, which attests both; a's own pull request merged to main; d implements,
// needs a, and runs at its implementation step.
func integrationWithD() workflow.State {
	done := func(id, claim, head, pull string) workflow.Task {
		return workflow.Task{ID: id, Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer,
			Claim: claim, Implements: true}}, At: 1, State: workflow.TaskDone, PassedHead: head, JoinedHead: head,
			JoinedInputs: []workflow.Input{{Key: "head:" + id, Head: head}}, PullState: pull}
	}
	return workflow.State{Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect", Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "t1", Number: 12, Task: "t"}, MovedAt: 100,
		Tasks: []workflow.Task{done("a", "LEG-7/impl-a", "a1", workflow.PullRequestMerged), done("c", "LEG-7/impl-b", "c1", ""),
			{ID: "d", Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/impl-d",
				Implements: true}}, At: 1, State: workflow.TaskRunning, Needs: []string{"a"}},
			{ID: "t", Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester", Attests: true,
				Type: workflow.TypeTesting}}, At: 1, State: workflow.TaskRunning, Needs: []string{"a", "c"}, AttestationTargets: []string{"a", "c"}, JoinedHead: "t0",
				JoinedInputs: []workflow.Input{{Key: "a", Head: "a0"}, {Key: "c", Head: "c0"}}, JoinAttempt: 1,
				PullState: workflow.PullRequestOpen, PullHead: "t1"}},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-a", Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-b", Entry: 1, Given: true},
			{Task: "d", Place: 1, Role: workflow.Implementer, Claim: "LEG-7/impl-d", Entry: 1, Given: true},
			{Task: "t", Place: 1, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true}}}
}

// integrationFails is the copy's tFails: t's tester fails naming a and c, its read holding them at a1 and c1.
func integrationFails() workflow.Report {
	return workflow.Report{Key: "t-fail", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "t", Generation: 3, Serving: 3,
		Entry: 1, Commit: "t1", Verdict: workflow.VerdictFail, Summary: "tests fail", Body: caseFailBody,
		Record: "rec-t", Version: 1, Session: "s-tester", FailedTasks: []string{"a", "c"},
		Read: workflow.AttestationRead{Task: "t", Position: 1, Entry: 1, Attempt: 1, Head: "t1",
			Inputs: []workflow.Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}}}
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

// agentWaitStart is task a waiting at its reviewing step, place 4, for its agent: the start the
// runner keeps for it, episode 10, carries the failure its input returned with.
func agentWaitStart() workflow.State {
	s := caseAt(4, false)
	s.Generation = 3
	s.Tasks[0].Wait = workflow.WaitAgent
	s.AgentWaiters = []workflow.AgentWaiter{{Generation: 3, Task: "a", Place: 4, Role: workflow.Reviewer,
		Claim: genClaim(workflow.Reviewer), ClaimAgent: genClaim(workflow.Reviewer), Since: 200, Episode: 10,
		Start: workflow.Owe{Task: "a", Place: 4, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer),
			Phase: workflow.Reviewing, Failed: workflow.FailedInput{Input: "input", Head: "head"}}}}
	s.LastEffect = 10
	return s
}

func TestAgentWaitAgreesWithLean(t *testing.T) {
	requireLean(t)
	start := agentWaitStart
	point := workflow.NewWorkPoint(300, "start", "LEG-7/a/4/reviewer/agent-wait", 10)
	tests := []struct {
		name       string
		change     func(*workflow.State)
		event      workflow.Event
		want       []workflow.EffectKind
		withdrawal core.Withdrawal
	}{
		{"free", nil, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen}, ""},
		{"free_work_point", nil, point, []workflow.EffectKind{workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen}, ""},
		{"wrong_work_point", nil, workflow.NewWorkPoint(300, "start", "wrong", 10), nil, ""},
		{"stale_event", nil, workflow.NewAgentAvailable(300, 2), nil, ""},
		{"removed", func(s *workflow.State) { s.Tasks = nil }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.TaskWithdrawn},
		{"superseded", func(s *workflow.State) { s.Tasks[0].Wait = "" }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.EntrySuperseded},
		{"changed_claim", func(s *workflow.State) { s.Tasks[0].Line[3].Claim = "new" }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.NoLongerWanted},
		{"changed_agent", func(s *workflow.State) { s.Tasks[0].Line[3].Agent = "new" }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.NoLongerWanted},
		{"changed_start", func(s *workflow.State) { s.AgentWaiters[0].Start.Phase = workflow.Testing }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.NoLongerWanted},
		{"done_task", func(s *workflow.State) { s.Tasks[0].State = workflow.TaskDone }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.EntrySuperseded},
		{"old_generation", func(s *workflow.State) { s.AgentWaiters[0].Generation = 2 }, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectMoot}, core.RunEnd},
		{"busy_snapshot", func(s *workflow.State) {
			s.RunningAgentsKnown = true
			s.RunningAgents = []workflow.AgentOccupant{{Task: "other", ClaimAgent: genClaim(workflow.Reviewer)}}
		}, point, nil, ""},
		{"children_held", func(s *workflow.State) { s.Tasks[0].AgentHeldByChildren = true }, point, nil, ""},
		{"busy_fallback", func(s *workflow.State) {
			s.Tasks = append(s.Tasks, workflow.Task{ID: "other", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Reviewer)}}})
		}, point, nil, ""},
		{"children_occupant", func(s *workflow.State) {
			s.RunningAgentsKnown = true
			s.RunningAgents = []workflow.AgentOccupant{{Task: "other", ClaimAgent: genClaim(workflow.Reviewer), ChildrenHeld: true}}
		}, point, []workflow.EffectKind{workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen}, ""},
		{"earlier_legacy", func(s *workflow.State) {
			s.Tasks = append(s.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAgent,
				Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)}}})
			s.AgentWaiters = append([]workflow.AgentWaiter{{Generation: 3, Task: "b", Place: 1, Role: workflow.Reviewer,
				Claim: genClaim(workflow.Reviewer), ClaimAgent: genClaim(workflow.Reviewer), Since: 100}}, s.AgentWaiters...)
		}, workflow.NewAgentAvailable(300, 3), nil, ""},
		{"tie_order", func(s *workflow.State) {
			s.Tasks = append(s.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAgent,
				Line: []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer)}}})
			s.AgentWaiters = append(s.AgentWaiters, workflow.AgentWaiter{Generation: 3, Task: "b", Place: 1, Role: workflow.Reviewer,
				Claim: genClaim(workflow.Reviewer), ClaimAgent: genClaim(workflow.Reviewer), Since: 200, Episode: 11,
				Start: workflow.Owe{Task: "b", Place: 1, Role: workflow.Reviewer, Claim: genClaim(workflow.Reviewer), Phase: workflow.Reviewing}})
			s.LastEffect = 11
		}, workflow.NewAgentAvailable(300, 3), []workflow.EffectKind{workflow.EffectClose, workflow.EffectOweTask, workflow.EffectOpen}, ""},
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			s := start()
			if c.change != nil {
				c.change(&s)
			}
			events := []workflow.Event{c.event, c.event}
			states, effects := goAnswers(s, events)
			wantKinds(t, c.name, effects[0], c.want...)
			if c.withdrawal != "" && effects[0][0].Moot.By != c.withdrawal {
				t.Fatalf("withdrawal = %q, want %q", effects[0][0].Moot.By, c.withdrawal)
			}
			if len(c.want) == 3 && (!effects[0][1].Owe.FromAgentWait || effects[0][1].Owe.Failed.Input != "input" || effects[0][0].Close.Outcome != core.Started) {
				t.Fatalf("start lost identity or failure: %+v", effects[0])
			}
			if c.name == "tie_order" && (len(states[0].AgentWaiters) != 1 || states[0].AgentWaiters[0].Task != "b" || effects[0][1].Owe.Task != "a") {
				t.Fatalf("tie did not start the earlier task: %+v %+v", states[0].AgentWaiters, effects[0])
			}
			if len(effects[1]) != 0 || !reflect.DeepEqual(states[0], states[1]) {
				t.Fatalf("repeated event changed state: %+v", effects[1])
			}
			d, err := compareWithLean(leancopy.Copy, goWorkflow, s, events, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil {
				t.Fatal(d)
			}
		})
	}
}

// severalMergesCases compare the report and release paths of the three core
// cases in several_merges_merger_test.go. Check Go's answer independently so
// a fixture that never reaches the intended branch cannot silently agree.
func severalMergesCases() []stepCase {
	const implA, implB, merger = "impl-a", "impl-b", "merger"
	line := func(impl string) []workflow.LineStep {
		return []workflow.LineStep{
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: impl, Implements: true},
			{Phase: workflow.Merging, Role: workflow.Merger, Claim: merger},
		}
	}
	start := func() workflow.State {
		return workflow.State{
			Issue: genIssue, Tree: genTree, Generation: 3, Owner: genOwner, LastEffect: 10,
			PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "b1", Repo: "o/r", Number: 12, Task: "b"},
			Tasks: []workflow.Task{
				{ID: "a", Line: line(implA), At: 2, State: workflow.TaskRunning, PassedHead: "a1"},
				{ID: "b", Line: line(implB), At: 1, State: workflow.TaskRunning, PullState: workflow.PullRequestOpen, PullHead: "b1"},
			},
			Runs: []workflow.Run{
				{Task: "a", Place: 2, Role: workflow.Merger, Claim: merger, Entry: 1, Given: true},
				{Task: "b", Place: 1, Role: workflow.Implementer, Claim: implB, Entry: 1, Given: true},
			},
		}
	}
	pass := workflow.NewReport(200, workflow.Report{
		Key: "impl-b-pass", Claim: implB, Role: workflow.Implementer, Task: "b", Generation: 3, Serving: 3,
		Entry: 1, Commit: "b1", Record: "rec-impl-b", Version: 1, Session: "s-impl-b", Body: caseImplBody,
	})
	mergerStarts := func(effects []workflow.Effect) int {
		n := 0
		for _, f := range effects {
			if f.Kind == workflow.EffectOweTask && f.Owe.Task == "b" && f.Owe.Role == workflow.Merger {
				n++
			}
		}
		return n
	}
	var cases []stepCase
	for _, known := range []bool{false, true} {
		s := start()
		if known {
			s.RunningAgentsKnown = true
			s.RunningAgents = []workflow.AgentOccupant{
				{Task: "a", Place: 2, ClaimAgent: implA}, {Task: "b", Place: 1, ClaimAgent: implB},
			}
		}
		cases = append(cases, stepCase{
			name: fmt.Sprintf("several_merges_share_one_agent_snapshot_%t", known), start: s,
			events: []workflow.Event{pass, workflow.NewAgentAvailable(300, 3), workflow.NewAgentAvailable(301, 3)},
			between: func(s *workflow.State) {
				s.Tasks = slices.Clone(s.Tasks)
				s.Tasks[0].State = workflow.TaskDone
				s.RunningAgents = slices.DeleteFunc(slices.Clone(s.RunningAgents), func(o workflow.AgentOccupant) bool { return o.Task == "a" })
			},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if b := states[0].Tasks[1]; b.At != 2 || b.Wait != workflow.WaitAgent || mergerStarts(effects[0]) != 0 {
					t.Fatalf("b must wait at its merge without starting while a holds the agent: task %+v, effects %+v", b, effects[0])
				}
				if b := states[1].Tasks[1]; b.Wait != "" || mergerStarts(effects[1]) != 1 || mergerStarts(effects[2]) != 0 {
					t.Fatalf("releasing the agent must start b exactly once: task %+v, effects %+v", b, effects[1:])
				}
			},
		})
	}
	for _, last := range []bool{false, true} {
		s := start()
		s.PullRequest.State = workflow.PullRequestMerged
		b := &s.Tasks[1]
		b.PullState, b.PullRepo, b.PullNumber = workflow.PullRequestMerged, "o/r", 12
		s.Runs = append(s.Runs, workflow.Run{Task: "b", Place: 2, Role: workflow.Merger, Claim: merger, Entry: 2, Given: true})
		want := workflow.TaskDone
		if last {
			s.Tasks[0].State = workflow.TaskDone
			want = workflow.TaskVerifying
		}
		cases = append(cases, stepCase{
			name: fmt.Sprintf("several_merges_take_last_%t", last), start: s, events: []workflow.Event{pass, pass},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if b := states[0].Tasks[1]; b.At != 2 || b.Wait != "" || b.State != want ||
					!slices.Equal(states[0].MergerOwed, []workflow.MergerDebt{{Task: "b", Entry: 2}}) ||
					!slices.ContainsFunc(effects[0], func(f workflow.Effect) bool {
						return f.Kind == workflow.EffectTakeMerge && f.Step.Task == "b" && f.Merge.Number == 12
					}) {
					t.Fatalf("take must leave b %s at its merge, owing entry 2: task %+v, debts %+v, effects %+v",
						want, b, states[0].MergerOwed, effects[0])
				}
				// This invokes core Step directly, not the runner's replay cache.
				if !reflect.DeepEqual(states[0].Tasks, states[1].Tasks) ||
					!slices.Equal(states[0].MergerOwed, states[1].MergerOwed) ||
					len(effects[1]) != 1 || effects[1][0].Kind != workflow.EffectRefuse ||
					effects[1][0].Refuse.Code != "HANDOFF_NOT_CURRENT_PHASE" {
					t.Fatalf("an old implementer report must be refused without another take: effects %+v", effects[1])
				}
			},
		})
	}
	for _, tc := range []struct {
		name           string
		occupied, owed bool
	}{
		{"no_occupant", false, false},
		{"occupant", true, false},
		{"old_owe", false, true},
	} {
		s := start()
		s.Tasks = s.Tasks[1:]
		s.Tasks[0].At = 2
		s.Tasks[0].PullState, s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = workflow.PullRequestMerged, "o/r", 12
		s.PullRequest.State = workflow.PullRequestMerged
		s.Runs = nil
		s.RunningAgentsKnown = true
		if tc.occupied {
			s.RunningAgents = []workflow.AgentOccupant{{Task: "b", Place: 2, Agent: merger, ClaimAgent: merger}}
		}
		want := []workflow.EffectKind{workflow.EffectTakeMerge}
		if tc.owed {
			s.Owed = []workflow.Owed{{Task: "b", Place: 2, Role: workflow.Merger, Claim: merger, Entry: 1, Effect: 2}}
			want = []workflow.EffectKind{workflow.EffectMoot, workflow.EffectTakeMerge}
		}
		event := workflow.NewAwaitAgent(200, workflow.Owe{
			Task: "b", Place: 2, Phase: workflow.Merging, Role: workflow.Merger, Claim: merger,
		})
		cases = append(cases, stepCase{
			name: "several_merges_handed_take_" + tc.name, start: s, events: []workflow.Event{event},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if states[0].Tasks[0].State != workflow.TaskVerifying || len(states[0].RunningAgents) != 0 ||
					len(states[0].Owed) != 0 || !slices.Equal(kinds(effects[0]), want) {
					t.Fatalf("handed merge must take, remove any occupant, and withdraw any old owe: state %+v effects %+v", states[0], effects[0])
				}
			},
		})
	}
	for _, released := range []bool{false, true} {
		s := start()
		s.RunningAgentsKnown, s.Attests = true, true
		s.Tasks[1].State, s.Tasks[1].PassedHead = workflow.TaskDone, "b1"
		s.Tasks = append(s.Tasks, workflow.Task{
			ID: "tester", At: 1, State: workflow.TaskDone, Needs: []string{"b"}, AttestationTargets: []string{"b"},
			Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: merger, Attests: true}},
		})
		request := workflow.NewAwaitAgent(200, workflow.Owe{
			Task: "tester", Place: 1, Role: workflow.Tester, Phase: workflow.Testing, Claim: merger,
			AuxiliaryRead: &workflow.AuxiliaryRead{Head: "tester-head", Inputs: []workflow.Input{{Key: "b", Head: "b1"}}},
		})
		cases = append(cases, stepCase{
			name: fmt.Sprintf("several_merges_auxiliary_releases_%t", released), start: s,
			events: []workflow.Event{request, workflow.NewAgentAvailable(300, 3)},
			between: func(s *workflow.State) {
				if released {
					s.Tasks = slices.Clone(s.Tasks)
					s.Tasks[0].State = workflow.TaskDone
				}
			},
			check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
				if len(states[0].AgentWaiters) != 1 || states[0].AgentWaiters[0].Start.AuxiliaryRead == nil ||
					!slices.Equal(kinds(effects[0]), []workflow.EffectKind{workflow.EffectAwaitAgent, workflow.EffectOpen}) {
					t.Fatalf("extra attestation must wait behind the already-running merger: effects %+v", effects[0])
				}
				issued := slices.ContainsFunc(effects[1], func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectOweTask && f.Owe.Task == "tester" && f.Owe.AuxiliaryRead != nil
				})
				if issued != released || (len(states[1].AgentWaiters) == 0) != released {
					t.Fatalf("extra attestation wake: must start only when the merger releases, released=%t effects=%+v", released, effects[1])
				}
			},
		})
	}
	s := start()
	s.Tasks[0].State = workflow.TaskDone
	s.Tasks[1].At, s.Tasks[1].State = 2, workflow.TaskVerifying
	s.Runs[1] = workflow.Run{Task: "b", Place: 2, Role: workflow.Merger, Claim: merger, Entry: 2, Given: true}
	s.MergerOwed = []workflow.MergerDebt{{Task: "a", Entry: 1}, {Task: "b", Entry: 2}}
	a := workflow.Report{Key: "merge-a", Task: "a", Role: workflow.Merger, Claim: merger, Commit: "m1", Generation: 3, Serving: 3, Entry: 1}
	b := a
	b.Key, b.Task, b.Commit, b.Entry = "merge-b", "b", "m2", 2
	retry := a
	retry.Key, retry.Serving = "merge-a-repeat", 0
	return append(cases, stepCase{
		name: "several_merges_each_completion_clears_one_debt", start: s,
		events: []workflow.Event{workflow.NewReport(210, a), workflow.NewReport(220, retry), workflow.NewReport(230, b)},
		check: func(t *testing.T, states []workflow.State, effects [][]workflow.Effect) {
			debtB := []workflow.MergerDebt{{Task: "b", Entry: 2}}
			receipts := []workflow.MergerReceipt{
				{Claim: merger, Commit: "m1", Generation: 3, Entry: 1, Task: "a"},
				{Claim: merger, Commit: "m2", Generation: 3, Entry: 2, Task: "b"},
			}
			if !slices.Equal(states[0].MergerOwed, debtB) || !slices.Equal(states[0].Receipts, receipts[:1]) ||
				!slices.Equal(states[1].MergerOwed, debtB) {
				t.Fatalf("a's completion must keep b's debt and record a's receipt: states %+v", states[:2])
			}
			if len(effects[1]) != 1 || effects[1][0].Kind != workflow.EffectRefuse || effects[1][0].Refuse.Code != "HANDOFF_ALREADY_RECORDED" {
				t.Fatalf("a's retry must be recognized from its receipt while b verifies: effects %+v", effects[1])
			}
			if len(states[2].MergerOwed) != 0 || !slices.Equal(states[2].Receipts, receipts) {
				t.Fatalf("b's completion must clear its debt and keep both receipts: debts %+v, receipts %+v",
					states[2].MergerOwed, states[2].Receipts)
			}
		},
	})
}

// A start with duplicate IDs and an implementing merge place lies outside the loader's contract.
// Its mismatch is not part of the copy's agreement claim; a distinct-ID control checks agreement.
func TestSettleDuplicateIDOutsideLeanAgreement(t *testing.T) {
	requireLean(t)

	start := workflow.State{
		Issue: "LEG-7", Owner: "LEG-7/architect", Attests: true,
		Tasks: []workflow.Task{
			{
				ID: "duplicate", At: 1, State: workflow.TaskDone,
				Line:      []workflow.LineStep{{Phase: workflow.Merging, Role: workflow.Merger, Claim: "merge", Implements: true}},
				PullState: workflow.PullRequestMerged, PullRepo: "o/r", PullNumber: 7,
			},
			{
				ID: "duplicate", At: 1, State: workflow.TaskPassed, PassedHead: "dup-head",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "dup-impl", Implements: true}},
			},
			{
				ID: "later", At: 1, State: workflow.TaskPassed, PassedHead: "later-head",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "later-impl", Implements: true}},
			},
		},
	}
	events := []workflow.Event{workflow.NewSettle(100)}

	// With distinct IDs, neither unreadable passed task targets the merged task.
	// Both return, which checks that the fixture reaches the return branch.
	t.Run("distinct_ids_control", func(t *testing.T) {
		control := start
		control.Tasks = append([]workflow.Task(nil), start.Tasks...)
		control.Tasks[0].ID = "on-main"
		control.Tasks[0].Line = slices.Clone(control.Tasks[0].Line)
		control.Tasks[0].Line[0].Implements = false
		got, effects := workflow.Step(control, events[0])
		for _, i := range []int{1, 2} {
			if task := got.Tasks[i]; task.State != workflow.TaskRunning || task.Wait != "" || task.Pass != 1 {
				t.Fatalf("control task %d = %+v; want returned and running on pass 1", i, task)
			}
		}
		if len(effects) != 4 || effects[0].Kind != workflow.EffectOweTask || effects[0].Owe.Task != "duplicate" ||
			effects[1].Kind != workflow.EffectOpen || effects[2].Kind != workflow.EffectOweTask ||
			effects[2].Owe.Task != "later" || effects[3].Kind != workflow.EffectOpen {
			t.Fatalf("control effects = %+v; want both returned starts and their obligations", effects)
		}
		if d, err := compareWithLean(leancopy.Copy, goWorkflow, control, events, nil); err != nil {
			t.Fatal(err)
		} else if d != nil {
			t.Fatalf("distinct-ID control: %v", d)
		}
	})

	t.Run("duplicate_id_out_of_contract", func(t *testing.T) {
		// Rows.Contract excludes both the duplicate ID and an implementing merge place.
		got, effects := workflow.Step(start, events[0])
		if task := got.Tasks[0]; task.State != workflow.TaskVerifying || task.At != 1 || task.Pass != 1 {
			t.Fatalf("first duplicate = %+v; want its merged pull request taken and verifying on pass 1", task)
		}
		if task := got.Tasks[1]; task.State != workflow.TaskPassed || task.Wait != "" || task.Pass != 0 {
			t.Fatalf("second duplicate = %+v; want it still passed", task)
		}
		if task := got.Tasks[2]; task.State != workflow.TaskPassed || task.Wait != workflow.WaitVerifying || task.Pass != 0 {
			t.Fatalf("later task = %+v; want it held at its pass for verifying", task)
		}
		if len(effects) != 1 || effects[0].Kind != workflow.EffectTakeMerge || effects[0].Step.Task != "duplicate" ||
			effects[0].Merge != (workflow.PullRequestKey{Repo: "o/r", Number: 7}) {
			t.Fatalf("effects = %+v; want only the first duplicate's take-merge", effects)
		}
		d, err := compareWithLean(leancopy.Copy, goWorkflow, start, events, nil)
		if err != nil {
			t.Fatal(err)
		}
		if d == nil || d.event != 0 || d.kind != workflow.EventSettle || d.field != "State.Tasks[2].State" ||
			d.goValue != fmt.Sprintf("%#v", reflect.ValueOf(workflow.TaskPassed)) ||
			d.leanValue != fmt.Sprintf("%#v", reflect.ValueOf(workflow.TaskRunning)) {
			t.Fatalf("out-of-contract settle disagreement = %v; want event 0, State.Tasks[2].State passed in Go and running in Lean", d)
		}
	})
}

func TestStepAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, c := range append(stepCases(), severalMergesCases()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			states, effects := c.answers()
			c.check(t, states, effects)
			for _, r := range c.runs() {
				d, err := compareWithLean(leancopy.Copy, goWorkflow, r.start, r.events, nil)
				if err != nil {
					t.Fatal(err)
				}
				if d != nil {
					t.Fatalf("%s: %v", r.name, d)
				}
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
		seen, hits := map[string]bool{}, map[string]int{}
		witness := reached(seen, hits)
		seeds, events := 0, 0
		agreed := func(before workflow.State, e workflow.Event, after workflow.State, effects []workflow.Effect) {
			events++
			witness(before, e, after, effects)
		}
		began := time.Now()
		stop := func() bool {
			return plan.duration > 0 && time.Since(began) >= plan.duration || plan.duration == 0 && seeds == plan.count
		}
		compareSeed := func(seed uint64) {
			core := goWorkflow
			if plan.plant && seeds == 0 {
				core = plantedCore()
			}
			for _, run := range seedRuns(seed) {
				d, err := compareWithLean(leancopy.Copy, core, run.start, run.events, agreed)
				if err == nil && d == nil {
					continue
				}
				if d != nil {
					t.Errorf("seed %d (%s): %v", seed, run.family, d)
				} else {
					t.Errorf("seed %d (%s): %v", seed, run.family, err)
				}
				if err := recordFailure(failures, seed); err != nil {
					t.Errorf("LEANCOPY_FAILURES: %v", err)
				}
			}
		}
		for seed := plan.base; !stop(); {
			// seedsPerBatch seeds share one hand-off to the Lean thread (leanlink.Batch).
			leanlink.Batch("seed comparisons", func() {
				for i := 0; i < seedsPerBatch && !stop(); i++ {
					compareSeed(seed)
					seed++
					seeds++
				}
			})
		}
		t.Logf("compared %d seeds from %d: %d events agreed, in %s", seeds, plan.base, events, time.Since(began))
		// The line entry-test.sh reads the run's seed range from (cores.bzl's run targets and its
		// fixed-seed test).
		t.Logf("leancopy seeds: first=%d count=%d", plan.base, seeds)
		for _, code := range slices.Sorted(maps.Keys(hits)) {
			t.Logf("refusal %s reached %d times", code, hits[code])
		}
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

// TestS4SeedsAgreeWithLean compares Go and the copy on each seed's recorded step (s4Seeds, s4_seeds_test.go). That Go
// still gives each record's answer is TestS4SeedsKeepTheirRecordedAnswer's, which that file runs in every build, this
// one included.
func TestS4SeedsAgreeWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, seed := range s4Seeds {
		recorded := readS4Seed(t, seed)
		d, err := compareWithLean(leancopy.Copy, goWorkflow, recorded.Before, []workflow.Event{recorded.Event}, nil)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if d != nil {
			t.Errorf("seed %d's recorded step: Go and the copy disagree: %+v", seed, *d)
		}
	}
}

// fuzzSeeds are the fuzz target's corpus, which testdata/fuzz/FuzzStepAgreesWithLean holds too, beside
// any seed-<n> file a finding of the run targets added (cores.bzl): the first seed from stepSeedBase of
// each of genShapes, in its order, so the fuzzer starts from every shape and spends its time on new
// inputs, the fixed seeds being TestStepAgreesWithLean's.
var fuzzSeeds = []uint64{6547, 6537, 6535, 6533, 6532, 6555, 6540, 6539}

func FuzzStepAgreesWithLean(f *testing.F) {
	requireLean(f)
	var shapes []string
	for _, seed := range fuzzSeeds {
		shapes = append(shapes, seedShape(seed))
		f.Add(seed)
	}
	if !slices.Equal(shapes, genShapes) {
		f.Fatalf("the fuzz corpus starts the shapes %q, want one seed of each of %q in that order", shapes, genShapes)
	}
	plant := os.Getenv("LEANCOMPARE_PLANT") == "1"
	var planted atomic.Bool
	f.Fuzz(func(t *testing.T, seed uint64) {
		core := goWorkflow
		if plant && planted.CompareAndSwap(false, true) {
			core = plantedCore()
		}
		for _, run := range seedRuns(seed) {
			d, err := compareWithLean(leancopy.Copy, core, run.start, run.events, nil)
			if err != nil {
				t.Fatalf("seed %d (%s): %v", seed, run.family, err)
			}
			if d != nil {
				t.Fatalf("seed %d (%s): %v", seed, run.family, d)
			}
		}
	})
}

func TestStepAgreesWithLean_StepOrder(t *testing.T) {
	t.Parallel()
	requireLean(t)
	const coder, auditor = "coder", "auditor"
	ordered := func(at int64) workflow.State {
		s := caseAt(1, true)
		s.Tasks[0].At = at
		s.Tasks[0].Line = []workflow.LineStep{
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: genClaim(workflow.Implementer), Implements: true},
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Attests: true},
			{Phase: workflow.StepPhase, Role: coder, Claim: genClaim(coder), Type: workflow.TypeImplementation, Implements: true},
			{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester), Attests: true},
			{Phase: workflow.StepPhase, Role: auditor, Claim: genClaim(auditor)},
			{Phase: workflow.Retro, Role: coder, Claim: genClaim(coder)},
		}
		s.Runs = nil
		for p := int64(1); p <= at; p++ {
			entry := int64(1)
			if p == 4 || p == 6 {
				entry = 2
			}
			s.Runs = append(s.Runs, caseRun("a", p, s.Tasks[0].Line[p-1].Role, entry))
		}
		return s
	}
	tester := caseReport("step-order-test", workflow.Tester, 2, workflow.VerdictFail, "tests fail", caseFailBody)
	ordinary := caseReport("step-order-audit", auditor, 1, workflow.VerdictFail, "audit fails", "")
	explicit := tester
	explicit.ReturnTo = 4
	valid := tester
	valid.ReturnTo = 3
	custom := caseReport("step-order-code", coder, 1, workflow.VerdictPass, "implemented", "")
	builtIn := caseReport("step-order-built-in", workflow.Implementer, 1, "", "implemented", caseImplBody)
	builtIn.GitHubUnread = true
	retro := caseReport("step-order-retro", coder, 2, "", "retro complete", "")
	retro.Rating = 4

	noCustomPull := ordered(3)
	noCustomPull.PullRequest = workflow.PullRequest{}
	closedCustomPull, otherHeadCustomPull := ordered(3), ordered(3)
	closedCustomPull.PullRequest = workflow.PullRequest{State: workflow.PullRequestClosed, Repo: "o/r", Number: 7}
	otherHeadCustomPull.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, Head: "old", Repo: "o/r", Number: 7}
	customNonImplementation := ordered(3)
	customNonImplementation.Tasks[0].Line[2].Implements = false
	customNonImplementation.PullRequest = closedCustomPull.PullRequest
	customAsOrdinary := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
		s.Tasks = slices.Clone(s.Tasks)
		line := s.Tasks[0].Line
		s.Tasks[0].Line = slices.Clone(line)
		s.Tasks[0].Line[2].Implements = false
		next, effects := workflow.Step(s, e)
		next.Tasks[0].Line = line
		return next, effects
	}
	stale := ordered(1)
	stale.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: "another-head", Repo: "o/r", Number: 7}
	stale.Linked = []workflow.PullRequest{{State: workflow.PullRequestOpen, Head: "h2", Repo: "o/r", Number: 9}}
	staleCustom := ordered(3)
	staleCustom.PullRequest, staleCustom.Linked = stale.PullRequest, stale.Linked
	customUnread := custom
	customUnread.GitHubUnread = true
	useDefault := func(target int64) goCore {
		return func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			e.Report.ReturnTo = target
			return workflow.Step(s, e)
		}
	}
	placeZero := ordered(2)
	placeZero.Tasks[0].At, placeZero.Runs[1].Phase = 0, workflow.Admitted
	zeroReport := caseReport("zero-return", workflow.Tester, 1, workflow.VerdictFail, "test failed", "")
	zeroReport.ReturnTo = 1
	zeroSelf := zeroReport
	zeroSelf.ReturnTo = 2
	heldPass := ordinary
	heldPass.Key, heldPass.Verdict = "retro-held", workflow.VerdictPass
	hold := func(explicitRole string, withoutImpl bool) workflow.State {
		s := ordered(5)
		if explicitRole != "" {
			s.Tasks[0].Line[5].Role = explicitRole
		} else {
			s.Tasks[0].Line[5] = workflow.LineStep{Phase: workflow.Merging, Role: workflow.Merger}
		}
		if withoutImpl {
			s.Tasks[0].Line[0].Implements, s.Tasks[0].Line[2].Implements = false, false
		}
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "In progress"}}
		return s
	}
	heldAsImplementer := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
		next, effects := workflow.Step(s, e)
		for i := range effects {
			if effects[i].Kind == workflow.EffectNotice && effects[i].Notice.Kind == workflow.NoticeRetroHeld {
				effects[i].Notice.Role = workflow.Implementer
			}
		}
		return next, effects
	}
	for _, tc := range []struct {
		name    string
		start   workflow.State
		report  workflow.Report
		at      int64
		refusal string
		role    string
		plant   goCore
	}{
		{"attesting defaults to last", ordered(4), tester, 3, "", "", useDefault(1)},
		{"ordinary defaults to first", ordered(5), ordinary, 1, "", "", useDefault(3)},
		{"explicit target before the recorded place", ordered(5), valid, 5, "", "", nil},
		{"explicit target equal to the recorded place", ordered(5), explicit, 5, "RETURN_REFUSED", "", func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			// A late report that passes rule 13 does not use the target again.
			if 0 < e.Report.ReturnTo && e.Report.ReturnTo < s.Tasks[0].At {
				e.Report.ReturnTo = 0
			}
			return workflow.Step(s, e)
		}},
		{"place zero accepts a target before the run", placeZero, zeroReport, 0, "", "", nil},
		{"place zero rejects a target at the run", placeZero, zeroSelf, 0, "RETURN_REFUSED", "", nil},
		{"custom implementation waits without an own pull request", noCustomPull, custom, 3, "", "", nil},
		{"comparison catches treating a held custom implementation as an ordinary step", noCustomPull, custom, 3, "", "", customAsOrdinary},
		{"custom implementation refuses its closed pull request", closedCustomPull, custom, 3, "HANDOFF_NO_PULL_REQUEST", "", nil},
		{"custom implementation refuses its merged pull request at another head", otherHeadCustomPull, custom, 3, "HANDOFF_NO_PULL_REQUEST", "", nil},
		{"custom non-implementation passes despite a closed pull request", customNonImplementation, custom, 4, "", "", nil},
		{"custom implementation takes a matching own head", ordered(3), custom, 4, "", "", nil},
		{"confirmed live read still holds at another stored head", staleCustom, custom, 3, "", "", func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			own := s.PullRequest
			s.PullRequest.Head = e.Report.Commit
			next, effects := workflow.Step(s, e)
			next.PullRequest = own
			return next, effects
		}},
		{"unread live head adds only conditional carry instructions", staleCustom, customUnread, 3, "", "", func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			e.Report.GitHubUnread = false
			return workflow.Step(s, e)
		}},
		{"built-in implementation takes the matching own head", ordered(1), builtIn, 2, "", "", nil},
		{"built-in implementation waits for its own head despite a matching linked head", stale, builtIn, 1, "", "", func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			own := s.PullRequest
			s.PullRequest = s.Linked[0]
			next, effects := workflow.Step(s, e)
			next.PullRequest = own
			return next, effects
		}},
		{"retro uses the loaded implementation role", ordered(6), retro, 6, "", coder, func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			next, effects := workflow.Step(s, e)
			for i := range effects {
				if effects[i].Kind == workflow.EffectRateRetro {
					effects[i].Step.Role = workflow.Implementer
				}
			}
			return next, effects
		}},
		{"held retro uses the explicit role", hold("finisher", false), heldPass, 6, "", "finisher", heldAsImplementer},
		{"held retro beside merge uses the last implementation role", hold("", false), heldPass, 6, "", coder, heldAsImplementer},
		{"held retro without an implementation uses the built-in role", hold("", true), heldPass, 6, "", workflow.Implementer, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []workflow.Event{workflow.NewReport(200, tc.report)}
			if tc.plant != nil {
				d, err := compareWithLean(leancopy.Copy, tc.plant, tc.start, events, nil)
				if err != nil || d == nil || d.event != 0 {
					t.Fatalf("comparison must catch the plant on its first event: %v, %v", d, err)
				}
				t.Logf("comparison caught the plant: %v", d)
			}
			d, err := compareWithLean(leancopy.Copy, goWorkflow, tc.start, events,
				func(_ workflow.State, _ workflow.Event, after workflow.State, effects []workflow.Effect) {
					var refusal, retroRole string
					for _, f := range effects {
						if f.Kind == workflow.EffectRefuse {
							refusal = f.Refuse.Code
						}
						if f.Kind == workflow.EffectRateRetro {
							retroRole = f.Step.Role
						}
						if f.Kind == workflow.EffectNotice && f.Notice.Kind == workflow.NoticeRetroHeld {
							retroRole = f.Notice.Role
						}
					}
					if tc.start.Tasks[0].At == 3 && tc.report.Role == coder && tc.start.PullRequest.Head == "another-head" {
						if len(effects) != 1 || effects[0].Notice.Kind != workflow.NoticePullRequestMissing {
							t.Fatalf("a mismatch must send one pull request notice: %+v", effects)
						}
						why := effects[0].Notice.Why
						if !strings.Contains(why, "If the live head is h2, do not push again.") ||
							strings.Contains(why, "carry the pull request to the pushed commit") != tc.report.GitHubUnread {
							t.Fatalf("wrong recovery instructions for unread=%t: %s", tc.report.GitHubUnread, why)
						}
					}
					if retroRole != tc.role {
						t.Fatalf("retro role %q; want %q", retroRole, tc.role)
					}
					if after.Tasks[0].At != tc.at || refusal != tc.refusal {
						t.Fatalf("task at %d with refusal %q; want %d with %q", after.Tasks[0].At, refusal, tc.at, tc.refusal)
					}
				})
			if err != nil || d != nil {
				t.Fatalf("Go and Lean differ: %v, %v", d, err)
			}
		})
	}
	t.Run("matching own pull request resumes the held coder row", func(t *testing.T) {
		s := ordered(3)
		s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: "old", Repo: "o/r", Number: 7}
		s.Rows = []workflow.Row{{Task: "a", Place: 3, Role: coder, Claim: genClaim(coder), Commit: "h2", Verdict: workflow.VerdictPass}}
		matching := s.PullRequest
		matching.Head = "h2"
		events := []workflow.Event{workflow.NewPullRequest(200, workflow.PullRequestEvent{Task: "a", PullRequest: matching})}
		d, err := compareWithLean(leancopy.Copy, goWorkflow, s, events,
			func(_ workflow.State, _ workflow.Event, next workflow.State, effects []workflow.Effect) {
				if next.Tasks[0].At != 4 || !slices.ContainsFunc(effects, func(f workflow.Effect) bool {
					return f.Kind == workflow.EffectEndStep && f.Step.Place == 3 && f.Step.Role == coder
				}) {
					t.Fatalf("matching own pull request did not end coder's held step: %+v %+v", next.Tasks[0], effects)
				}
			})
		if err != nil || d != nil {
			t.Fatalf("Go and Lean differ: %v, %v", d, err)
		}
	})
	t.Run("repeated implementing phase names its two nearest places", func(t *testing.T) {
		s := ordered(5)
		impl := s.Tasks[0].Line[0]
		s.Tasks[0].Line = []workflow.LineStep{impl, impl, impl,
			{Phase: workflow.Testing, Role: workflow.Tester},
			{Phase: workflow.Accepting, Role: workflow.Architect, Owner: true}}
		event := workflow.NewBackward(200, workflow.Backward{Task: "a", Role: workflow.Architect,
			To: workflow.Implementing, Generation: s.Generation, By: genOwner})
		d, err := compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{event},
			func(_ workflow.State, _ workflow.Event, next workflow.State, effects []workflow.Effect) {
				wantKinds(t, "ambiguous backward move", effects, workflow.EffectRefuse)
				if next.Tasks[0].At != 5 || effects[0].Refuse.Code != "BACKWARD_REFUSED" ||
					!strings.Contains(effects[0].Refuse.Words, "runs as implementing; the two nearest are 2 (implementer) and 3 (implementer)") ||
					!strings.Contains(effects[0].Refuse.Words, "request_backward_move and return_to") {
					t.Fatalf("ambiguous backward move: task at %d, refusal %+v", next.Tasks[0].At, effects[0].Refuse)
				}
			})
		if err != nil || d != nil {
			t.Fatalf("Go and Lean differ: %v, %v", d, err)
		}
		phaseOnly := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			next, effects := workflow.Step(s, e)
			for i := range effects {
				if effects[i].Kind == workflow.EffectRefuse && e.Backward.To != workflow.StepPhase {
					effects[i].Refuse.Words = "a backward move reaches an earlier step of the task, at an earlier phase or at step, and no backward row of accepting serves implementing; the architect's move of LEG-7 changed nothing"
				}
			}
			return next, effects
		}
		d, err = compareWithLean(leancopy.Copy, phaseOnly, s, []workflow.Event{event}, nil)
		if err != nil || d == nil || d.event != 0 {
			t.Fatalf("comparison must catch the old phase-only wording: %v, %v", d, err)
		}
		t.Logf("comparison caught the plant: %v", d)
		oldArgument := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			next, effects := workflow.Step(s, e)
			effects[0].Refuse.Words = strings.Replace(effects[0].Refuse.Words, " and return_to,", " and returnTo,", 1)
			return next, effects
		}
		d, err = compareWithLean(leancopy.Copy, oldArgument, s, []workflow.Event{event}, nil)
		if err != nil || d == nil || d.event != 0 {
			t.Fatalf("comparison must catch the internal argument in public wording: %v, %v", d, err)
		}
		t.Logf("comparison caught the plant: %v", d)
	})
	t.Run("child wait names the step after the latest typed implementation", func(t *testing.T) {
		s := ordered(5)
		s.Tasks[0].State = workflow.TaskAwaitingChildren
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "In progress"}}
		// An architect's named-task route requires acceptance; the unnamed route reaches the child's wait.
		event := workflow.NewBackward(200, workflow.Backward{Role: workflow.Architect,
			To: workflow.Implementing, Generation: s.Generation, By: genOwner})
		d, err := compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{event},
			func(_ workflow.State, _ workflow.Event, next workflow.State, effects []workflow.Effect) {
				wantKinds(t, "child wait", effects, workflow.EffectRefuse)
				if next.Tasks[0].At != 5 || effects[0].Refuse.Code != "WAITING_ON_CHILDREN" ||
					!strings.Contains(effects[0].Refuse.Words, "goes back to testing by itself") {
					t.Fatalf("the child wait did not name the test after the coder: %+v", effects)
				}
			})
		if err != nil || d != nil {
			t.Fatalf("Go and Lean differ: %v, %v", d, err)
		}
		firstPhase := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			s.Tasks = slices.Clone(s.Tasks)
			line := s.Tasks[0].Line
			s.Tasks[0].Line = slices.Clone(line)
			s.Tasks[0].Line[2].Implements = false
			s.Tasks[0].Line[1] = workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer}
			next, effects := workflow.Step(s, e)
			next.Tasks[0].Line = line
			return next, effects
		}
		d, err = compareWithLean(leancopy.Copy, firstPhase, s, []workflow.Event{event}, nil)
		if err != nil || d == nil || d.event != 0 {
			t.Fatalf("comparison must catch the first-phase return: %v, %v", d, err)
		}
		t.Logf("comparison caught the plant: %v", d)
	})
	t.Run("child wait names the step after the latest typed implementation", func(t *testing.T) {
		s := ordered(5)
		s.Tasks[0].State = workflow.TaskAwaitingChildren
		s.Tasks[0].Line[1] = workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer}
		s.OpenChildren = []workflow.OpenChild{{Key: "LEG-8", Status: "In progress"}}
		event := workflow.NewBackward(200, workflow.Backward{Task: "a", Role: auditor,
			To: workflow.Implementing, Generation: s.Generation, By: genClaim(auditor)})
		d, err := compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{event},
			func(_ workflow.State, _ workflow.Event, next workflow.State, effects []workflow.Effect) {
				wantKinds(t, "child wait", effects, workflow.EffectRefuse)
				if next.Tasks[0].At != 5 || !strings.Contains(effects[0].Refuse.Words, "goes back to testing by itself") {
					t.Fatalf("the child wait did not name the test after the coder: %+v", effects)
				}
			})
		if err != nil || d != nil {
			t.Fatalf("Go and Lean differ: %v, %v", d, err)
		}
		firstPhase := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
			s.Tasks = slices.Clone(s.Tasks)
			line := s.Tasks[0].Line
			s.Tasks[0].Line = slices.Clone(line)
			s.Tasks[0].Line[2].Implements = false
			next, effects := workflow.Step(s, e)
			next.Tasks[0].Line = line
			return next, effects
		}
		d, err = compareWithLean(leancopy.Copy, firstPhase, s, []workflow.Event{event}, nil)
		if err != nil || d == nil || d.event != 0 {
			t.Fatalf("comparison must catch the first-phase return: %v, %v", d, err)
		}
		t.Logf("comparison caught the plant: %v", d)
		s.Tasks[0].Line[2].Implements = false
		d, err = compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{event},
			func(_ workflow.State, _ workflow.Event, _ workflow.State, effects []workflow.Effect) {
				wantKinds(t, "single implementation child wait", effects, workflow.EffectRefuse)
				if !strings.Contains(effects[0].Refuse.Words, "goes back to reviewing by itself") {
					t.Fatalf("the single implementation did not return to the next step: %+v", effects)
				}
			})
		if err != nil || d != nil {
			t.Fatalf("Go and Lean differ on the single implementation: %v, %v", d, err)
		}
	})
}

func TestCustomImplementationPullGateAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, implements := range []bool{true, false} {
		s := caseAt(2, false)
		const role = "coder"
		s.Tasks[0].Line[1] = workflow.LineStep{
			Phase: workflow.StepPhase, Role: role, Claim: genClaim(role), Implements: implements,
		}
		s.Runs[1] = caseRun("a", 2, role, 1)
		s.Rows = append(s.Rows, workflow.Row{Task: "a", Place: 2, Role: role, Claim: genClaim(role),
			Commit: "h2", Verdict: workflow.VerdictPass, Record: "rec-coder", Completed: 150})
		s.PullRequest = workflow.PullRequest{Repo: "o/r", Number: 7, Head: "h1", State: workflow.PullRequestOpen}
		pr := s.PullRequest
		pr.Head = "h2"
		e := workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", PullRequest: pr})
		want := int64(2)
		if implements {
			want = 3
		}
		d, err := compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{e},
			func(_ workflow.State, _ workflow.Event, next workflow.State, _ []workflow.Effect) {
				if next.Tasks[0].At != want {
					t.Errorf("implements=%t: event left task at %d, want %d", implements, next.Tasks[0].At, want)
				}
			})
		if d != nil || err != nil {
			t.Errorf("implements=%t: gate mismatch: %v, %v", implements, d, err)
		}
	}
}

func TestS5MergeTakeAgreesWithLean(t *testing.T) {
	t.Parallel()
	requireLean(t)
	key := workflow.PullRequestKey{Repo: "o/r", Number: 7}
	merged := workflow.PullRequest{Repo: key.Repo, Number: key.Number, Task: "a", State: workflow.PullRequestMerged, Head: "h2"}
	open := workflow.PullRequest{Repo: key.Repo, Number: 8, Task: "a", State: workflow.PullRequestOpen, Head: "open-head"}
	event := func(cause string, pr workflow.PullRequest) workflow.Event {
		return workflow.NewPullRequest(300, workflow.PullRequestEvent{Task: "a", PullRequest: pr, Cause: cause})
	}
	atMerge := func(place int64) workflow.State {
		s := caseAt(place, false)
		s.PullRequest = merged
		a := &s.Tasks[0]
		a.PullRepo, a.PullNumber, a.PullState, a.PullHead = open.Repo, open.Number, open.State, open.Head
		a.DepartingPull = workflow.MergeEntryPull{Known: true, Key: key, State: merged.State}
		return s
	}
	standing := atMerge(6)
	standing.OpenRuns = []workflow.OpenRun{
		{Task: "a", Place: 6, Role: workflow.Merger, Claim: "older-generation", Entry: 99, Generation: 2},
		{Task: "a", Place: 6, Role: workflow.Merger, Claim: "older-entry", Entry: 4, Generation: 3},
		{Task: "a", Place: 6, Role: workflow.Merger, Claim: "merge-run", Entry: 5, Generation: 3},
	}
	standing.Owed = []workflow.Owed{{Task: "a", Place: 6, Role: workflow.Merger, Claim: "merge-run", Entry: 5, Effect: 1}}
	standing.LastEffect, standing.CloseHeld = 1, true
	standing.Tasks = append(standing.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning,
		Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester}}})
	retroStart := func() workflow.State {
		s := atMerge(5)
		s.PullRequest = open
		s.Runs[4] = caseRun("a", 5, workflow.Implementer, 2)
		return s
	}
	atRetro := retroStart()
	retro := caseReport("s5-retro", workflow.Implementer, 2, "", "review finished", "")
	retro.Rating, retro.Reason = 4, "fit"
	held := atMerge(2)
	held.Implementer = genClaim(workflow.Implementer)
	held.Rows = append(held.Rows, workflow.Row{Task: "a", Place: 2, Role: workflow.Implementer,
		Claim: held.Implementer, Commit: "h2", Record: "implementation", Version: 1, Completed: 150})
	held.Tasks[0].MergeNoticePhase = workflow.Implementing
	heldFinal := atMerge(6)
	heldFinal.CloseHeld = true
	back := workflow.NewBackward(400, workflow.Backward{Task: "a", Role: workflow.Merger,
		To: workflow.Implementing, ReturnTo: 2, By: genClaim(workflow.Merger), Reason: "redo"})
	atTesting := atMerge(3)
	atTesting.Tasks[0].MergeNoticePhase = workflow.Testing
	failure := caseReport("after-early-merge", workflow.Tester, 1, workflow.VerdictFail, "tests fail", caseFailBody)
	done := atMerge(6)
	done.Tasks[0].State, done.Tasks[0].MergeNoticePhase, done.OutOfWorkflow = workflow.TaskDone, workflow.Done, true
	previous := retroStart()
	previous.Tasks[0].TakenMerge = key
	previous.Tasks[0].DepartingPull = workflow.MergeEntryPull{
		Known: true, Key: workflow.PullRequestKey{Repo: open.Repo, Number: open.Number}, State: open.State,
	}
	stacked := atMerge(6)
	stacked.Tasks[0].DepartingPull.MergedIntoIssueBase = true
	handed := atMerge(6)
	handed.Tasks[0].DepartingPull = workflow.MergeEntryPull{}
	final := atMerge(6)
	final.Tasks[0].State, final.Tasks[0].TakenMerge = workflow.TaskDone, key
	witnessOnly := workflow.Task{ID: "b", At: 1, State: workflow.TaskDone, TakenMerge: key,
		Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester}}}
	final.Tasks = append(final.Tasks, witnessOnly)
	noTake := final
	noTake.Tasks = []workflow.Task{witnessOnly}
	finalHeld := final
	finalHeld.CloseHeld = true
	unnamed := atMerge(6)
	unnamed.Tasks[0].ID = ""
	unnamedRecheck := workflow.NewPullRequest(300, workflow.PullRequestEvent{Cause: workflow.CauseMergeRecheck})
	unnamedDone := unnamed
	unnamedDone.Tasks = slices.Clone(unnamed.Tasks)
	unnamedDone.Tasks[0].State, unnamedDone.Tasks[0].TakenMerge = workflow.TaskDone, key
	finalWithUnfinishedUnnamed := final
	finalWithUnfinishedUnnamed.Tasks = append(slices.Clone(final.Tasks), unnamed.Tasks[0])
	finalWithPassed := final
	finalWithPassed.Tasks = slices.Clone(final.Tasks)
	finalWithPassed.Tasks[1].State = workflow.TaskPassed
	finalFromSettle := func(state workflow.TaskState) workflow.State {
		return workflow.State{Issue: final.Issue, Tree: final.Tree, Generation: final.Generation, Owner: final.Owner,
			Attests: true, MovedAt: 100, Tasks: []workflow.Task{
				{ID: "checker", At: 1, State: state, Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "tester"}},
					PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []workflow.Input{{Key: "head:checker", Head: "h1"}}, ReadComparedKnown: true},
				{ID: "merged", At: 2, State: workflow.TaskDone, TakenMerge: workflow.PullRequestKey{Repo: "o/r", Number: 9},
					Line:      []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "implementer", Implements: true}, {Phase: workflow.Merging, Role: workflow.Merger, Claim: "merger"}},
					PullState: workflow.PullRequestMerged, PullRepo: "o/r", PullNumber: 9},
			}}
	}
	finalEvent := workflow.NewPullRequest(300, workflow.PullRequestEvent{Cause: workflow.CauseMergeFinal})
	for _, c := range []struct {
		name   string
		start  workflow.State
		events []workflow.Event
		want   workflow.EffectKind
	}{
		{"only_the_standing_task_takes", standing, []workflow.Event{event(workflow.CauseMerge, merged),
			event(workflow.CauseMergeRecheck, merged)}, workflow.EffectTakeMerge},
		{"the_take_keeps_nonranked_evidence", atRetro, []workflow.Event{workflow.NewReport(300, retro)}, workflow.EffectTakeMerge},
		{"a_prior_take_does_not_authorize_a_second", previous, []workflow.Event{workflow.NewReport(300, retro),
			event(workflow.CauseMergeRecheck, open)}, workflow.EffectOweTask},
		{"a_batch_tells_before_applying_the_gate", held, []workflow.Event{event(workflow.CauseMergeBatch, merged),
			event(workflow.CauseMergeBatchRound, merged)}, workflow.EffectNotice},
		{"a_held_final_merge_keeps_its_witness", heldFinal, []workflow.Event{event(workflow.CauseMerge, merged),
			back}, workflow.EffectTellCloseHolds},
		{"early_merge_prevents_testing_return", atTesting, []workflow.Event{event(workflow.CauseMerge, merged),
			workflow.NewReport(400, failure)}, workflow.EffectNotice},
		{"a_first_merge_at_done_tells_without_moving", done, []workflow.Event{event(workflow.CauseMerge, merged)}, workflow.EffectNotice},
		{"a_merge_into_the_issue_base_is_not_taken", stacked, []workflow.Event{event(workflow.CauseMergeRecheck, merged)}, ""},
		{"a_handed_entry_reads_its_row", handed, []workflow.Event{event(workflow.CauseMergeEntry, merged)}, workflow.EffectTakeMerge},
		{"a_handed_absence_stays_absent", handed, []workflow.Event{event(workflow.CauseMergeEntry, workflow.PullRequest{})}, ""},
		{"issue_final_uses_a_completed_take", final, []workflow.Event{finalEvent}, workflow.EffectEnterVerifying},
		{"a_passed_sibling_holds_issue_final", finalWithPassed, []workflow.Event{finalEvent}, ""},
		{"the_last_attestation_decides_issue_final", finalFromSettle(workflow.TaskPassed), []workflow.Event{workflow.NewSettle(300)}, workflow.EffectEnterVerifying},
		{"a_running_checker_does_not_decide_issue_final", finalFromSettle(workflow.TaskRunning), []workflow.Event{workflow.NewSettle(300)}, ""},
		{"issue_final_does_not_use_a_witness_alone", noTake, []workflow.Event{finalEvent}, ""},
		{"issue_final_waits_for_the_close_hold", finalHeld, []workflow.Event{finalEvent}, workflow.EffectMergeWaiting},
		{"recheck_can_take_the_unnamed_task", unnamed, []workflow.Event{unnamedRecheck}, workflow.EffectTakeMerge},
		{"issue_final_can_stand_over_the_unnamed_task", unnamedDone, []workflow.Event{finalEvent}, workflow.EffectEnterVerifying},
		{"unfinished_unnamed_task_holds_issue_final", finalWithUnfinishedUnnamed, []workflow.Event{finalEvent}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			seen := false
			first := true
			d, err := compareWithLean(leancopy.Copy, goWorkflow, c.start, c.events,
				func(_ workflow.State, _ workflow.Event, _ workflow.State, effects []workflow.Effect) {
					if !first {
						return
					}
					first = false
					if c.want == "" {
						seen = len(effects) == 0
					} else {
						seen = slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == c.want })
					}
				})
			if err != nil || d != nil || !seen {
				t.Fatalf("control did not agree and exercise the intended effect %q: difference=%v error=%v exercised=%t", c.want, d, err, seen)
			}
		})
	}
}

// faultRun is the planted faults' events: a refusal that moves nothing, the implementer's pass that
// moves task a on to testing, the delivery of the tester's task, and the tester's fail that returns
// the work to the implementer, moved back.
func faultRun() (workflow.State, []workflow.Event) {
	oldRun := caseReport("implementer-old-run", workflow.Implementer, 1, "", "implemented", caseReviewBody)
	oldRun.Serving = 2
	return caseAt(2, false), []workflow.Event{
		workflow.NewReport(150, oldRun),
		workflow.NewReport(200, caseReport("implementer", workflow.Implementer, 1, "", "implemented", caseReviewBody)),
		workflow.NewDelivered(250, 2),
		workflow.NewReport(300, caseReport("tester-fail", workflow.Tester, 1, workflow.VerdictFail, "tests fail", caseFailBody)),
	}
}

// receiptFaultRun is the planted receipt fault's events: the merger's completion at verifying, which
// keeps its receipt, then the same completion under another key, still serving its run.
func receiptFaultRun() (workflow.State, []workflow.Event) {
	merger := caseReport("merger", workflow.Merger, 1, "", "merged", "")
	merger.Commit = "m1"
	again := merger
	again.Key = "merger-again"
	return caseVerifying(), []workflow.Event{workflow.NewReport(200, merger), workflow.NewReport(300, again)}
}

// receiptServingIgnored is Step with the acceptance's mutant M4 in recoversByReceipt: a merger's
// report that serves a run is taken for the repeat its receipt holds, so Step answers it as it
// answers that repeat, the HANDOFF_ALREADY_RECORDED refusal of the report with Serving 0.
func receiptServingIgnored(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	if e.Kind == workflow.EventReport && e.Report.Serving != 0 {
		repeat := e
		repeat.Report.Serving = 0
		if next, effects := workflow.Step(s, repeat); len(effects) == 1 && effects[0].Kind == workflow.EffectRefuse &&
			effects[0].Refuse.Code == "HANDOFF_ALREADY_RECORDED" {
			return next, effects
		}
	}
	return workflow.Step(s, e)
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

// allocatorReset is the acceptance's resetAllocator (Cores/Workflow/Faults/RefusalReceipt's second
// step): a taken report leaves the allocator where it found it, so the next effect takes an id this
// step's effects already hold.
func allocatorReset(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	if slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectOweTask }) {
		next.LastEffect = s.LastEffect
	}
	return next, effects
}

// effectIDShifted mints the effects of a taken report from one id further on, the allocator ending
// where Go leaves it.
func effectIDShifted(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	if !slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectOweTask }) {
		return next, effects
	}
	effects = slices.Clone(effects)
	for i := range effects {
		effects[i].ID++
	}
	return next, effects
}

func resentFlagDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectOweEntry {
			effects[i].Owe.Resent = false
		}
	}
	return next, effects
}

// runEndSkipsSecond is the Go step with the run-end defect co-b2-core 1b1dd497 fixed: a settle before a
// start ends only the first over run of the starting place, so the second keeps its run open.
func runEndSkipsSecond(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	if e.Kind != workflow.EventSettleStart {
		return next, effects
	}
	ends := 0
	for i, f := range effects {
		if f.Kind != workflow.EffectEndStep {
			continue
		}
		if ends++; ends == 2 {
			kept := s.OpenRuns[slices.IndexFunc(s.OpenRuns, func(o workflow.OpenRun) bool { return o.Claim == f.Step.Claim })]
			next.OpenRuns = append(slices.Clone(next.OpenRuns), kept)
			next.LastEffect--
			return next, slices.Delete(slices.Clone(effects), i, i+1)
		}
	}
	return next, effects
}

// lostPointsDropped is the Go step judging a lost worker as though the core kept no point of it, as the
// copy would judge one whose state reached it without its points: where the run's earlier points reach
// the limit, it owes the entry again where Go tells the architect that the restarts stopped.
func lostPointsDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	if e.Kind == workflow.EventWorkerLost {
		s.LostWorkers = nil
	}
	return workflow.Step(s, e)
}

// lostWindowKept is the Go step counting only the points of a lost worker's run that fell within the
// hour before its end, and keeping the points as Go keeps them: where the points older than the hour
// reach the limit, it owes the entry again where Go stops.
func lostWindowKept(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	if e.Kind != workflow.EventWorkerLost {
		return workflow.Step(s, e)
	}
	kept, _ := workflow.Step(s, e)
	windowed := s
	windowed.LostWorkers = slices.DeleteFunc(slices.Clone(s.LostWorkers), func(q workflow.LostWorker) bool {
		return q.At > e.At || q.At <= e.At-genHour
	})
	next, effects := workflow.Step(windowed, e)
	next.LostWorkers = kept.LostWorkers
	return next, effects
}

// lostEntryIgnored is the Go step counting a lost worker's points by claim, task and place alone, the
// entry dropped from a point's key, and keeping the points as Go keeps them: where the points of an
// earlier run of the same step reach the limit, it stops where Go owes the entry again.
func lostEntryIgnored(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	if e.Kind != workflow.EventWorkerLost {
		return workflow.Step(s, e)
	}
	kept, _ := workflow.Step(s, e)
	keyed := s
	keyed.LostWorkers = slices.Clone(s.LostWorkers)
	for i := range keyed.LostWorkers {
		keyed.LostWorkers[i].Entry = keyed.Runs[len(keyed.Runs)-1].Entry
	}
	next, effects := workflow.Step(keyed, e)
	next.LostWorkers = kept.LostWorkers
	return next, effects
}

// heldReasonAsCause is the Go step whose await_children effect carries the wait's cause as its owe's
// reason, where Go carries the move's own reason there and the cause as its notice's words.
func heldReasonAsCause(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectAwaitChildren {
			effects[i].Owe.Reason = effects[i].Notice.Why
		}
	}
	return next, effects
}

// heldMovePosts is the Go step posting a move back's reason where the move holds its start for the
// issue's open children, which Go posts only where the move enters the start.
func heldMovePosts(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	if e.Kind != workflow.EventBackward || !slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectAwaitChildren }) {
		return next, effects
	}
	next.LastEffect++
	return next, append(slices.Clone(effects), workflow.Effect{ID: next.LastEffect, Kind: workflow.EffectPost,
		Message: workflow.Message{Role: e.Backward.Role, Body: e.Backward.Reason}})
}

// gen0Start is LEGION's settle_gen0_test.go: task a at its one testing step, with two open runs of
// that place of the issue's generation 0.
func gen0Start() workflow.State {
	return workflow.State{Issue: genIssue, Tree: genTree, Owner: genOwner,
		Tasks: []workflow.Task{{ID: "a", At: 1, State: workflow.TaskRunning,
			Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: genClaim(workflow.Tester)}}}},
		OpenRuns: []workflow.OpenRun{
			{Task: "a", Place: 1, Role: workflow.Tester, Claim: "t"},
			{Task: "a", Place: 1, Role: workflow.Tester, Claim: "u"},
		},
	}
}

func agentWaitSinceDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectAwaitAgent {
			effects[i].AgentWait.Since = 0
		}
	}
	return next, effects
}

func fromAgentWaitDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectOweTask {
			effects[i].Owe.FromAgentWait = false
		}
	}
	return next, effects
}

func startedWaiterKept(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	if e.Kind == workflow.EventAgentAvailable && slices.ContainsFunc(effects, isStartedClose) {
		next.AgentWaiters = s.AgentWaiters
	}
	return next, effects
}

func mergeKeyDropped(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	next, effects := workflow.Step(s, e)
	effects = slices.Clone(effects)
	for i := range effects {
		if effects[i].Kind == workflow.EffectTakeMerge {
			effects[i].Merge = workflow.PullRequestKey{}
		}
	}
	return next, effects
}

// revokeIgnoresOnMain is the Go step with a revoke that reads no onMain: at a failing report it answers
// as if the work of the reporter and of each task the failure names were off main, and its answer keeps
// those tasks' on-main facts as they were.
func revokeIgnoresOnMain(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
	rep := e.Report
	if e.Kind != workflow.EventReport || rep.Verdict != workflow.VerdictFail && len(rep.FailedTasks) == 0 && rep.Role != workflow.Reviewer {
		return workflow.Step(s, e)
	}
	kept := map[string]workflow.Task{}
	off := slices.Clone(s.Tasks)
	for i, t := range off {
		onMain := t.PullState == workflow.PullRequestMerged && !t.PullMergedIntoIssueBase || t.PassedHeadOnMain
		if !onMain || t.ID != rep.Task && !slices.Contains(rep.FailedTasks, t.ID) {
			continue
		}
		kept[t.ID] = t
		if t.PullState == workflow.PullRequestMerged {
			off[i].PullState = workflow.PullRequestOpen
		}
		off[i].PassedHeadOnMain = false
	}
	if len(kept) == 0 {
		return workflow.Step(s, e)
	}
	s.Tasks = off
	next, effects := workflow.Step(s, e)
	next.Tasks = slices.Clone(next.Tasks)
	for i, t := range next.Tasks {
		if k, ok := kept[t.ID]; ok {
			next.Tasks[i].PullState, next.Tasks[i].PassedHeadOnMain = k.PullState, k.PassedHeadOnMain && t.PassedHead == k.PassedHead
		}
	}
	return next, effects
}

// faultAt is the first event of a run at which fault answers otherwise than Go's step, each from the
// state Go's step left and compared as the comparison compares them (by their encodings), or -1; sent
// says whether the fault's answer there sends back a task Go's keeps: at an earlier place or a higher pass.
func faultAt(fault func(workflow.State, workflow.Event) (workflow.State, []workflow.Effect), start workflow.State,
	events []workflow.Event) (at int, sent bool) {
	s := start
	for i, e := range events {
		next, effects := workflow.Step(s, e)
		faulted, faultedEffects := fault(s, e)
		if bytes.Equal(leancopy.EncodeStep(next, effects), leancopy.EncodeStep(faulted, faultedEffects)) {
			s = next
			continue
		}
		for j := range min(len(next.Tasks), len(faulted.Tasks)) {
			if u, v := next.Tasks[j], faulted.Tasks[j]; v.At < u.At || v.Pass > u.Pass {
				return i, true
			}
		}
		return i, false
	}
	return -1, false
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
	next.Receipts, next.Evidence, next.Told, next.Linked = nonNil(next.Receipts), nonNil(next.Evidence), nonNil(next.Told), nonNil(next.Linked)
	next.OpenChildren, next.Beneath, next.Resting = nonNil(next.OpenChildren), nonNil(next.Beneath), nonNil(next.Resting)
	next.Entries, next.AgentWaiters, next.RunningAgents = nonNil(next.Entries), nonNil(next.AgentWaiters), nonNil(next.RunningAgents)
	next.Tasks = slices.Clone(next.Tasks)
	for i := range next.Tasks {
		t := &next.Tasks[i]
		t.RetroHeldTold, t.Needs, t.JoinedInputs = nonNil(t.RetroHeldTold), nonNil(t.Needs), nonNil(t.JoinedInputs)
	}
	next.Rows = nonNil(slices.Clone(next.Rows))
	for i := range next.Rows {
		next.Rows[i].FailedTasks, next.Rows[i].Reviews = nonNil(next.Rows[i].FailedTasks), nonNil(next.Rows[i].Reviews)
	}
	return next, nonNil(effects)
}

func TestStepAgreesWithLean_PlantedFault(t *testing.T) {
	t.Parallel()
	requireLean(t)
	start, events := faultRun()
	if d, err := compareWithLean(leancopy.Copy, goWorkflow, start, events, nil); err != nil || d != nil {
		t.Fatalf("the Go step and the copy disagree on the planted faults' events before any fault: %v %v", d, err)
	}
	receiptStart, receiptEvents := receiptFaultRun()
	if d, err := compareWithLean(leancopy.Copy, goWorkflow, receiptStart, receiptEvents, nil); err != nil || d != nil {
		t.Fatalf("Go and the copy disagree on the planted receipt fault's events before any fault: %v %v", d, err)
	}
	settleStart := []workflow.Event{workflow.NewSettleStartAgain(300, "a", 1, 0, "")}
	if d, err := compareWithLean(leancopy.Copy, goWorkflow, gen0Start(), settleStart, nil); err != nil || d != nil {
		t.Fatalf("Go and the copy disagree on the settle before a start before any fault: %v %v", d, err)
	}
	cases := stepCases()
	resentCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "stale_entry_resent_without_open" })]
	mergeCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "merged_pull_taken" })]
	busyCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "busy_agent_holds_start" })]
	stopCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "worker_lost_stops_at_its_limit" })]
	hoursCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "worker_lost_stops_hours_later" })]
	heldCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "move_back_held_names_its_reason" })]
	entryCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "worker_lost_reowes_other_entry" })]
	fencedCase := cases[slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "backward_fenced_unspent" })]
	available := []workflow.Event{workflow.NewAgentAvailable(300, 3)}
	for _, c := range []struct {
		name   string
		lean   leanlink.Module
		core   goCore
		start  workflow.State
		events []workflow.Event
		event  int
		field  string
	}{
		{"lean_moved_at", leancopy.FaultMovedAt, goWorkflow, start, events, 1, "State.MovedAt"},
		{"lean_moved_back", leancopy.FaultMovedBack, goWorkflow, start, events, 3, "effects[0].Owe.MovedBack"},
		{"go_state_field", leancopy.Copy, passKeptOnReturn, start, events, 3, "State.Tasks[0].Pass"},
		{"go_effect_field", leancopy.Copy, bodyDroppedFromOwedTask, start, events, 1, "effects[0].Owe.Report.Body"},
		{"go_receipt_serving", leancopy.Copy, receiptServingIgnored, receiptStart, receiptEvents, 1, "State.Applied[1].Key"},
		{"go_allocator_reset", leancopy.Copy, allocatorReset, start, events, 1, "State.LastEffect"},
		{"go_effect_id", leancopy.Copy, effectIDShifted, start, events, 1, "effects[0].ID"},
		{"go_resent_flag", leancopy.Copy, resentFlagDropped, resentCase.start, resentCase.events, 0, "effects[0].Owe.Resent"},
		{"go_merge_key", leancopy.Copy, mergeKeyDropped, mergeCase.start, mergeCase.events, 0, "effects[1].Merge.Repo"},
		{"go_agent_wait_since", leancopy.Copy, agentWaitSinceDropped, busyCase.start, busyCase.events, 0, "effects[0].AgentWait.Since"},
		{"go_from_agent_wait", leancopy.Copy, fromAgentWaitDropped, agentWaitStart(), available, 0, "effects[1].Owe.FromAgentWait"},
		{"go_started_waiter_kept", leancopy.Copy, startedWaiterKept, agentWaitStart(), available, 0, "State.AgentWaiters[0]"},
		{"go_run_end_skips_second", leancopy.Copy, runEndSkipsSecond, gen0Start(), settleStart, 0, "State.LastEffect"},
		{"go_lost_points_dropped", leancopy.Copy, lostPointsDropped, stopCase.start, stopCase.events, 0, "State.Owed[0]"},
		{"go_lost_window_kept", leancopy.Copy, lostWindowKept, hoursCase.start, hoursCase.events, 0, "State.Owed[0]"},
		{"go_lost_entry_ignored", leancopy.Copy, lostEntryIgnored, entryCase.start, entryCase.events, 0, "State.Owed[0]"},
		{"go_held_reason_as_cause", leancopy.Copy, heldReasonAsCause, heldCase.start, heldCase.events, 0, "effects[0].Owe.Reason"},
		{"go_held_move_posts", leancopy.Copy, heldMovePosts, heldCase.start, heldCase.events, 0, "State.LastEffect"},
		{"lean_unspent_dropped", leancopy.FaultUnspentDropped, goWorkflow, fencedCase.start, fencedCase.events, 0, "effects[0].Refuse.Unspent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d, err := compareWithLean(c.lean, c.core, c.start, c.events, nil)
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
			for _, r := range c.runs() {
				d, err := compareWithLean(leancopy.Copy, emptyForNil, r.start, r.events, nil)
				if err != nil {
					t.Fatalf("%s: %v", r.name, err)
				}
				if d != nil {
					t.Errorf("%s: an empty list for nil failed the comparison: %v", r.name, d)
				}
			}
		}
	})
	// A revoke that reads no onMain sends merged work back. A fixed seed's run must meet it: the comparison
	// with Go's own step agrees on the run, and the comparison with the fault fails at the first event at
	// which the fault answers otherwise, an event at which it sends back work Go's step keeps.
	t.Run("go_revoke_ignores_on_main", func(t *testing.T) {
		t.Parallel()
		for i := range uint64(stepSeedCount) {
			seed := stepSeedBase + i
			for _, run := range seedRuns(seed) {
				at, sent := faultAt(revokeIgnoresOnMain, run.start, run.events)
				if !sent {
					continue
				}
				if d, err := compareWithLean(leancopy.Copy, goWorkflow, run.start, run.events, nil); err != nil || d != nil {
					continue
				}
				d, err := compareWithLean(leancopy.Copy, revokeIgnoresOnMain, run.start, run.events, nil)
				if err != nil {
					t.Fatal(err)
				}
				if d == nil || d.event != at {
					t.Fatalf("seed %d (%s): the fault answers otherwise at events[%d], and the comparison answered %v", seed,
						run.family, at, d)
				}
				t.Logf("the comparison failed as planted: seed %d (%s): %v", seed, run.family, d)
				return
			}
		}
		t.Fatal("no fixed seed's run meets the planted revoke that ignores onMain")
	})
}
