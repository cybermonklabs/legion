package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const ownArchitect = "LEG-7/architect"

func TestStepTree(t *testing.T) {
	t.Parallel()
	for _, c := range treeSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

// The retro-held notice names the role of the task's retro, else of its last implementation step,
// not the implementer by name: here "coder", on the line with a retro and on the line of the retro
// beside the merge. The hold is a root resting on the issue's approval (Resting), the one
// acceptance hold that still holds the retro and tells retro-held (holdsStart, holdRetro); #11517
// made an issue beneath in the workflow and an open child wait in awaiting_children instead, which
// tells no retro-held, so a case held by Beneath finds no notice to read.
func TestRetroHeldNoticeNamesTheLastImplementationRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		besideMerge bool
	}{
		{name: "retro phase"},
		{name: "beside the merge", besideMerge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
				s.Resting = []RestingRoot{{Key: "LEG-20", Steps: []string{"spec"}, Phase: Implementing}}
				line := s.Tasks[0].Line
				line[1].Role = "coder"
				if tc.besideMerge {
					s.Tasks[0].Line = slices.Delete(line, 4, 5)
				} else {
					line[4].Role = "coder"
				}
			})
			_, effects := Step(s, NewReport(200, reviewerReport()))
			for _, effect := range effects {
				if effect.Kind == EffectNotice && effect.Notice.Kind == NoticeRetroHeld {
					if got := effect.Notice; got.Role != "coder" || got.Phase != Retro || got.To != owner {
						t.Fatalf("retro-held notice = %+v, want coder's retro told to %s", got, owner)
					}
					return
				}
			}
			t.Fatalf("no retro-held notice in %+v", effects)
		})
	}
}

// The words the tree's texts share with the daemon's other texts are the daemon's.
func TestTheTreeWordsAreTheDaemons(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, got, want string
	}{
		{"the sentence on a status not taken yet", statusNotTakenYet, record.StatusNotTakenYet},
		{"the rules for ending a child", endChildRule, record.EndChildRule},
		{"what starts a held parent's retro", heldParentRetroStarts, intake.HeldParentRetroStarts},
		{"what a parent held for its children waits before", heldBeforeRetro, intake.HeldParentWaitsBefore(phase.Retro)},
		{"the phase of a parent's wait on its children", string(AwaitingChildren), string(phase.AwaitingChildren)},
	} {
		if c.got != c.want {
			t.Errorf("%s: Step's words\n%q\nthe daemon's\n%q", c.name, c.got, c.want)
		}
	}
}

func openChildren(children ...OpenChild) func(*State) {
	return func(s *State) { s.OpenChildren = children }
}

// awaitingWords is the awaiting-children notice of LEG-7 holding the start of held for cause, with
// its open children named, the cycles among them, and where the return takes the start.
func awaitingWords(held, cause, children, cycles, back string) string {
	return "LEG-7 is in awaiting_children, holding the start of " + held + ": " + cause +
		". The default task waits for these open children: " + children + "." + cycles +
		" The wait ends when no child under LEG-7 is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under LEG-7 to an issue outside its tree or to no parent." +
		" Then LEG-7 goes back to the start it held by itself" + back + ", on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of LEG-7 runs on its head merged with the tip of the pull request's base branch." +
		" It holds no admission slot while it waits. Legion refuses request_backward_move, sign_off and stop_task (WAITING_ON_CHILDREN)." +
		" A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, once it has the legion label, and its own architect or a person moves it." +
		" A child you released and a child you did not release leave by the same status write. " + record.EndChildRule
}

// heldNoticeWords is the retro-held notice of LEG-7 held while holding, with what the owner does
// about it, and the rules for ending a child where they follow.
func heldNoticeWords(holding, todo string, childRules bool) string {
	words := "LEG-7 passed its last step, and Legion holds it before its retro while " + holding + ". " + todo + " " + intake.HeldParentRetroStarts
	if childRules {
		words += " " + record.StatusNotTakenYet + " " + record.EndChildRule
	}
	return words
}

// waited is s once its wait on LEG-7's open children began at at: every run it holds started before.
func waited(s *State, start Phase, reason string, at core.Time, children ...string) {
	for i := range s.Runs {
		s.Runs[i].BeforeWait = true
	}
	s.ChildrenWait = ChildrenWait{Owner: "a", Start: start, Reason: reason, Since: at, Children: children}
	s.ChildrenWaitedAt = at
}

