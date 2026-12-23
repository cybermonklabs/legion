package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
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

// A settle decides the loaded issue's own runs, retro and joins, and never another issue's: each run
// it ends is one OpenRuns holds, each task an effect of it names is one of the issue's own, each
// obligation it opens, closes or withdraws is the issue's, it adds no run to OpenRuns, and the facts
// it reads of the other issues of the tree (the issues beneath, the resting roots, the open
// children, the linked pull requests, the tree's linger, its wait and whether its linger leaves the
// issue's merge a way to land) come out as they went in. The end of another member's run at a
// linger, another issue's join and the release of a parent above the issue stay the engine's. This
// walks every settle, and every settle before a start, of every settle case, as the core answers it.
func TestSettleTouchesOnlyTheLoadedIssuesOwnObjects(t *testing.T) {
	t.Parallel()
	settles := 0
	for _, c := range settleSequences() {
		s := c.start
		for i, st := range c.steps {
			next, effects := Step(s, st.event)
			if st.event.Kind == EventSettle || st.event.Kind == EventSettleStart {
				settles++
				for _, fault := range ownObjectFaults(s, next, effects) {
					t.Errorf("%s, event %d: %s", c.name, i+1, fault)
				}
			}
			s = next
		}
	}
	if settles == 0 {
		t.Fatal("no settle was walked, so no bound was checked")
	}
}

// ownObjectFaults is each way next and effects, a settle's answer to s, reach past s's issue's own
// objects.
func ownObjectFaults(s, next State, effects []Effect) []string {
	var faults []string
	own := func(task string) bool { _, ok := taskIndex(s.Tasks, task); return ok }
	ownSubject := func(subject string) bool {
		return strings.HasPrefix(subject, s.Issue+"/")
	}
	for _, e := range effects {
		var task string
		switch e.Kind {
		case EffectEndStep:
			task = e.Step.Task
			if e.Step.Generation != 0 && !slices.ContainsFunc(s.OpenRuns, func(r OpenRun) bool {
				return r.Generation == e.Step.Generation && r.Task == e.Step.Task && r.Place == e.Step.Place && r.Role == e.Step.Role &&
					r.Claim == e.Step.Claim && r.Entry == e.Step.Entry
			}) {
				faults = append(faults, "it ended a run OpenRuns does not hold: "+encoded(e.Step))
			}
		case EffectStartCarriedTask:
			task = e.CarriedTask
		case EffectOweTask, EffectOweEntry, EffectAwaitAgent, EffectAwaitChildren:
			task = e.Owe.Task
		case EffectNotice:
			task = e.Notice.Task
		case EffectTell:
			task = e.Tell.Task
		case EffectReadInputs:
			task = e.Inputs.Task
		case EffectTakeMerge:
			task = e.Step.Task
		case EffectOpen:
			if !ownSubject(e.Open.Subject) {
				faults = append(faults, "it opened an obligation of another issue: "+e.Open.Subject)
			}
			continue
		case EffectClose:
			if !ownSubject(e.Close.Subject) {
				faults = append(faults, "it closed an obligation of another issue: "+e.Close.Subject)
			}
			continue
		case EffectMoot:
			if !ownSubject(e.Moot.Subject) {
				faults = append(faults, "it withdrew an obligation of another issue: "+e.Moot.Subject)
			}
			continue
		default:
			faults = append(faults, "it emitted "+string(e.Kind)+", which no settle pass emits")
			continue
		}
		if !own(task) {
			faults = append(faults, "its "+string(e.Kind)+" names task "+task+", which is no task of "+s.Issue)
		}
	}
	for _, r := range next.OpenRuns {
		if !slices.Contains(s.OpenRuns, r) {
			faults = append(faults, "it added a run to OpenRuns: "+encoded(r))
		}
	}
	for _, f := range []struct {
		name      string
		was, next any
	}{
		{"Issue", s.Issue, next.Issue}, {"Tree", s.Tree, next.Tree}, {"Generation", s.Generation, next.Generation},
		{"Beneath", s.Beneath, next.Beneath}, {"Resting", s.Resting, next.Resting}, {"OpenChildren", s.OpenChildren, next.OpenChildren},
		{"Linked", s.Linked, next.Linked}, {"Lingers", s.Lingers, next.Lingers}, {"TreeWaits", s.TreeWaits, next.TreeWaits},
		{"Receipts", s.Receipts, next.Receipts}, {"MergeCannotLand", s.MergeCannotLand, next.MergeCannotLand},
	} {
		if !reflect.DeepEqual(f.was, f.next) {
			faults = append(faults, "it changed "+f.name+", a fact of the tree's other issues")
		}
	}
	return faults
}

