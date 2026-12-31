package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
)

func TestStepSettle(t *testing.T) {
	t.Parallel()
	for _, c := range settleSequences() {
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

func openRun(generation, place int64, role, claim string, entry int64) OpenRun {
	return OpenRun{Generation: generation, Task: "a", Place: place, Role: role, Claim: claim, Entry: entry}
}

func stoppedEnd(id core.EffectID, r OpenRun) Effect {
	return stepEnd(id, StepRecord{Task: r.Task, Place: r.Place, Role: r.Role, Claim: r.Claim, Entry: r.Entry, Result: ResultStopped,
		Generation: r.Generation})
}

func unchanged(at core.Time, s State) step {
	return step{NewSettle(at), s, nil}
}

func settleSequences() []sequence {
	reviewing := atReviewing(DecisionApproved, "h2")
	testerLeft, reviewerStands := openRun(3, 3, Tester, cTester, 1), openRun(3, 4, Reviewer, cReviewer, 1)
	leftAndStanding := with(reviewing, func(s *State) { s.OpenRuns = []OpenRun{testerLeft, reviewerStands} })

	stepOf := func(claim string) []LineStep {
		return []LineStep{{Phase: Implementing, Role: Implementer, Claim: claim, Implements: true}}
	}
	standings := with(reviewing, func(s *State) {
		s.Tasks[0].Wait = WaitAttestation
		s.Tasks[0].Needs = []string{"b"}
		s.Tasks = append(s.Tasks,
			Task{ID: "b", Line: stepOf("LEG-7/impl-b"), At: 1, State: TaskAwaitingChildren},
			Task{ID: "h", Line: stepOf("LEG-7/impl-h"), At: 1, State: TaskRunning})
		s.ChildrenWait = ChildrenWait{Owner: "b", Start: Implementing, Since: 200, Children: []string{"LEG-8"}}
		s.OpenRuns = []OpenRun{reviewerStands, {Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: "LEG-7/impl-b", Entry: 2},
			{Generation: 3, Task: "h", Place: 1, Role: Implementer, Claim: "LEG-7/impl-h", Entry: 3}}
	})

	movedBack := with(afterTesterPass(), func(s *State) {
		s.Tasks[0].At = 2
		s.OpenRuns = []OpenRun{reviewerStands}
	})

	earlier, uncountedLeft, uncountedStands := openRun(2, 4, Reviewer, cReviewer, 0), openRun(3, 3, Tester, "", 0), openRun(3, 4, Reviewer, "", 0)
	priorAndUncounted := with(reviewing, func(s *State) { s.OpenRuns = []OpenRun{earlier, uncountedLeft, uncountedStands} })

	earlierRetro := OpenRun{Generation: 2, Task: "a", Role: Implementer, Claim: cImplementer, Entry: 1, RetroOpen: true}
	ownRetro := OpenRun{Generation: 3, Task: "a", Role: Implementer, Claim: cImplementer, Entry: 2, RetroOpen: true}
	endedRetro := OpenRun{Generation: 3, Task: "a", Role: Implementer, Claim: cImplementer, Entry: 3}
	retros := with(reviewing, func(s *State) { s.OpenRuns = []OpenRun{earlierRetro, ownRetro, endedRetro} })

	cReviewed := Row{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Commit: "c1", Summary: "reviewed", Record: "rec-c-review",
		Version: 1, Report: reviewBody, Session: "s-reviewer", Completed: 200, Decision: ReviewDecision{State: DecisionApproved, Head: "c1"}}
	cRun := OpenRun{Generation: 3, Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1}
	gated := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
		Tasks: []Task{{ID: "c", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}, At: 1,
			State: TaskRunning, Wait: WaitAttestation, PullState: PullRequestOpen, PullHead: "c1"}},
		Runs:     []Run{{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true}},
		Rows:     []Row{cReviewed},
		OpenRuns: []OpenRun{cRun},
	}

	carried := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 100,
		Tasks: []Task{{ID: "c", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskRunning,
			Wait: WaitJoin, JoinAttempt: 2}}}
	readmitted := with(carried, func(s *State) {
		s.Runs = []Run{{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, Given: true}}
		s.Rows = []Row{{Task: "c", Place: 1, Role: Tester, Claim: cTester, Session: "s-tester"}}
	})
	joined := with(readmitted, func(s *State) {
		s.Tasks[0].Wait = ""
		s.LastEffect = 1
	})

	carriedImplementation := with(carried, func(s *State) {
		s.Attests = true
		s.Tasks[0].Line = []LineStep{{Phase: Implementing, Role: Implementer, Implements: true}}
		s.Tasks[0].Needs = []string{"a"}
		s.Tasks[0].JoinedHead = "old-head"
		s.Tasks = append(s.Tasks, Task{ID: "a", State: TaskDone, PassedHead: "head-a"})
	})
	startedImplementation := with(carriedImplementation, func(s *State) {
		s.Tasks[0].Wait, s.Tasks[0].JoinedHead = "", ""
		s.Tasks[0].JoinedInputs = []Input{{Key: "a", Head: "head-a"}}
		s.LastEffect = 1
	})
	regressedInputs := with(carriedImplementation, func(s *State) { s.Tasks[1].State = TaskRunning })
	waitingForInputs := with(regressedInputs, func(s *State) {
		s.Tasks[0].At, s.Tasks[0].Wait = 0, ""
	})

	boundWaiting := with(reviewing, func(s *State) {
		s.Tasks[0].State = TaskAwaitingChildren
		s.ChildrenWait = ChildrenWait{Owner: "a", Start: Reviewing, Since: 200, Children: []string{"LEG-8", "LEG-9"}}
		s.Beneath = []string{"LEG-9"}
		s.OpenChildren = []OpenChild{{Key: "LEG-8", Status: "todo"}}
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "x1", Repo: "o/r", Number: 9, Task: "x"}}
	})
	boundLingering := with(leftAndStanding, func(s *State) {
		s.Lingers = true
		s.Tasks = append(s.Tasks, carried.Tasks[0])
	})

	bRun := OpenRun{Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: "LEG-7/impl-b", Entry: 2}
	twoStanding := with(reviewing, func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "b", Line: stepOf("LEG-7/impl-b"), At: 1, State: TaskRunning})
		s.OpenRuns = []OpenRun{reviewerStands, bRun}
	})
	earlierRetroAt5 := OpenRun{Generation: 2, Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 1, RetroOpen: true}
	retroRestarts := with(reviewing, func(s *State) { s.OpenRuns = []OpenRun{earlierRetroAt5, ownRetro} })

	lingering := with(reviewing, func(s *State) {
		s.Lingers = true
		s.OpenRuns = []OpenRun{ownRetro, reviewerStands}
	})
	mergerRun := openRun(3, 6, Merger, cMerger, 1)
	merging := with(reviewing, func(s *State) {
		s.Tasks[0].At = 6
		s.Lingers = true
		s.OpenRuns = []OpenRun{mergerRun}
	})
	mergeLost := with(merging, func(s *State) { s.MergeCannotLand = true })
	notLingering := with(mergeLost, func(s *State) { s.Lingers = false })
	owedStands := with(afterTesterPass(), func(s *State) { s.OpenRuns = []OpenRun{reviewerStands} })
	owedLingering := with(owedStands, func(s *State) { s.Lingers = true })
	owedEnded := func(start State) State {
		return with(start, func(s *State) {
			s.Owed, s.OpenRuns = nil, nil
			s.LastEffect = 6
		})
	}
	owedEndEffects := []Effect{mootStep(5, reviewerSubject, 1, core.RunEnd), stoppedEnd(6, reviewerStands)}

	return []sequence{
		{
			name: "a settle ends, stopped, the issue's own open run its task left, and keeps open the run its task stands in",
			control: "the end rule is never read, so no open run ends; or the run the task stands in ends too; or an ended run stays in " +
				"OpenRuns, so a second settle ends it again",
			start: leftAndStanding,
			steps: []step{
				{NewSettle(300), with(leftAndStanding, func(s *State) {
					s.OpenRuns = []OpenRun{reviewerStands}
					s.LastEffect = 1
				}), []Effect{stoppedEnd(1, testerLeft)}},
				unchanged(400, with(leftAndStanding, func(s *State) {
					s.OpenRuns = []OpenRun{reviewerStands}
					s.LastEffect = 1
				})),
			},
		},
		{
			name:    "a task whose step waits or that awaits its children stands in no step, so its run ends; a running task with no wait keeps its run",
			control: "a waiting step or a task awaiting children keeps its run; or a running task with no wait loses its run",
			start:   standings,
			steps: []step{
				{NewSettle(300), with(standings, func(s *State) {
					s.OpenRuns = s.OpenRuns[2:]
					s.LastEffect = 2
				}), []Effect{stoppedEnd(1, reviewerStands), stoppedEnd(2, standings.OpenRuns[1])}},
			},
		},
		{
			name:    "the end of a run withdraws, as run end, the task still owed for it, before the run's end",
			control: "the end of a run leaves the task owed for it open; or withdraws it by another word; or after the run's end",
			start:   movedBack,
			steps: []step{
				{NewSettle(300), with(movedBack, func(s *State) {
					s.Owed, s.OpenRuns = nil, nil
					s.LastEffect = 6
				}), []Effect{mootStep(5, reviewerSubject, 1, core.RunEnd), stoppedEnd(6, reviewerStands)}},
			},
		},
		{
			name: "a settle ends the issue's own run of an earlier generation at the place its task stands, and a run the boot counted that its " +
				"task left; a run the boot counted where its task stands stays open",
			control: "a run of an earlier generation is read on the issue's own generation; or a run no start counted is never ended",
			start:   priorAndUncounted,
			steps: []step{
				{NewSettle(300), with(priorAndUncounted, func(s *State) {
					s.OpenRuns = []OpenRun{uncountedStands}
					s.LastEffect = 2
				}), []Effect{stoppedEnd(1, earlier), stoppedEnd(2, uncountedLeft)}},
			},
		},
		{
			name:    "an open retro of no phase keeps its run open, of an earlier generation or the issue's own; a retro whose own ended does not",
			control: "an open retro of no phase is never read, so its run ends",
			start:   retros,
			steps: []step{
				{NewSettle(300), with(retros, func(s *State) {
					s.OpenRuns = []OpenRun{earlierRetro, ownRetro}
					s.LastEffect = 1
				}), []Effect{stoppedEnd(1, endedRetro)}},
			},
		},
		{
			name: "a run the attestation settle's move ends in the same settle keeps that move's end, and is not ended again",
			control: "the run end never reads the ends this step already wrote, so the run a move ended passed is ended a second time, " +
				"stopped; or that run stays in OpenRuns",
			start: gated,
			steps: []step{
				{NewSettle(300), with(gated, func(s *State) {
					s.Tasks[0].State, s.Tasks[0].Wait = TaskDone, ""
					s.OpenRuns = nil
					s.LastEffect = 2
				}), []Effect{
					finished(1, "c", 1, Reviewer, Reviewing, "reviewed", ""),
					stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Result: ResultPassed,
						Record: "rec-c-review", Commit: "c1"}),
				}},
			},
		},
		{
			name:    "a settle starts a re-admitted task with a carried wait once, keeping its attempt and saved start",
			control: "the carried start is never made, raises the attempt, writes over the saved start, or starts again on the next settle",
			start:   readmitted,
			steps: []step{
				{NewSettle(300), joined, []Effect{{ID: 1, Kind: EffectStartCarriedTask, CarriedTask: "c"}}},
				unchanged(400, joined),
			},
		},
		{
			name:    "a carried implementation task starts from its input revision without branch preparation",
			control: "a legacy wait without a pending operation never starts, or leaves an old joined head",
			start:   carriedImplementation,
			steps: []step{
				{NewSettle(300), startedImplementation, []Effect{{ID: 1, Kind: EffectStartCarriedTask, CarriedTask: "c"}}},
				unchanged(400, startedImplementation),
			},
		},
		{
			name:    "a carried implementation task with regressed inputs returns to no act",
			control: "a legacy wait starts even though an input has gone back to work",
			start:   regressedInputs,
			steps:   []step{{NewSettle(300), waitingForInputs, nil}, unchanged(400, waitingForInputs)},
		},
		{
			name:    "a settle does not start a carried task while the issue waits on its open children",
			control: "the carried start reads no children wait",
			start:   with(carried, func(s *State) { s.Tasks[0].AgentHeldByChildren = true }),
			steps:   []step{unchanged(300, with(carried, func(s *State) { s.Tasks[0].AgentHeldByChildren = true }))},
		},
		{
			name:    "a settle does not start a carried task in a tree that lingers",
			control: "the carried start reads no linger",
			start:   with(carried, func(s *State) { s.Lingers = true }),
			steps:   []step{unchanged(300, with(carried, func(s *State) { s.Lingers = true }))},
		},
		{
			name:    "a settle does not start a carried task whose join a staged Dispatch import holds",
			control: "the carried start reads no staged import",
			start:   with(carried, func(s *State) { s.DispatchOwnsJoinStarts = true }),
			steps:   []step{unchanged(300, with(carried, func(s *State) { s.DispatchOwnsJoinStarts = true }))},
		},
		{
			name:    "a settle leaves the issue's wait on its children before a review and its tree's facts unchanged",
			control: "a settle ends the wait on the children or writes a fact of another issue",
			start:   boundWaiting,
			steps:   []step{unchanged(300, boundWaiting)},
		},
		{
			name:    "a settle of a lingering tree's member ends its own runs, including its standing run, without starting its carried task",
			control: "the run end reads no linger, keeping the run the task stands in; or a lingering tree's carried task starts",
			start:   boundLingering,
			steps: []step{
				{NewSettle(300), with(boundLingering, func(s *State) {
					s.OpenRuns = nil
					s.LastEffect = 2
				}), []Effect{stoppedEnd(1, testerLeft), stoppedEnd(2, reviewerStands)}},
			},
		},
		{
			name: "a settle before a start ends the open run of the place starting again, though its task stands in it, and leaves " +
				"the issue's other runs",
			control: "the place starting again is never read, so the run its task stands in stays; or every run of the task ends",
			start:   twoStanding,
			steps: []step{{NewSettleStartAgain(300, "a", 4, 0, ""), with(twoStanding, func(s *State) {
				s.OpenRuns = []OpenRun{bRun}
				s.LastEffect = 1
			}), []Effect{stoppedEnd(1, reviewerStands)}}},
		},
		{
			name:    "with no place starting again, or one no open run stands at, a settle ends no run its task stands in",
			control: "a settle with no place starting again ends a standing run; or a place starting again ends a run at another place",
			start:   twoStanding,
			steps:   []step{unchanged(300, twoStanding), unchangedBy(NewSettleStartAgain(310, "a", 3, 0, ""), twoStanding)},
		},
		{
			name: "a place starting again ends its runs whatever their generation, and though their retro of no phase is open; " +
				"a place the line does not hold starts again at place 0",
			control: "the open retro of no phase is read before the place starting again, so its run stays; or the place starting " +
				"again is read on the issue's generation alone",
			start: retroRestarts,
			steps: []step{
				{NewSettleStartAgain(300, "a", 5, 0, ""), with(retroRestarts, func(s *State) {
					s.OpenRuns = []OpenRun{ownRetro}
					s.LastEffect = 1
				}), []Effect{stoppedEnd(1, earlierRetroAt5)}},
				{NewSettleStartAgain(310, "a", 0, 0, ""), with(retroRestarts, func(s *State) {
					s.OpenRuns = nil
					s.LastEffect = 2
				}), []Effect{stoppedEnd(2, ownRetro)}},
			},
		},
		{
			name:    "a settle before a start does not start a carried task",
			control: "the settle before a start runs the carried-start pass",
			start:   carried,
			steps:   []step{unchangedBy(NewSettleStartAgain(300, "a", 5, 0, ""), carried)},
		},
		{
			name:    "while the issue's tree lingers, the issue's own run its task stands in ends, and an open retro of no phase stays",
			control: "the linger is never read, so the standing run stays; or the linger is read before the open retro of no phase",
			start:   lingering,
			steps: []step{{NewSettle(300), with(lingering, func(s *State) {
				s.OpenRuns = []OpenRun{ownRetro}
				s.LastEffect = 1
			}), []Effect{stoppedEnd(1, reviewerStands)}}},
		},
		{
			name:    "while the tree lingers, the run of the issue's merge stays where that merge can still land",
			control: "the linger ends a merge's run whether its merge can land or not",
			start:   merging,
			steps:   []step{unchanged(300, merging)},
		},
		{
			name:    "while the tree lingers, the run of the issue's merge ends where that merge can no longer land",
			control: "a merge that can no longer land keeps its run in a lingering tree",
			start:   mergeLost,
			steps: []step{{NewSettle(300), with(mergeLost, func(s *State) {
				s.OpenRuns = nil
				s.LastEffect = 1
			}), []Effect{stoppedEnd(1, mergerRun)}}},
		},
		{
			name:    "the linger clause ends nothing where the tree does not linger, a merge that cannot land among it",
			control: "the run end reads MergeCannotLand without the linger",
			start:   notLingering,
			steps:   []step{unchanged(300, notLingering)},
		},
		{
			name:    "the place starting again ends its run whose task is still owed, withdrawing that task as run end first",
			control: "a run the place starting again ends keeps its owed task's obligation open",
			start:   owedStands,
			steps:   []step{{NewSettleStartAgain(300, "a", 4, 0, ""), owedEnded(owedStands), owedEndEffects}},
		},
		{
			name: "a relaunch's settle (the engine's startAgainAt) ends the run it starts again at that run's own entry and role, " +
				"and keeps the task owed for it: the new run carries that entry (the rule LEGION accepted at 2026-12-17T02:45Z)",
			control: "the relaunch's settle withdraws the run's owed task as run end, the lost start",
			start:   owedStands,
			steps: []step{{NewSettleStartAgain(300, "a", 4, 1, Reviewer), with(owedStands, func(s *State) {
				s.OpenRuns = nil
				s.LastEffect = 5
			}), []Effect{stoppedEnd(5, reviewerStands)}}},
		},
		{
			name:    "a relaunch's settle that names another role than the run's withdraws the run's owed task as run end first",
			control: "the relaunch's settle keeps an owed task of a run it does not start again",
			start:   owedStands,
			steps:   []step{{NewSettleStartAgain(300, "a", 4, 1, Tester), owedEnded(owedStands), owedEndEffects}},
		},
		{
			name:    "the linger ends the issue's run whose task is still owed, withdrawing that task as run end first",
			control: "a run the linger ends keeps its owed task's obligation open",
			start:   owedLingering,
			steps:   []step{{NewSettle(300), owedEnded(owedLingering), owedEndEffects}},
		},
	}
}

