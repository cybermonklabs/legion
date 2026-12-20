package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

// The holds the core no longer keeps (R5, R13, R29, R37, R39, R41): a lingering tree, a retro or
// merge held for children, a root resting on the issue's approval, a start held while Dispatch shows
// an open child, an agent held by children, and a held retro's release waiting for the tree's
// promotion. Each case starts from base, adds the hold's input (input), applies its events (run) and
// checks what the spec wants instead (want).
//
// TestNoObsoleteHold runs each case with its input; TestNoObsoleteHoldControl runs it without, so a
// failure of the first is the input's, not the setup's. An input is set by field name (holdInput):
// where the core declares no such field, nothing is set and the case runs on its base state, so a
// field brought back under its old name brings its case back to life.
type holdCase struct {
	name  string
	base  State
	input func(*State)
	run   func(State) (State, []Effect)
	want  func(State, []Effect) []string
}

func TestNoObsoleteHold(t *testing.T) {
	t.Parallel()
	for _, c := range holdCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := with(c.base, c.input)
			got, effects := c.run(s)
			for _, miss := range c.want(got, effects) {
				t.Errorf("%s\neffects: %s", miss, holdEffects(effects))
			}
		})
	}
}

func TestNoObsoleteHoldControl(t *testing.T) {
	t.Parallel()
	for _, c := range holdCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := c.run(c.base)
			for _, miss := range c.want(got, effects) {
				t.Errorf("without the hold's input: %s\neffects: %s", miss, holdEffects(effects))
			}
		})
	}
}

// holdInput sets field name of the struct ptr points to, where that struct declares it.
func holdInput(ptr any, name string, value any) {
	f := reflect.ValueOf(ptr).Elem().FieldByName(name)
	if !f.IsValid() {
		return
	}
	f.Set(holdValue(f.Type(), value))
}

// holdValue is value as a value of typ: a []map[string]any as a slice of typ's structs, field by
// field, since the struct type may be one the core no longer declares; anything else converted.
func holdValue(typ reflect.Type, value any) reflect.Value {
	if rows, ok := value.([]map[string]any); ok {
		out := reflect.MakeSlice(typ, len(rows), len(rows))
		for i, row := range rows {
			for name, v := range row {
				f := out.Index(i).FieldByName(name)
				f.Set(holdValue(f.Type(), v))
			}
		}
		return out
	}
	if value == nil {
		return reflect.Zero(typ)
	}
	return reflect.ValueOf(value).Convert(typ)
}

func applyEvents(events ...Event) func(State) (State, []Effect) {
	return func(s State) (State, []Effect) {
		var all []Effect
		for _, e := range events {
			var effects []Effect
			s, effects = Step(s, e)
			all = append(all, effects...)
		}
		return s, all
	}
}

func holdEffects(effects []Effect) string {
	kinds := make([]string, len(effects))
	for i, e := range effects {
		kinds[i] = string(e.Kind)
		switch e.Kind {
		case EffectRefuse:
			kinds[i] += " " + e.Refuse.Code
		case EffectNotice:
			kinds[i] += " " + e.Notice.Kind
		case EffectOweTask, EffectAwaitAgent:
			kinds[i] += fmt.Sprintf(" %s@%d", e.Owe.Role, e.Owe.Place)
		}
	}
	return fmt.Sprint(kinds)
}

type holdCheck func(State, []Effect) string

func wants(checks ...holdCheck) func(State, []Effect) []string {
	return func(s State, effects []Effect) []string {
		var misses []string
		for _, c := range checks {
			if miss := c(s, effects); miss != "" {
				misses = append(misses, miss)
			}
		}
		return misses
	}
}

// wantOwed: the task of role's step at place, of phase p, is owed (owe_task).
func wantOwed(role string, place int64, p Phase) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectOweTask && e.Owe.Role == role && e.Owe.Place == place && e.Owe.Phase == p
		}) {
			return ""
		}
		return fmt.Sprintf("want the %s's task at place %d (%s) owed", role, place, p)
	}
}

func wantNoOwe(role string, place int64) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Role == role && e.Owe.Place == place }) {
			return fmt.Sprintf("want no task of the %s at place %d owed", role, place)
		}
		return ""
	}
}

func wantTask(id string, state TaskState, at int64) holdCheck {
	return func(s State, _ []Effect) string {
		i, ok := taskIndex(s.Tasks, id)
		if !ok {
			return fmt.Sprintf("want task %s, the state holds none", id)
		}
		if t := s.Tasks[i]; t.State != state || at != 0 && t.At != at {
			return fmt.Sprintf("task %s is %s at %d, want %s at %d", id, t.State, t.At, state, at)
		}
		return ""
	}
}

func wantNoKind(kind EffectKind) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == kind }) {
			return fmt.Sprintf("want no %s effect", kind)
		}
		return ""
	}
}

func wantKind(kind EffectKind) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == kind }) {
			return ""
		}
		return fmt.Sprintf("want a %s effect", kind)
	}
}