func openRun(generation, place int64, role, claim string, entry int64) OpenRun {
	return OpenRun{Generation: generation, Task: "a", Place: place, Role: role, Claim: claim, Entry: entry}
}

// stoppedEnd is the end, stopped, a settle gives the open run r.
func stoppedEnd(id core.EffectID, r OpenRun) Effect {
	return stepEnd(id, StepRecord{Task: r.Task, Place: r.Place, Role: r.Role, Claim: r.Claim, Entry: r.Entry, Result: ResultStopped,
		Generation: r.Generation})
}

// unchanged is the step of a settle that finds nothing to settle in s.
func unchanged(at core.Time, s State) step {
	return step{NewSettle(at), s, nil}
}

func settleSequences() []sequence {
	reviewing := atReviewing(DecisionApproved, "h2")
	testerLeft, reviewerStands := openRun(3, 3, Tester, cTester, 1), openRun(3, 4, Reviewer, cReviewer, 1)
	leftAndStanding := with(reviewing, func(s *State) { s.OpenRuns = []OpenRun{testerLeft, reviewerStands} })

	// standings is LEG-7 with three tasks, each with an open run at its place: a waits for
	// attestation, b is held for its children, and h is held for its worker's failed claim.
	stepOf := func(claim string) []LineStep {
		return []LineStep{{Phase: Implementing, Role: Implementer, Claim: claim, Implements: true}}
	}
	standings := with(reviewing, func(s *State) {
		s.Tasks[0].Wait = WaitAttestation
		s.Tasks = append(s.Tasks,
			Task{ID: "b", Line: stepOf("LEG-7/impl-b"), At: 1, State: TaskHeldForChildren},
			Task{ID: "h", Line: stepOf("LEG-7/impl-h"), At: 1, State: TaskHeld})
		s.OpenRuns = []OpenRun{reviewerStands, {Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: "LEG-7/impl-b", Entry: 2},
			{Generation: 3, Task: "h", Place: 1, Role: Implementer, Claim: "LEG-7/impl-h", Entry: 3}}
	})

	// movedBack is the reviewer's task owed, and its run open, after a fact of the engine moved the
	// task back to its implementation step.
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

	// gated is LEG-7 on an attesting plan whose task c waits for attestation at its review step, which
	// the reviewer approved at the head c's pull request stands at, its run still open.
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

	// held is task a held before its retro for an issue beneath it, which has since left the
	// workflow: the owner was told that hold in this run of the retro.
	held := with(reviewing, func(s *State) {
		s.Applied = []Applied{{Key: "reviewer", Report: reviewBody}}
		s.Rows[3] = reviewedRow(DecisionApproved, "h2")
		s.MovedAt = 200
		s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].RetroHeldTold = 5, TaskHeldForChildren, []string{signOffChildInWorkflow}
		s.LastEffect = 3
	})
	released := with(held, func(s *State) {
		s.MovedAt = 300
		s.Tasks[0].State, s.Tasks[0].RetroHeldTold = TaskRunning, nil
		s.Runs = append(s.Runs, run(5, Implementer, cImplementer, 2))
		s.Owed = []Owed{{Effect: 4, Claim: cImplementer, Task: "a", Place: 5, Role: Implementer, Entry: 2}}
		s.LastEffect = 5
	})
	childOpen := with(held, openChildren(OpenChild{Key: "LEG-8", Status: "todo"}))
	childOpenTold := with(childOpen, func(s *State) {
		s.Tasks[0].RetroHeldTold = []string{signOffChildInWorkflow, signOffChildOpen}
		s.LastEffect = 4
	})
	besideMerge := with(held, func(s *State) { s.Tasks[0].Line = slices.Delete(slices.Clone(s.Tasks[0].Line), 4, 5) })
	mergeReleased := with(besideMerge, func(s *State) {
		s.MovedAt = 300
		s.Tasks[0].State, s.Tasks[0].RetroHeldTold = TaskRunning, nil
		s.Runs = append(s.Runs, run(5, Merger, cMerger, 1))
		s.Owed = []Owed{{Effect: 4, Claim: cMerger, Task: "a", Place: 5, Role: Merger, Entry: 1}}
		s.LastEffect = 5
	})

	carried := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MovedAt: 100,
		Tasks: []Task{{ID: "c", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskRunning,
			Wait: WaitJoin, JoinAttempt: 2}}}
	joined := with(carried, func(s *State) {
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

	// boundHeld is a parent held before its retro for an issue beneath it, whose tree holds a root
	// resting on it, an open Dispatch child and a linked pull request of another issue's.
	boundHeld := with(held, func(s *State) {
		s.Tasks[0].RetroHeldTold = nil
		s.Beneath = []string{"LEG-9"}
		s.Resting = []RestingRoot{{Key: "LEG-20", Steps: []string{"spec"}, Phase: Implementing}}
		s.OpenChildren = []OpenChild{{Key: "LEG-8", Status: "todo"}}
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "x1", Repo: "o/r", Number: 9, Task: "x"}}
	})
	// boundLingering is a member of a lingering tree with an open run its task left, an open run it
	// stands in, and a task whose join wait a re-admission carried.
	boundLingering := with(leftAndStanding, func(s *State) {
		s.Lingers = true
		s.Tasks = append(s.Tasks, carried.Tasks[0])
	})

	// twoStanding is task a at its review step and task b at its implementation step, each standing
	// in an open run of its own.
	bRun := OpenRun{Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: "LEG-7/impl-b", Entry: 2}
	twoStanding := with(reviewing, func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "b", Line: stepOf("LEG-7/impl-b"), At: 1, State: TaskRunning})
		s.OpenRuns = []OpenRun{reviewerStands, bRun}
	})
	// retroRestarts is task a at its review step with an open retro of no phase of an earlier
	// generation at its retro's place, 5, and one of its own at no place of its line, 0.
	earlierRetroAt5 := OpenRun{Generation: 2, Task: "a", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 1, RetroOpen: true}
	retroRestarts := with(reviewing, func(s *State) { s.OpenRuns = []OpenRun{earlierRetroAt5, ownRetro} })
	heldAndCarried := with(held, func(s *State) { s.Tasks = append(s.Tasks, carried.Tasks[0]) })

	lingering := with(reviewing, func(s *State) {
		s.Lingers = true
		s.OpenRuns = []OpenRun{ownRetro, reviewerStands}
	})
	// merging is task a at its merge, place 6, standing in the merger's open run, its tree lingering.
	mergerRun := openRun(3, 6, Merger, cMerger, 1)
	merging := with(reviewing, func(s *State) {
		s.Tasks[0].At = 6
		s.Lingers = true
		s.OpenRuns = []OpenRun{mergerRun}
	})
	mergeLost := with(merging, func(s *State) { s.MergeCannotLand = true })
	notLingering := with(mergeLost, func(s *State) { s.Lingers = false })
	// owedStands is the reviewer's task owed, its run open and its task standing in it.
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
			name:    "a task whose step waits, or that is held for its children, stands in no step, so its run ends; a task held for another cause keeps its run",
			control: "a task that waits reads as standing at its place; or a task held for its children keeps its run; or a task held for its claim's failure loses its run",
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
					s.Tasks[0].State, s.Tasks[0].Wait = TaskPassed, ""
					s.OpenRuns = nil
					s.LastEffect = 3
				}), []Effect{
					finished(1, "c", 1, Reviewer, Reviewing, "reviewed", ""),
					stepEnd(2, StepRecord{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1, Result: ResultPassed,
						Record: "rec-c-review", Commit: "c1"}),
					// The settle repeats its pass until a pass changes nothing: the next pass's finish asks the
					// ancestry read of c, which the move made passed.
					{ID: 3, Kind: EffectReadInputs, Inputs: ReadInputs{Task: "c", Position: 1, Entry: 1}},
				}},
			},
		},
		{
			name: "a settle enters the retro of the issue's own task held for its children once nothing holds it, carrying the report of " +
				"its last step, and a second settle enters nothing",
			control: "the settle never releases the held retro; or the release carries no report of the last step; or it keeps the holds " +
				"told of the run it ended; or it leaves MovedAt; or a second settle owes the retro again",
			start: held,
			steps: []step{
				{NewSettle(300), released, []Effect{
					{ID: 4, Kind: EffectOweTask, Owe: Owe{Claim: cImplementer, Role: Implementer, Task: "a", Place: 5, Phase: Retro, Entry: 2,
						Report: reviewHandoff()}},
					openStep(5, "LEG-7/a/5/implementer/2", 4),
				}},
				unchanged(400, released),
			},
		},
		{
			name:    "a hold that still holds the retro is told once at a settle, which releases nothing",
			control: "a settle reads no hold and releases the retro under an open child; or it tells the hold at every settle",
			start:   childOpen,
			steps: []step{
				{NewSettle(300), childOpenTold, []Effect{{ID: 4, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeRetroHeld, Task: "a",
					Place: 5, Role: Implementer, Phase: Retro, Why: heldNoticeWords("these Dispatch children of it are open: LEG-8 (todo)",
						"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. "+
							"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, once it has the legion label, and its own architect or a person moves it. "+
							"A child that runs as a tree of its own is moved by its own architect or a person.", true)}}}},
				unchanged(400, childOpenTold),
			},
		},
		{
			name:    "on the line of the retro beside the merge, a settle that finds nothing holding the held task enters its merge, owing the merger",
			control: "the release reads a retro place alone",
			start:   besideMerge,
			steps: []step{
				{NewSettle(300), mergeReleased, []Effect{
					{ID: 4, Kind: EffectOweTask, Owe: Owe{Claim: cMerger, Role: Merger, Task: "a", Place: 5, Phase: Merging, Entry: 1,
						Report: reviewHandoff()}},
					openStep(5, "LEG-7/a/5/merger/1", 4),
				}},
			},
		},
		{
			name:    "a settle releases no held retro while the tree lingers",
			control: "the release reads no linger",
			start:   with(held, func(s *State) { s.Lingers = true }),
			steps:   []step{unchanged(300, with(held, func(s *State) { s.Lingers = true }))},
		},
		{
			name:    "a settle releases no held retro while the tree waits to run",
			control: "the release reads no wait of the tree",
			start:   with(held, func(s *State) { s.TreeWaits = true }),
			steps:   []step{unchanged(300, with(held, func(s *State) { s.TreeWaits = true }))},
		},
		{
			name:    "a settle releases no held retro of an issue out of the workflow",
			control: "the release reads no exit from the workflow",
			start:   with(held, func(s *State) { s.OutOfWorkflow = true }),
			steps:   []step{unchanged(300, with(held, func(s *State) { s.OutOfWorkflow = true }))},
		},
		{
			name:    "a settle starts a carried non-implementing task without changing its attempt, once",
			control: "the carried start is never made, raises the attempt, or starts again on the next settle",
			start:   carried,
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
			name:    "a settle joins nothing where the issue's wait on its open children holds the task's start",
			control: "the join reads no children wait",
			start:   with(carried, func(s *State) { s.Tasks[0].AgentHeldByChildren = true }),
			steps:   []step{unchanged(300, with(carried, func(s *State) { s.Tasks[0].AgentHeldByChildren = true }))},
		},
		{
			name:    "a settle joins nothing in a tree that lingers",
			control: "the join reads no linger",
			start:   with(carried, func(s *State) { s.Lingers = true }),
			steps:   []step{unchanged(300, with(carried, func(s *State) { s.Lingers = true }))},
		},
		{
			name: "a settle of a parent held for the issues beneath it tells its own hold, and changes none of the tree's other issues, " +
				"their links nor its own release",
			control: "a settle releases the parent past the issues beneath it; or it writes a fact of another issue",
			start:   boundHeld,
			steps: []step{
				{NewSettle(300), with(boundHeld, func(s *State) {
					s.Tasks[0].RetroHeldTold = []string{signOffChildInWorkflow}
					s.LastEffect = 4
				}), []Effect{{ID: 4, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeRetroHeld, Task: "a", Place: 5, Role: Implementer,
					Phase: Retro, Why: heldNoticeWords("these issues beneath it are still in the workflow: LEG-9",
						"A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each one to done, or end it.", true)}}}},
			},
		},
		{
			name: "a settle of a lingering tree's member ends its own runs, the run its task stands in among them, and makes no join: " +
				"the other members' runs and joins stay the engine's",
			control: "the run end reads no linger, keeping the run the task stands in; or a lingering tree's carried join is made",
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
			name:    "a settle before a start runs the run end alone: it releases no held retro and makes no carried join",
			control: "the settle before a start runs a settle's other passes",
			start:   heldAndCarried,
			steps:   []step{unchangedBy(NewSettleStartAgain(300, "a", 5, 0, ""), heldAndCarried)},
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