func treeSequences() []sequence {
	const notCurrent = "HANDOFF_NOT_CURRENT_PHASE"
	leg8 := OpenChild{Key: "LEG-8", Status: "todo"}
	fail := testerReport(func(r *Report) {
		r.Key = "tester-fail"
		r.Verdict, r.Summary, r.Body = VerdictFail, "tests fail", failBody
	})
	failedRow := testedRow(200)
	failedRow.Verdict, failedRow.Summary, failedRow.Report = VerdictFail, "tests fail", failBody

	testingOpen := with(atTesting(), openChildren(leg8))
	implementerWaits := with(testingOpen, func(s *State) {
		s.Applied = []Applied{{Key: "tester-fail", Report: failBody}}
		s.Rows = []Row{plannedRow(), implementedRow(), failedRow}
		s.MovedAt = 200
		s.Tasks[0].At, s.Tasks[0].Pass, s.Tasks[0].State = 2, 1, TaskAwaitingChildren
		waited(s, Implementing, "the tester completed testing, while these Dispatch children of LEG-7 were open: LEG-8 (todo)", 200, "LEG-8")
		s.LastEffect = 3
	})
	implementerLate := keyed(implementerReport(), "implementer-waiting")

	cycled := OpenChild{Key: "LEG-9", Status: "backlog", Cycle: "LEG-1"}
	testingCycled := with(atTesting(), openChildren(leg8, cycled))
	reviewerWaits := func(start State, reason string, children ...string) State {
		return with(start, func(s *State) {
			s.Applied = []Applied{{Key: "tester-pass", Report: testBody}}
			s.Rows = append(s.Rows, testedRow(200))
			s.MovedAt = 200
			s.Tasks[0].At, s.Tasks[0].State = 4, TaskAwaitingChildren
			waited(s, Reviewing, reason, 200, children...)
			s.LastEffect = 3
		})
	}
	awaitReviewer := func(children ...OpenChild) Effect {
		return Effect{ID: 1, Kind: EffectAwaitChildren, Owe: Owe{Claim: cReviewer, Role: Reviewer, Task: "a", Place: 4, Phase: Reviewing,
			Report: testHandoff(VerdictPass, "tests pass", testBody)}, Notice: Notice{Why: "the tester completed testing"}, Children: children}
	}
	reviewerWaitNotice := func(why string) Effect {
		return Effect{ID: 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeAwaitingChildren, Task: "a", Place: 4, Role: Architect,
			Phase: Testing, Summary: "tests pass", Verdict: VerdictPass, Why: why}}
	}
	const backAsTesting = ", as testing unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)"

	merged := with(testingOpen, func(s *State) { s.PullRequest.State = PullRequestMerged })
	intoBase := with(merged, func(s *State) { s.PullRequest.MergedIntoIssueBase = true })
	twoTasks := with(testingOpen, func(s *State) {
		s.ExplicitPlan = true
		s.Tasks = append(s.Tasks, Task{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true}}})
	})
	waitsAlready := with(testingOpen, func(s *State) {
		s.ChildrenWait = ChildrenWait{Owner: "z", Start: Implementing, Reason: "an earlier wait", Since: 50, Children: []string{"LEG-8"}}
	})
	movedOn := func(start State) State {
		return with(afterTesterPass(), func(s *State) {
			s.PullRequest, s.OpenChildren, s.ChildrenWait = start.PullRequest, start.OpenChildren, start.ChildrenWait
			s.ExplicitPlan = start.ExplicitPlan
			s.Tasks = append(s.Tasks, start.Tasks[1:]...)
		})
	}

	reviewingOpen := with(atReviewing(DecisionChangesRequested, "h2"), openChildren(leg8))

	approvedBeneath := with(atReviewing(DecisionApproved, "h2"), func(s *State) { s.Beneath = []string{"LEG-9"} })
	// besideMerge is approvedBeneath on the line of the retro beside the merge: no retro place, the
	// merge at place 5.
	besideMerge := with(approvedBeneath, func(s *State) {
		s.Tasks[0].Line = slices.Delete(slices.Clone(s.Tasks[0].Line), 4, 5)
	})
	heldBefore := func(start State, told string, last core.EffectID) State {
		return with(start, func(s *State) {
			s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
			s.Rows[3] = reviewedRow(DecisionApproved, "h2")
			s.MovedAt = 200
			s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].RetroHeldTold = 5, TaskHeldForChildren, []string{told}
			s.LastEffect = last
		})
	}
	reviewFinished := Effect{ID: 1, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticePhaseFinished, Task: "a", Place: 4, Role: Reviewer,
		Phase: Reviewing, Summary: "reviewed"}}
	retroHeld := func(why string) Effect {
		return Effect{ID: 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeRetroHeld, Task: "a", Place: 5, Role: Implementer, Phase: Retro, Why: why}}
	}
	restingAndOpen := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.Resting = []RestingRoot{{Key: "LEG-20", Steps: []string{"spec"}, Phase: Implementing}, {Key: "LEG-21", Steps: []string{"criteria", "spec"}, Phase: Planning}}
		s.OpenChildren = []OpenChild{leg8}
	})
	restingNoSteps := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.Resting = []RestingRoot{{Key: "LEG-20", Phase: Implementing}}
	})
	toldResting := with(restingNoSteps, func(s *State) { s.Tasks[0].RetroHeldTold = []string{signOffRestingRoot} })
	terminalWait := func(start State, to Phase, child OpenChild, named string) step {
		next := with(start, func(s *State) {
			s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
			s.Rows[3] = reviewedRow(DecisionApproved, "h2")
			s.MovedAt = 200
			s.Tasks[0].At, s.Tasks[0].State = 5, TaskAwaitingChildren
			s.ChildrenWait = ChildrenWait{Owner: "a", Start: to, Since: 200, Children: []string{child.Key},
				Reason: "a review approved the head, while these Dispatch children of LEG-7 were open: " + named}
			s.LastEffect = 4
			if s.RunningAgentsKnown {
				s.RunningAgents = nil
			}
		})
		role, token := Implementer, cImplementer
		if to == Merging {
			role, token = Merger, cMerger
		}
		words := "LEG-7 is in awaiting_children, holding the start of " + string(to) +
			": a review approved the head. The default task waits for this included work: " + named +
			". It starts there once the work finishes. " + childrenLeave
		return step{NewReport(200, reviewerReport()), next, []Effect{
			reviewFinished,
			{ID: 2, Kind: EffectAwaitChildren, Owe: Owe{Claim: token, Role: role, Task: "a", Place: 5, Phase: to, Report: reviewHandoff()},
				Notice: Notice{Why: "a review approved the head"}, Children: []OpenChild{child}},
			{ID: 3, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeAwaitingChildren, Task: "a", Place: 5, Role: Architect,
				Phase: Reviewing, Summary: "reviewed", Why: words}},
			reviewerEnd(4, ResultPassed, 0),
		}}
	}
	approvedOpen := with(atReviewing(DecisionApproved, "h2"), openChildren(leg8))
	toldBefore := with(atReviewing(DecisionApproved, "h2"), func(s *State) { s.Tasks[0].RetroHeldTold = []string{signOffChildOpen} })

	heldParent := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.Tasks[0].At, s.Tasks[0].State = 5, TaskHeldForChildren
	})
	heldRecorded := with(heldParent, func(s *State) {
		s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
		s.Rows[3] = reviewedRow(DecisionApproved, "h2")
		s.MovedAt = 200
	})
	implementerHeld := keyed(implementerReport(), "implementer-held")

	leftBeforeWait := with(atReviewing("", ""), func(s *State) {
		s.Tasks[0].At = 2
		back := run(2, Implementer, cImplementer, 2)
		back.MovedBack = true
		s.Runs = []Run{run(1, Planner, cPlanner, 1), run(2, Implementer, cImplementer, 1), back, run(3, Tester, cTester, 1), run(4, Reviewer, cReviewer, 1)}
		for _, i := range []int{0, 1, 3, 4} {
			s.Runs[i].BeforeWait = true
		}
		s.Rows = s.Rows[:3]
		s.ChildrenWaitedAt = 150
	})

	auditedBy := with(atTesting(), func(s *State) {
		s.OwnArchitect = ownArchitect
		s.Tasks = []Task{{ID: "b", At: 1, State: TaskRunning, OwnersRetro: true, Line: []LineStep{
			{Phase: StepPhase, Role: "auditor", Claim: cAuditor},
			{Phase: Retro, Role: Implementer, Claim: cImplementer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}}}
		s.Runs = []Run{{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Given: true}}
		s.Rows = nil
	})
	auditedRow := Row{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictPass, Summary: "audited", Completed: 200}
	ownersRetro := with(auditedBy, func(s *State) {
		s.Applied = []Applied{{Key: "auditor-pass"}}
		s.Rows = []Row{auditedRow}
		s.MovedAt = 200
		s.Tasks[0].At = 2
		s.Runs = append(s.Runs, Run{Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Entry: 1, Given: true})
		s.Owed = []Owed{{Effect: 1, Claim: ownArchitect, Task: "b", Place: 2, Role: Implementer, Entry: 1}}
		s.LastEffect = 4
	})
	retroBy := func(claim, key string) Report {
		return Report{Key: key, Claim: claim, Role: Implementer, Task: "b", Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Summary: "retro",
			Rating: 4, Reason: "fit"}
	}
	const notTheOwner = "LEG-7/implementer is a claim of the implementer of LEG-7, and LEG-7/architect works its step: only that claim's completion reports the step; this completion changed nothing"
	ownersRetroUnstarted := with(auditedBy, func(s *State) { s.Tasks[0].At = 2 })

	return []sequence{
		{
			name: "a tester's fail with an open Dispatch child holds the implementer's start on the wait, and a later report of the task meets the wait",
			control: "the wait on open children is never read, so the start is entered; the wait keeps no moment; the runs started before it are not " +
				"marked, or are marked in the list Step was given; the notice names the phase entered for the one left; and, at the second event, a " +
				"task the wait holds stands nowhere awaiting_children",
			start: testingOpen,
			steps: []step{
				{NewReport(200, fail), implementerWaits, []Effect{
					{ID: 1, Kind: EffectAwaitChildren, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
						MovedBack: true, Report: testHandoff(VerdictFail, "tests fail", failBody)}, Notice: Notice{Why: "the tester completed testing"}, Children: []OpenChild{leg8}},
					{ID: 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeAwaitingChildren, Task: "a", Place: 2, Role: Architect,
						Phase: Testing, Summary: "tests fail", Verdict: VerdictFail,
						Why: awaitingWords("implementing", "the tester completed testing", "LEG-8 (todo)", "", "")}},
					testerEnd(3, 1, ResultFailed, 2),
				}},
				{NewReport(300, implementerLate), with(implementerWaits, func(s *State) {
					s.Applied = []Applied{{Key: "implementer-waiting", Report: implBody}, {Key: "tester-fail", Report: failBody}}
					s.LastEffect = 4
				}), []Effect{refuse(4, 409, notCurrent, "the implementer does not run phase awaiting_children of LEG-7; this completion changed nothing")}},
			},
		},
		{
			name:    "a tester's pass with open Dispatch children holds the reviewer's start, which the return takes back as testing, and names each child's cycle",
			control: "the return clause is never said, the held start coming back as itself; and an open child's cycle goes unsaid",
			start:   testingCycled,
			steps: []step{
				{NewReport(200, testerPass()), reviewerWaits(testingCycled,
					"the tester completed testing, while these Dispatch children of LEG-7 were open: LEG-8 (todo), LEG-9 (backlog)", "LEG-8", "LEG-9"),
					[]Effect{awaitReviewer(leg8, cycled), reviewerWaitNotice(awaitingWords("reviewing", "the tester completed testing", "LEG-8 (todo), LEG-9 (backlog)",
						" LEG-9 is blocked_by LEG-1, which stands above it on its own Dispatch parent chain, so neither can start until a person takes that link off.",
						backAsTesting)), testerEnd(3, 1, ResultPassed, 0)}},
			},
		},
		{
			name:    "an open Dispatch child holds no start after the issue's pull request merged",
			control: "the wait reads no merge of the pull request",
			start:   merged,
			steps:   []step{{NewReport(200, testerPass()), movedOn(merged), reviewerOwed(1)}},
		},
		{
			name:    "an open Dispatch child holds the start after a merge into another issue's branch, which is no merge of the issue",
			control: "a merge into another issue's branch reads as the issue's own merge",
			start:   intoBase,
			steps: []step{
				{NewReport(200, testerPass()), reviewerWaits(intoBase,
					"the tester completed testing, while these Dispatch children of LEG-7 were open: LEG-8 (todo)", "LEG-8"),
					[]Effect{awaitReviewer(leg8), reviewerWaitNotice(awaitingWords("reviewing", "the tester completed testing", "LEG-8 (todo)", "", backAsTesting)),
						testerEnd(3, 1, ResultPassed, 0)}},
			},
		},
		{
			name:    "an open Dispatch child, which binds no task, holds no start of a plan of two tasks",
			control: "the wait ignores that the owner selected a plan",
			start:   twoTasks,
			steps:   []step{{NewReport(200, testerPass()), movedOn(twoTasks), reviewerOwed(1)}},
		},
		{
			name:    "an issue that waits on its children already holds no second start",
			control: "the wait holds a start of an issue that waits already",
			start:   waitsAlready,
			steps:   []step{{NewReport(200, testerPass()), movedOn(waitsAlready), reviewerOwed(1)}},
		},
		{
			name:    "a request for changes with an open Dispatch child holds the implementer's start for the review that asked",
			control: "a request for changes is told as an approval",
			start:   reviewingOpen,
			steps: []step{
				{NewReport(200, reviewerReport()), with(reviewingOpen, func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow(DecisionChangesRequested, "h2")
					s.MovedAt = 200
					s.Tasks[0].At, s.Tasks[0].Pass, s.Tasks[0].State = 2, 1, TaskAwaitingChildren
					waited(s, Implementing, "a review asked for changes, while these Dispatch children of LEG-7 were open: LEG-8 (todo)", 200, "LEG-8")
					s.LastEffect = 3
				}), []Effect{
					{ID: 1, Kind: EffectAwaitChildren, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 2, Phase: Implementing,
						MovedBack: true, Report: reviewHandoff()}, Notice: Notice{Why: "a review asked for changes"}, Children: []OpenChild{leg8}},
					{ID: 2, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeAwaitingChildren, Task: "a", Place: 2, Role: Architect,
						Phase: Reviewing, Summary: "reviewed", Why: awaitingWords("implementing", "a review asked for changes", "LEG-8 (todo)", "", "")}},
					reviewerEnd(3, ResultFailed, 2),
				}},
			},
		},
		{
			name:    "the approval of the last step, with an issue beneath still in the workflow, holds the task before its retro and tells the owner",
			control: "the holds on the acceptance are never read before the retro, which starts; and the step's end goes untold where the retro is held",
			start:   approvedBeneath,
			steps:   []step{terminalWait(approvedBeneath, Retro, OpenChild{Key: "LEG-9"}, "LEG-9")},
		},
		{
			name:    "a terminal child wait does not reserve an implementation agent",
			control: "the old retro hold reserves an agent while no step runs",
			start: with(approvedBeneath, func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "a", ClaimAgent: cReviewer}}
				s.Tasks[0].Line[1].Agent, s.Tasks[0].Line[1].ClaimAgent = "builder", "impl"
			}),
			steps: []step{terminalWait(with(approvedBeneath, func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "a", ClaimAgent: cReviewer}}
				s.Tasks[0].Line[1].Agent, s.Tasks[0].Line[1].ClaimAgent = "builder", "impl"
			}), Retro, OpenChild{Key: "LEG-9"}, "LEG-9")},
		},
		{
			name: "on the line of the retro beside the merge, the approval of the last step, with an issue beneath still in the workflow, " +
				"holds the task before its merge and its retro and tells the owner",
			control: "the holds on the acceptance are read only at a retro place",
			start:   besideMerge,
			steps:   []step{terminalWait(besideMerge, Merging, OpenChild{Key: "LEG-9"}, "LEG-9")},
		},
		{
			name:    "a hold told already in this run of the retro is not told again",
			control: "the hold is told at every move into it",
			start:   toldResting,
			steps: []step{{NewReport(200, reviewerReport()), heldBefore(toldResting, signOffRestingRoot, 2), []Effect{reviewFinished,
				reviewerEnd(2, ResultPassed, 0)}}},
		},
		{
			name:    "of the holds on the acceptance, the roots resting on it hold the retro before an open Dispatch child",
			control: "open children are read before resting roots",
			start:   restingAndOpen,
			steps: []step{
				{NewReport(200, reviewerReport()), heldBefore(restingAndOpen, signOffRestingRoot, 3), []Effect{reviewFinished,
					retroHeld(heldNoticeWords("these roots that rest on its approval are still in the workflow: LEG-20 (its spec step, in implementing), LEG-21 (its criteria and spec steps, in planning)",
						"The design-gate step of each rests on an approval of LEG-7, so LEG-7 is accepted after them. Each is a tree of its own: its own architect, or a person, moves it.", false)),
					reviewerEnd(3, ResultPassed, 0)}},
			},
		},
		{
			name:    "a parent held before retro by a resting root retains its implementation agent in the running snapshot",
			control: "holding the retro loses the implementation agent reservation",
			start: with(restingAndOpen, func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "a", ClaimAgent: cReviewer}}
				s.Tasks[0].Line[1].Agent, s.Tasks[0].Line[1].ClaimAgent = "builder", "impl"
			}),
			steps: []step{{NewReport(200, reviewerReport()), with(heldBefore(with(restingAndOpen, func(s *State) {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "a", ClaimAgent: cReviewer}}
				s.Tasks[0].Line[1].Agent, s.Tasks[0].Line[1].ClaimAgent = "builder", "impl"
			}), signOffRestingRoot, 3), func(s *State) {
				s.RunningAgents = []AgentOccupant{{Task: "a", Place: 5, Agent: "builder", ClaimAgent: "impl"}}
			}), []Effect{reviewFinished,
				retroHeld(heldNoticeWords("these roots that rest on its approval are still in the workflow: LEG-20 (its spec step, in implementing), LEG-21 (its criteria and spec steps, in planning)",
					"The design-gate step of each rests on an approval of LEG-7, so LEG-7 is accepted after them. Each is a tree of its own: its own architect, or a person, moves it.", false)),
				reviewerEnd(3, ResultPassed, 0)}}},
		},
		{
			name:    "a resting root that names no step still holds the retro, and its notice names the root and its phase",
			control: "the steps of a root that names none are sliced to a negative length",
			start:   restingNoSteps,
			steps: []step{
				{NewReport(200, reviewerReport()), heldBefore(restingNoSteps, signOffRestingRoot, 3), []Effect{reviewFinished,
					retroHeld(heldNoticeWords("these roots that rest on its approval are still in the workflow: LEG-20 (in implementing)",
						"The design-gate step of each rests on an approval of LEG-7, so LEG-7 is accepted after them. Each is a tree of its own: its own architect, or a person, moves it.", false)),
					reviewerEnd(3, ResultPassed, 0)}},
			},
		},
		{
			name:    "an open Dispatch child holds the retro, and its notice ends with the rules for ending a child",
			control: "a hold of open children ends with no rules for ending a child",
			start:   approvedOpen,
			steps:   []step{terminalWait(approvedOpen, Retro, leg8, "LEG-8 (todo)")},
		},
		{
			name:    "a move into the retro that nothing holds starts a new run of it, of which no hold has been told",
			control: "entering the retro keeps the holds told of an earlier run",
			start:   toldBefore,
			steps: []step{
				{NewReport(200, reviewerReport()), with(atReviewing(DecisionApproved, "h2"), func(s *State) {
					s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
					s.Rows[3] = reviewedRow(DecisionApproved, "h2")
					s.MovedAt = 200
					s.Tasks[0].At = 5
					s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
					s.Owed = []Owed{{Effect: 1, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
					s.LastEffect = 4
				}), []Effect{{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro,
					Entry: 2, Report: reviewHandoff()}}, openStep(2, "LEG-7/a/5/implementer/2", 1), numbered(reviewFinished, 3),
					reviewerEnd(4, ResultPassed, 0)}},
			},
		},
		{
			name: "a task held before its retro stands at its retro: the report of a step it left is recorded, and its retro's role reports no phase",
			control: "a task held for its children is read at held rather than at its retro; the held retro's step works no role there; and, at the " +
				"second event, a task held for its children stands nowhere held",
			start: heldParent,
			steps: []step{
				{NewReport(200, reviewerReport()), with(heldRecorded, func(s *State) { s.LastEffect = 1 }), []Effect{{ID: 1, Kind: EffectReportStep,
					Step: StepRecord{Task: "a", Place: 4, Role: Reviewer, Claim: cReviewer, Entry: 1, Record: "rec-review"}}}},
				{NewReport(300, implementerHeld), with(heldRecorded, func(s *State) {
					s.Applied = []Applied{{Key: "implementer-held", Report: implBody}, {Key: "reviewer", Report: reviewBody}}
					s.LastEffect = 2
				}), []Effect{refuse(2, 409, notCurrent, "the implementer does not run phase held of LEG-7; this completion changed nothing")}},
			},
		},
		{
			name:    "a report of a phase left, from a run started before the issue last waited on its children, is refused and spent",
			control: "a run started before the wait reads as unreported",
			start:   leftBeforeWait,
			steps: []step{
				{NewReport(200, reviewerReport()), spent(leftBeforeWait, 1, reviewerReport()), []Effect{refuse(1, 409, notCurrent,
					"the reviewer does not run phase implementing of LEG-7; this completion changed nothing")}},
			},
		},
		{
			name:    "the retro of a task none of whose steps implements is owed to the issue's own architect, which alone reports it",
			control: "the retro of a task whose owner does it is started on the line step's claim",
			start:   auditedBy,
			steps: []step{
				{NewReport(200, auditorReport(VerdictPass)), ownersRetro, []Effect{
					{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: ownArchitect, Role: Implementer, Task: "b", Place: 2, Phase: Retro, Entry: 1,
						Report: Handoff{Role: "auditor", Head: "h2", Verdict: VerdictPass, Summary: "audited"}}},
					openStep(2, "LEG-7/b/2/implementer/1", 1),
					finished(3, "b", 1, "auditor", StepPhase, "audited", VerdictPass),
					stepEnd(4, StepRecord{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultPassed, Commit: "h2"}),
				}},
				{NewReport(300, retroBy(cImplementer, "retro-implementer")), refused(ownersRetro, 5), []Effect{refuse(5, 409, "HANDOFF_NOT_THE_STEPS_WORKER", notTheOwner)}},
				{NewReport(400, retroBy(ownArchitect, "retro-owner")), with(ownersRetro, func(s *State) {
					s.Applied = []Applied{{Key: "auditor-pass"}, {Key: "retro-owner"}}
					s.Rows = []Row{auditedRow, {Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Commit: "h2", Summary: "retro", Completed: 400,
						Rating: 4, Reason: "fit"}}
					s.MovedAt = 400
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, Run{Task: "b", Place: 3, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
					s.Owed = []Owed{{Effect: 7, Claim: cMerger, Task: "b", Place: 3, Role: Merger, Entry: 1}}
					s.LastEffect = 11
				}), []Effect{
					closeStep(6, "LEG-7/b/2/implementer/1", 1, core.Advanced),
					{ID: 7, Kind: EffectOweTask, Owe: Owe{Claim: cMerger, Role: Merger, Task: "b", Place: 3, Phase: Merging, Entry: 1,
						Report: Handoff{Role: Implementer, Head: "h2", Summary: "retro"}}},
					openStep(8, "LEG-7/b/3/merger/1", 7),
					finished(9, "b", 2, Implementer, Retro, "retro", ""),
					stepEnd(10, StepRecord{Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Entry: 1, Result: ResultPassed, Commit: "h2"}),
					{ID: 11, Kind: EffectRateRetro, Step: StepRecord{Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Entry: 1, Rating: 4, Reason: "fit"}},
				}},
			},
		},
		{
			name:    "a report of an owner's retro no run of which has started is held to the issue's own architect",
			control: "the step's worker fence reads the line step's claim where no run of an owner's retro has started",
			start:   ownersRetroUnstarted,
			steps: []step{
				{NewReport(300, retroBy(cImplementer, "retro-implementer")), refused(ownersRetroUnstarted, 1), []Effect{refuse(1, 409, "HANDOFF_NOT_THE_STEPS_WORKER", notTheOwner)}},
			},
		},
	}
}