func wantNoRefusal(code string) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse && (code == "" || e.Refuse.Code == code) }) {
			return fmt.Sprintf("want no refusal %s", code)
		}
		return ""
	}
}

func wantNoNotice(kind string) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectNotice && e.Notice.Kind == kind }) {
			return fmt.Sprintf("want no %s notice", kind)
		}
		return ""
	}
}

func wantOpenRun(r OpenRun) holdCheck {
	return func(s State, _ []Effect) string {
		if slices.Contains(s.OpenRuns, r) {
			return ""
		}
		return fmt.Sprintf("want the run of %s at place %d still open", r.Role, r.Place)
	}
}

func wantReportStep(task string, place int64, role string) holdCheck {
	return func(_ State, effects []Effect) string {
		if slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectReportStep && e.Step.Task == task && e.Step.Place == place && e.Step.Role == role
		}) {
			return ""
		}
		return fmt.Sprintf("want the %s's report of place %d recorded (report_step)", role, place)
	}
}

func holdCases() []holdCase {
	lingers := func(s *State) { holdInput(s, "Lingers", true) }
	reviewerStands := openRun(3, 4, Reviewer, cReviewer, 1)
	mergerRun := openRun(3, 6, Merger, cMerger, 1)
	carried := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 100,
		Tasks: []Task{{ID: "c", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskRunning,
			Wait: WaitJoin, JoinAttempt: 2, JoinUnqueued: true}}}
	// attested is the attesting plan once tester c's pass kept the evidence of inputs a and b,
	// which have not been made done yet.
	attested := with(attesting(), func(s *State) {
		s.Applied = []Applied{{Key: "c-pass", Report: testBody}}
		s.Rows = []Row{cRow(cReport(nil), 200)}
		s.MovedAt = 200
		s.Evidence = []Attestation{evidenceOfC("a", "a1", VerdictPass), evidenceOfC("b", "b1", VerdictPass)}
		s.Tasks[2].State, s.Tasks[2].PassedHead, s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = TaskPassed, "c1", "c1", bothInputs
		s.LastEffect = 3
	})
	approved := atReviewing(DecisionApproved, "h2")
	besideMerge := with(approved, func(s *State) { s.Tasks[0].Line = slices.Delete(slices.Clone(s.Tasks[0].Line), 4, 5) })
	beneath := func(s *State) { holdInput(s, "Beneath", []string{"LEG-9"}) }
	openChild := func(s *State) {
		holdInput(s, "OpenChildren", []map[string]any{{"Key": "LEG-8", "Status": "todo"}})
	}
	retroEntered := wants(wantTask("a", TaskRunning, 5), wantOwed(Implementer, 5, Retro), wantNoNotice("retro-held"))
	// leftImplementing is task a back at implementing, the reviewer's run of entry 1 given and not
	// reported.
	leftImplementing := with(atReviewing("", ""), func(s *State) {
		s.Tasks[0].At = 2
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back, run(3, Tester, cTester, 1), run(4, Reviewer, cReviewer, 1)}
		s.Rows = s.Rows[:3]
	})
	reviewerStarts := wants(wantOwed(Reviewer, 4, Reviewing))

	return []holdCase{
		// A lingering tree (R41).
		{
			name: "hold 1: a report in a lingering tree is taken, not refused TREE_LINGERING", base: atTesting(), input: lingers,
			run:  applyEvents(NewReport(200, testerPass())),
			want: wants(wantNoRefusal("TREE_LINGERING"), wantTask("a", TaskRunning, 4), wantOwed(Reviewer, 4, Reviewing)),
		},
		{
			name: "hold 1: with Lingers, a passed task whose attestation is complete becomes done at a settle", base: attested, input: lingers,
			run:  applyEvents(NewSettle(300)),
			want: wants(wantTask("a", TaskDone, 0), wantTask("b", TaskDone, 0)),
		},
		{
			name: "hold 1: a settle in a lingering tree keeps open the run its task stands in",
			base: with(approved, func(s *State) { s.OpenRuns = []OpenRun{reviewerStands} }), input: lingers,
			run:  applyEvents(NewSettle(300)),
			want: wants(wantOpenRun(reviewerStands), wantNoKind(EffectEndStep)),
		},
		{
			name: "hold 1: a settle keeps open the merge run a lingering tree's lost merge stands in",
			base: with(approved, func(s *State) {
				s.Tasks[0].At = 6
				s.OpenRuns = []OpenRun{mergerRun}
			}),
			input: func(s *State) { lingers(s); holdInput(s, "MergeCannotLand", true) },
			run:   applyEvents(NewSettle(300)),
			want:  wants(wantOpenRun(mergerRun), wantNoKind(EffectEndStep)),
		},
		{
			name: "hold 1: in a lingering tree, a start whose agent is free starts at agent_available", base: freedReviewer(), input: lingers,
			run:  applyEvents(NewAgentAvailable(300, 3)),
			want: reviewerStarts,
		},
		{
			name: "hold 1: in a lingering tree, the pull request event at the completion's commit moves the implementation on", base: held(), input: lingers,
			run:  applyEvents(pullRequestAt(300, heldPullRequest("h2"), true, true)),
			want: wants(wantTask("a", TaskRunning, 3), wantOwed(Tester, 3, Testing)),
		},
		{
			name: "hold 1: in a lingering tree, a settle makes the join a re-admission carried", base: carried, input: lingers,
			run:  applyEvents(NewSettle(300)),
			want: wants(wantKind(EffectJoin)),
		},

		// A retro or merge held for children (R29, R13).
		{
			name: "hold 2: the approval of the last step, with an issue beneath still in the workflow, enters the retro", base: approved, input: beneath,
			run:  applyEvents(NewReport(200, reviewerReport())),
			want: retroEntered,
		},
		{
			name: "hold 2: the approval of the last step, with an open Dispatch child, enters the retro", base: approved, input: openChild,
			run:  applyEvents(NewReport(200, reviewerReport())),
			want: retroEntered,
		},
		{
			name: "hold 2: on the line of the retro beside the merge, the approval of the last step with an issue beneath enters the merge",
			base: besideMerge, input: beneath,
			run:  applyEvents(NewReport(200, reviewerReport())),
			want: wants(wantTask("a", TaskRunning, 5), wantOwed(Merger, 5, Merging), wantNoNotice("retro-held")),
		},

		// A root resting on the issue's approval (R5, R37).
		{
			name: "hold 3: the approval of the last step, with a root resting on the issue's approval, enters the retro", base: approved,
			input: func(s *State) {
				holdInput(s, "Resting", []map[string]any{{"Key": "LEG-20", "Steps": []string{"spec"}, "Phase": "implementing"}})
			},
			run:  applyEvents(NewReport(200, reviewerReport())),
			want: retroEntered,
		},

		// A phase's start held while Dispatch shows an open child (R29).
		{
			name: "hold 4: a phase start with an open Dispatch child is owed, not awaiting_children", base: atTesting(), input: openChild,
			run:  applyEvents(NewReport(200, testerPass())),
			want: wants(wantTask("a", TaskRunning, 4), wantOwed(Reviewer, 4, Reviewing), wantNoKind("await_children"), wantNoNotice("awaiting-children")),
		},
		{
			name: "hold 4: the report of a phase left, from a run started before the last wait on children, is recorded", base: leftImplementing,
			input: func(s *State) {
				for i := range s.Runs {
					if s.Runs[i].Place != 2 || s.Runs[i].Entry != 2 {
						holdInput(&s.Runs[i], "BeforeWait", true)
					}
				}
				holdInput(s, "ChildrenWaitedAt", 150)
			},
			run:  applyEvents(NewReport(200, reviewerReport())),
			want: wants(wantNoRefusal(""), wantReportStep("a", 4, Reviewer)),
		},

		// An agent held by children (R29).
		{
			name: "hold 5: a held start whose agent is free starts at agent_available although AgentHeldByChildren is set", base: freedReviewer(),
			input: func(s *State) { holdInput(&s.Tasks[0], "AgentHeldByChildren", true) },
			run:   applyEvents(NewAgentAvailable(300, 3)),
			want:  reviewerStarts,
		},
		{
			name: "hold 5: a held start whose agent is free starts at agent_available although its waiter is ChildrenHeld", base: freedReviewer(),
			input: func(s *State) { holdInput(&s.AgentWaiters[0], "ChildrenHeld", true) },
			run:   applyEvents(NewAgentAvailable(300, 3)),
			want:  reviewerStarts,
		},
		{
			name: "hold 5: a settle makes the carried join although AgentHeldByChildren is set", base: carried,
			input: func(s *State) { holdInput(&s.Tasks[0], "AgentHeldByChildren", true) },
			run:   applyEvents(NewSettle(300)),
			want:  wants(wantKind(EffectJoin)),
		},
		{
			name: "hold 5: an occupant the record lists holds its agent although it is ChildrenHeld, so the start waits for the agent",
			base: with(atTesting(), func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "m", ClaimAgent: cReviewer}}
			}),
			input: func(s *State) { holdInput(&s.RunningAgents[0], "ChildrenHeld", true) },
			run:   applyEvents(NewReport(200, testerPass())),
			want:  wants(wantKind(EffectAwaitAgent), wantNoOwe(Reviewer, 4)),
		},

		// A held retro's release waiting for the tree's promotion (R29, R39). It acts only on a task
		// hold 2 holds, so it shares hold 2's setup: the approval holds the retro for an issue
		// beneath, that issue leaves the workflow, and the next settle reads none.
		{
			name: "hold 6: the retro held for an issue beneath starts at the settle once that issue left, although TreeWaits is set",
			base: with(approved, beneath), input: func(s *State) { holdInput(s, "TreeWaits", true) },
			run: func(s State) (State, []Effect) {
				s, first := Step(s, NewReport(200, reviewerReport()))
				holdInput(&s, "Beneath", nil)
				s, second := Step(s, NewSettle(300))
				return s, append(first, second...)
			},
			want: wants(wantTask("a", TaskRunning, 5), wantOwed(Implementer, 5, Retro)),
		},
	}
}
