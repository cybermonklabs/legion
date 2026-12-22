import Cores.Workflow.SignOffEvent

/-!
# The owner's sign-off event: table cases (INFRA-6532 S4)

Kernel-checked runs of `step s (NewSignOff t task)`, each matched to main's test of the same case
(`packages/daemon/internal/workflow/` on `origin/main`); the Go note lists them for LEGION's Slices worker. The issue is
`LEGION-208` as in main's tests. Unless the case says otherwise, task `a` stands at its owner's acceptance (place 3) of
the default steps' line (implementer, reviewer, the acceptance, retro, merge), not yet signed off, on a plan that does
not attest.

- `moves_to_retro` (`TestSignOffInAcceptingStartsRetro`, accepting_test.go:105): the sign-off moves `a` to its retro,
  owed to the implementer with the reviewer's report (word "review", version 1), writes the acceptance's row completed
  at the event's time, ends the acceptance's run, and tells the owner nothing.
- `named_moves_to_retro`: the same sign-off naming `a`.
- `repeat_refused` (`TestSignOffIsRefusedOutsideAccepting`, accepting_test.go:80): a second sign-off after the move is
  refused SIGNOFF_OUTSIDE_ACCEPTING, "LEGION-208 is in phase retro, not accepting", changing nothing but the counter.
- `outside_refused` (accepting_test.go:80): at the reviewer's step, SIGNOFF_OUTSIDE_ACCEPTING, "phase reviewing".
- `beneath_refused` (`TestSignOffIsRefusedWhileAnIssueBeneathIsInTheWorkflow`, accepted_parent_test.go:45):
  SIGNOFF_CHILD_IN_WORKFLOW naming LEGION-209 and LEGION-210, changing nothing.
- `resting_refused` (`TestRestingRootsHoldTheAncestorSignOff`, resting_roots_test.go:169):
  SIGNOFF_RESTING_ROOT_IN_WORKFLOW naming the resting root.
- `open_child_refused`, `open_child_back_none`: SIGNOFF_CHILD_OPEN asks the owner to sign off again after
  the included work finishes, regardless of the preceding phase.
- `waiting_refused` (`TestABackwardMoveAndASignOffOfAWaitingParentAreRefused`, awaiting_children_test.go:743):
  WAITING_ON_CHILDREN while the issue waits in awaiting_children on an open child.
- `two_at_acceptance` (`TestASignOffNamesItsTask`, sign_off_tasks_test.go:37): of a, b at their acceptance on
  `implementer acceptance:owner tester`, c implementing and d waiting, a sign-off naming no task is refused
  TASK_REQUIRED, naming c or z TASK_NOT_AT_PHASE, each in main's words; the sign-off of a moves a to its tester and
  leaves b.
- `one_of_two` (sign_off_tasks_test.go:117): with b at its implementer, a sign-off naming no task moves a.
- `before_reviewer` (`TestASignOffBeforeAnotherStepAcceptsNothing`, accepted_parent_test.go:197): an acceptance
  before a reviewer moves the task to its reviewer.
- `no_plan_refused`: a run with no plan rows, a sign-off naming a task: TASK_NOT_AT_PHASE in `intake.TaskOfNoPlan`'s
  words.