func TestSettleResumesALegacyAttesterWaitOnceItsInputsAreReady(t *testing.T) {
	t.Parallel()
	s := State{Attests: true, Tasks: []Task{
		{ID: "a", State: TaskRunning, Line: []LineStep{{Phase: Implementing, Implements: true}}},
		{ID: "c", State: TaskRunning, At: 1, Wait: WaitJoin, JoinAttempt: 4, Needs: []string{"a"},
			Line: []LineStep{{Phase: Testing, Role: Tester, Attests: true, Claim: cTester}}, AgentHeldByChildren: true},
	}}
	checkWait := func(s State, effects []Effect) {
		t.Helper()
		c := s.Tasks[1]
		if c.At != 1 || c.Wait != WaitJoin || c.JoinAttempt != 4 || len(effects) != 0 {
			t.Fatalf("unavailable task = %+v with %v; want its existing wait at step 1, attempt 4, and no work", c, effects)
		}
	}
	s, effects := Step(s, NewSettle(100))
	checkWait(s, effects)
	s.Tasks[1].AgentHeldByChildren = false
	s, effects = Step(s, NewSettle(200))
	checkWait(s, effects)
	s.Tasks[0].State, s.Tasks[0].PassedHead = TaskDone, "head-a"
	s, effects = Step(s, NewSettle(300))
	c := s.Tasks[1]
	if c.At != 1 || c.Wait != "" || c.JoinAttempt != 4 || !slices.Equal(c.JoinedInputs, []Input{{Key: "a", Head: "head-a"}}) {
		t.Errorf("recovered task = %+v; want step 1 at attempt 4 with pinned head-a and no wait", c)
	}
	if len(effects) != 1 || effects[0].ID != 1 || effects[0].Kind != EffectStartCarriedTask || effects[0].CarriedTask != "c" {
		t.Errorf("recovery effects = %+v; want one launch of c and no branch preparation", effects)
	}
}