- `first_step_moves`: an acceptance that is the task's first step: the sign-off writes the acceptance's row and moves
  the task on to its retro with no report (Go's `signOff` has no early return, `acceptedReport` hands on none).
- `lingering_writes_row`: in a tree that lingers the sign-off writes the acceptance's row and moves nothing.
- `attesting_writes_row` (`TestStepSignOffEventMoves`, step_signoff_event_test.go:255): on an attesting plan, where
  `a` waits at its acceptance for its attestation on a line with no merge, the sign-off writes the row and the
  attestation settle of the same step (each round settles the sign-offs, then the attestations) moves `a` to its retro,
  owed to the implementer there, ending the acceptance's run passed and telling no notice; a `Settle` after it leaves
  `a` at its retro and tells no notice of the sign-off (`attesting_settle_silent`).
-/

namespace Workflow

namespace SignOffEventCases

open SignOffRules SignOffEvent

/-- Task `a` of `LEGION-208` at its acceptance, not yet signed off. -/
def accepting : State := { signedState with issue := "LEGION-208", rows := [reviewRow] }

def reviewHandoff : Handoff :=
  { word := "review", version := 1, role := Reviewer, session := "s-r", head := "h1", verdict := "",
    summary := "approved", body := "{\"head\":\"h1\"}", record := "rec-r" }

theorem moves_to_retro :
    let out := step accepting (NewSignOff 300 "")
    (out.1.tasks.getD 0 default).«at» = 4 ∧ (out.1.tasks.getD 0 default).state = TaskRunning ∧
    out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (out.2.getD 0 default).owe.role = Implementer ∧ (out.2.getD 0 default).owe.report = reviewHandoff ∧
    (out.2.getD 2 default).step.place = 3 ∧ (out.2.getD 2 default).step.result = ResultPassed ∧
    (rowAt out.1.rows "a" 3 Architect).completed = 300 := by
  decide +kernel

theorem named_moves_to_retro : step accepting (NewSignOff 300 "a") = step accepting (NewSignOff 300 "") := by
  decide +kernel

theorem repeat_refused :
    let out := (step accepting (NewSignOff 300 "")).1
    let again := step out (NewSignOff 400 "")
    again.1 = { out with lastEffect := out.lastEffect + 1 } ∧
    again.2.map (fun f => (f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(409, "SIGNOFF_OUTSIDE_ACCEPTING", "LEGION-208 is in phase retro, not accepting; this sign-off changed nothing")] := by
  decide +kernel

def atReviewer : State := { accepting with
  tasks := [{ (default : Task) with id := "a", «at» := 2, state := TaskRunning, line := defaultLine }] }

theorem outside_refused :
    let out := step atReviewer (NewSignOff 300 "")
    out.1 = { atReviewer with lastEffect := atReviewer.lastEffect + 1 } ∧
    out.2.map (fun f => (f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(409, "SIGNOFF_OUTSIDE_ACCEPTING",
        "LEGION-208 is in phase reviewing, not accepting; this sign-off changed nothing")] := by
  decide +kernel

/-- A saved wait at the default acceptance returns to review. -/
theorem back_reviewing :
    let t := accepting.tasks.getD 0 default
    (stepAt t (childrenReturnPlace t)).1.phase = Reviewing := by
  decide +kernel

def beneathTwo : State := { accepting with beneath := ["LEGION-209", "LEGION-210"] }

theorem beneath_refused :
    let out := step beneathTwo (NewSignOff 300 "")
    out.1 = { beneathTwo with lastEffect := beneathTwo.lastEffect + 1 } ∧
    out.2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [(signOffChildInWorkflow, signOffHoldWords signOffChildInWorkflow "LEGION-208" "LEGION-209, LEGION-210")] := by
  decide +kernel

def restingOne : State := { accepting with resting := [{ key := "LEGION-20", steps := ["spec"], phase := Implementing }] }

theorem resting_refused :
    let out := step restingOne (NewSignOff 300 "")
    out.1 = { restingOne with lastEffect := restingOne.lastEffect + 1 } ∧
    out.2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [(signOffRestingRoot, signOffHoldWords signOffRestingRoot "LEGION-208" (restingNames restingOne.resting))] := by
  decide +kernel

def openChild : State := { accepting with openChildren := [{ key := "LEGION-209", status := "todo", cycle := "" }] }

theorem open_child_refused :
    let out := step openChild (NewSignOff 300 "")
    out.1 = { openChild with lastEffect := openChild.lastEffect + 1 } ∧
    out.2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [(signOffChildOpen, signOffHoldWords signOffChildOpen "LEGION-208" "LEGION-209 (todo)")] := by
  decide +kernel

/-- Implementer, the owner's acceptance, retro, merge. -/
def shortLine : List LineStep :=
  [fixStep Implementing Implementer "i" true, fixStep Accepting Architect ownerClaim false true,
   fixStep Retro Implementer "i", fixStep Merging Merger "m"]

def openChildShort : State := { openChild with
  tasks := [{ (default : Task) with id := "a", «at» := 2, state := TaskRunning, line := shortLine }] }

/-- On implementer and acceptance a held acceptance goes back to the start it held, named by no step
(resting_roots_test.go:586). -/
theorem open_child_back_none :
    let out := step openChildShort (NewSignOff 300 "")
    out.1.tasks = openChildShort.tasks ∧
    out.2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [(signOffChildOpen, signOffHoldWords signOffChildOpen "LEGION-208" "LEGION-209 (todo)")] := by
  decide +kernel

/-- `a` waits in awaiting_children at its reviewer's step, holding that start, on an open child. -/
def waiting : State := { openChild with
  tasks := [{ (default : Task) with id := "a", «at» := 2, state := TaskAwaitingChildren, line := defaultLine }] }

theorem waiting_refused :
    let out := step waiting (NewSignOff 300 "")
    out.1 = { waiting with lastEffect := waiting.lastEffect + 1 } ∧
    out.2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [(waitingOnChildren, signOffWaitingWords "LEGION-208" (waiting.tasks.getD 0 default) waiting.openChildren)] := by
  decide +kernel

example :
    let e := NewSignOff 300 ""
    let live := { openChild with beneath := beneathTwo.beneath }
    let own := { live with pullRequest := { (default : PullRequest) with state := PullRequestMerged } }
    (signOffJudged { live with explicitPlan := true } "").1 = "" ∧
    (signOffJudged own "").1 = "" ∧
    (signOffJudged { own with pullRequest.mergedIntoIssueBase := true } "").1 = signOffChildInWorkflow ∧
    (signOffJudged { live with explicitPlan := true, resting := restingOne.resting } "").1 = signOffRestingRoot ∧
    (step { waiting with
      explicitPlan := true
      childrenWait := { (default : ChildrenWait) with owner := "a", start := Reviewing } } e).2.map (·.refuse.code) =
      [waitingOnChildren] := by
  decide +kernel

/-- `implementer acceptance:owner tester`. -/
def acceptTester : List LineStep :=
  [fixStep Implementing Implementer "i" true, fixStep Accepting Architect ownerClaim false true,
   fixStep Testing Tester "t"]

/-- Of sign_off_tasks_test.go:37: a and b at their acceptance, c implementing, d waiting for all three. -/
def twoAt : State := { accepting with
  tasks := [{ (default : Task) with id := "a", «at» := 2, state := TaskRunning, line := acceptTester },
            { (default : Task) with id := "b", «at» := 2, state := TaskRunning, line := acceptTester },
            { (default : Task) with id := "c", «at» := 1, state := TaskRunning, line := [fixStep Implementing Implementer "i3" true] },
            { (default : Task) with id := "d", «at» := 0, state := TaskRunning, line := [fixStep Reviewing Reviewer "r"],
                                    needs := ["a", "b", "c"] }],
  runs := [], rows := [] }

theorem two_at_acceptance :
    (step twoAt (NewSignOff 300 "")).2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [("TASK_REQUIRED", "tasks a, b of LEGION-208 each stand at accepting: name the task with task.")] ∧
    (step twoAt (NewSignOff 300 "c")).2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [("TASK_NOT_AT_PHASE", "task c of LEGION-208 stands at implementing, not at accepting.")] ∧
    (step twoAt (NewSignOff 300 "z")).2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [("TASK_NOT_AT_PHASE", "the plan of LEGION-208 holds no task z, so it stands at no accepting.")] ∧
    ((step twoAt (NewSignOff 300 "a")).1.tasks.map (fun t => (t.id, t.«at»))) = [("a", 3), ("b", 2), ("c", 1), ("d", 0)] := by
  decide +kernel

def oneOfTwo : State := { twoAt with
  tasks := [{ (default : Task) with id := "a", «at» := 2, state := TaskRunning, line := acceptTester },
            { (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := acceptTester }] }

theorem one_of_two :
    ((step oneOfTwo (NewSignOff 300 "")).1.tasks.map (fun t => (t.id, t.«at»))) = [("a", 3), ("b", 1)] := by
  decide +kernel

def beforeReviewer : State := { accepting with
  tasks := [{ (default : Task) with
              id := "a", «at» := 2, state := TaskRunning,
              line := [fixStep Implementing Implementer "i" true, fixStep Accepting Architect ownerClaim false true,
                       fixStep Reviewing Reviewer "r"] }],
  rows := [] }

theorem before_reviewer :
    let out := step beforeReviewer (NewSignOff 300 "")
    (out.1.tasks.getD 0 default).«at» = 3 ∧ (out.2.getD 0 default).owe.role = Reviewer := by
  decide +kernel

/-- A run with no plan rows: one task with no id, at the acceptance of the default steps. -/
def noPlan : State := { accepting with
  tasks := [{ (default : Task) with id := "", «at» := 3, state := TaskRunning, line := defaultLine }] }

theorem no_plan_refused :
    (step noPlan (NewSignOff 300 "a")).2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [("TASK_NOT_AT_PHASE",
        "LEGION-208 has no plan of tasks in Legion's record, so it has no task a; a call that names no task acts on LEGION-208 itself. This call changed nothing.")] := by
  decide +kernel

def firstStep : State := { accepting with
  tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := defaultLine.drop 2 }] }

theorem first_step_moves :
    let out := step firstStep (NewSignOff 300 "")
    (out.1.tasks.getD 0 default).«at» = 2 ∧ out.2.all (·.kind != EffectRefuse) = true ∧
    out.2.any (fun f => f.kind == EffectOweTask && f.owe.task == "a" && decide (f.owe.report = default)) = true := by
  decide +kernel

def lingering : State := { accepting with lingers := true }

theorem lingering_writes_row :
    let out := step lingering (NewSignOff 300 "")
    out.2 = [] ∧ out.1.tasks = lingering.tasks ∧ (rowAt out.1.rows "a" 3 Architect).completed = 300 := by
  decide +kernel

/-- On an attesting plan, `a` waits for attestation at its acceptance of a line with no merge (implementer, reviewer,
the acceptance, retro), so no merge gate holds its move. -/
def attesting : State := { accepting with
  attests := true,
  tasks := [{ (default : Task) with
              id := "a", «at» := 3, state := TaskRunning, wait := WaitAttestation, line := defaultLine.take 4 }] }

/-- The sign-off on an attesting plan with no merge: the sign-off pass of the step's settle moves `a` to its retro in
the same step (Go's `TestStepSignOffEventMoves`, core/workflow/step_signoff_event_test.go:255-277): the retro owed to
the implementer at 4 (phase retro, entry 1, the accepted step 2), its step opened under that owe's episode, the
acceptance's run ended passed, the row written; a settle after it changes nothing. -/
theorem attesting_writes_row :
    let out := step attesting (NewSignOff 300 "")
    out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (out.1.tasks.getD 0 default).«at» = 4 ∧ (out.1.tasks.getD 0 default).wait = "" ∧
    (out.2.getD 0 default).owe.role = Implementer ∧ (out.2.getD 0 default).owe.place = 4 ∧
    (out.2.getD 0 default).owe.phase = Retro ∧ (out.2.getD 0 default).owe.entry = 1 ∧
    (out.2.getD 0 default).owe.accepted = 2 ∧
    (out.2.getD 1 default).«open».kind = ObligationStep ∧
    (out.2.getD 1 default).«open».subject = "LEGION-208/a/4/implementer/1" ∧
    (out.2.getD 1 default).«open».episode = (out.2.getD 0 default).id ∧
    (out.2.getD 2 default).step.place = 3 ∧ (out.2.getD 2 default).step.result = ResultPassed ∧
    out.1.owed.map (fun o => (o.task, o.place, o.role)) = [("a", 4, Implementer)] ∧
    (rowAt out.1.rows "a" 3 Architect).completed = 300 ∧
    step out.1 (NewSettle 400) = (out.1, []) := by
  decide +kernel

/-- A `Settle` after the sign-off leaves the task at its retro and tells no phase-finished notice of the sign-off. -/
theorem attesting_settle_silent :
    let out := step (step attesting (NewSignOff 300 "")).1 (NewSettle 400)
    (out.1.tasks.getD 0 default).«at» = 4 ∧ out.2.all (·.kind != EffectNotice) = true := by
  decide +kernel

/-- info: 'Workflow.SignOffEventCases.moves_to_retro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves_to_retro
/-- info: 'Workflow.SignOffEventCases.named_moves_to_retro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms named_moves_to_retro
/-- info: 'Workflow.SignOffEventCases.repeat_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repeat_refused
/-- info: 'Workflow.SignOffEventCases.outside_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outside_refused
/-- info: 'Workflow.SignOffEventCases.back_reviewing' depends on axioms: [propext] -/
#guard_msgs in #print axioms back_reviewing
/-- info: 'Workflow.SignOffEventCases.beneath_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms beneath_refused
/-- info: 'Workflow.SignOffEventCases.resting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resting_refused
/-- info: 'Workflow.SignOffEventCases.open_child_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_child_refused
/-- info: 'Workflow.SignOffEventCases.open_child_back_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_child_back_none
/-- info: 'Workflow.SignOffEventCases.waiting_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiting_refused
/-- info: 'Workflow.SignOffEventCases.two_at_acceptance' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_at_acceptance
/-- info: 'Workflow.SignOffEventCases.one_of_two' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_of_two
/-- info: 'Workflow.SignOffEventCases.before_reviewer' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_reviewer
/-- info: 'Workflow.SignOffEventCases.no_plan_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_plan_refused
/-- info: 'Workflow.SignOffEventCases.first_step_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms first_step_moves
/-- info: 'Workflow.SignOffEventCases.lingering_writes_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lingering_writes_row
/-- info: 'Workflow.SignOffEventCases.attesting_writes_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_writes_row
/--
info: 'Workflow.SignOffEventCases.attesting_settle_silent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attesting_settle_silent

end SignOffEventCases

end Workflow
