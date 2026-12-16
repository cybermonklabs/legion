import Cores.Workflow.Proofs

/-!
# A failure whose failed inputs are all done falls to `returnPlace`

LEGION's decision of 2026-12-16 07:45Z (INFRA-3570), made on the owner's no-stopped-tasks comment
dispatch://INFRA-3570/comment/cc4ed4c8-6817-4d74-9144-2e779edfc585, which LEGION reads as: no run may reach a step
where it can neither move on nor return. A tester's or reviewer's failure that names inputs, every one of them done,
claims nothing in `returnAttested` (`allDone`): no return takes a done input's work back, so the failure falls to
`returnPlace`, and clause 22 of `valid_report_advances` states the outcome (`NormalReturnAttest`, `FailedInputsDone`).

The three fixtures are, field for field, those of LEGION's Go tests in
`internal/core/workflow/attester_done_inputs_test.go` (`655c5344`): the same state, the same report event, and the
same checks of the output, read through the same helpers (`owedAt`, `taskIn`).

- `w1_runs_its_step_again` (`TestAFailureOfDoneInputsGoesBackToTheImplementationStep`): task `b`, a planner then a
  tester, fails at the tester naming its one input `a`, which is done. A task that implements attests its own work
  alone, never its inputs (`attestedInputs`), so a failure that names an input is a failure of a task that implements
  nothing, and `returnPlace` answers the tester's own place: `b` stays there running with no wait, the failed run of
  entry 1 ends returning there, a start is owed there, and `a` stays done.
- `w2_runs_its_step_again` (`TestAnIntegrationTasksFailureOfDoneInputsRunsItsStepAgain`): the integration task `t`,
  whose one step is its tester, fails naming `a` and `c`, both done. Its step runs again: `t` stays at place 1
  running with no wait, its pass raised to 1, the failed run ends returning there, and a start is owed there.
- `passed_input_still_waits` (`TestAFailureOfAPassedInputStillWaitsForAttestation`), the control: `c` passed but is
  not done, so a return can still take its work back. The failure returns `c` to its implementation step, holds `t`
  in its attestation wait, and leaves `a` done, as before the decision.
-/

namespace Workflow.Witnesses.DoneInputs

open Workflow

def issueKey : String := "LEG-7"
def treeKey : String := "LEG-1"
def owner : String := "LEG-1/architect"
def cPlanner : String := "LEG-7/planner"
def cTester : String := "LEG-7/tester"
def cImplA : String := "LEG-7/impl-a"
def cImplB : String := "LEG-7/impl-b"
def failBody : String := "{\"head\":\"h2\",\"verdict\":\"fail\"}"

/-- Go's `implementing`: one implementation step of `claim`. -/
def implementing (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }]

/-- Go's `doneInput`: task `id`, done at `head` after its one implementation step. -/
def doneInput (id claim head : String) : Task :=
  { (default : Task) with
    id, line := implementing claim, «at» := 1, state := TaskDone, passedHead := head,
    joinedHead := head, joinedInputs := [{ key := "head:" ++ id, head := head }] }

/-- Go's `attesterFail`: the failure of the step at `place` of `task`, under `claim`, naming `failed` as the inputs it
failed, its read holding `inputs` at their heads. -/
def attesterFail (task claim : String) (place : Int64) (head : String) (inputs : List Input) (failed : List String) :
    Report :=
  { (default : Report) with
    key := task ++ "-fail", claim, role := Tester, task, generation := 3, serving := 3, entry := 1,
    commit := head, verdict := VerdictFail, summary := "tests fail", body := failBody, write := WriteWritten,
    record := "rec-" ++ task, version := 1, session := "s-tester", failedTasks := failed,
    read := { task := task, position := place, entry := 1, attempt := 1, head := head, inputs := inputs } }

/-- Go's `owedAt`: whether `effects` owe a start of `task` at `place`, and whether a run ended returning there. -/
def owedAt (effects : List Effect) (task : String) (place : Int64) : Bool × Bool :=
  (effects.any fun f => f.kind == EffectOweTask && f.owe.task == task && f.owe.place == place,
   effects.any fun f => f.kind == EffectEndStep && f.step.task == task && f.step.returnedTo == place)

/-- Go's `taskIn`: the task `id` of `s`. -/
def taskIn (s : State) (id : String) : Task := (taskOf s.tasks id).1

/-! ## W1 -/

/-- W1's state: `a` done; `b`, a planner then a tester that attests, stands at its tester. -/
def w1 : State :=
  { (default : State) with
    issue := issueKey, tree := treeKey, generation := 3, owner, attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "b1", number := 12, task := "b" },
    movedAt := 100,
    tasks := [doneInput "a" cImplA "a1",
      { (default : Task) with
        id := "b",
        line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := cPlanner, type := TypePlanning },
                 { (default : LineStep) with
                   phase := Testing, role := Tester, claim := cTester, attests := true, type := TypeTesting }],
        «at» := 2, state := TaskRunning, needs := ["a"], joinedHead := "b0",
        joinedInputs := [{ key := "a", head := "a0" }], joinAttempt := 1, pullState := PullRequestOpen,
        pullHead := "b1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
             { (default : Run) with task := "b", place := 2, role := Tester, claim := cTester, entry := 1, given := true }] }

/-- W1's report: `b`'s tester fails naming `a`, its read holding `a` at `a1`. -/
def w1Report : Report := attesterFail "b" cTester 2 "b1" [{ key := "a", head := "a1" }] ["a"]

def w1Event : Event := NewReport 200 w1Report

def w1Out : State × List Effect := step w1 w1Event

/-- W1: the failure of done inputs alone falls to `returnPlace`, the tester's own place. -/
theorem w1_runs_its_step_again :
    Valid w1 w1Report ∧ w1.attests = true ∧ ¬ LateReviewed w1 w1Report ∧ FailedAttest w1 200 w1Report ∧
    implements (failTask w1 200 w1Report) = false ∧
    failedOf (failBase w1 200 w1Report) (Case.index w1 w1Report) = ["a"] ∧
    FailedInputsDone w1 200 w1Report ∧ NormalReturnAttest w1 200 w1Report ∧
    (taskIn w1Out.1 "b").«at» = 2 ∧ (taskIn w1Out.1 "b").state = TaskRunning ∧ (taskIn w1Out.1 "b").wait = "" ∧
    owedAt w1Out.2 "b" 2 = (true, true) ∧
    (taskIn w1Out.1 "a").state = TaskDone ∧ (taskIn w1Out.1 "a").«at» = 1 ∧
    w1Out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (w1Out.2.getD 0 default).owe.role = Tester ∧ (w1Out.2.getD 0 default).owe.movedBack = true ∧
    (w1Out.2.getD 3 default).step.entry = 1 ∧ (w1Out.2.getD 3 default).step.result = ResultFailed := by
  decide +kernel

/-! ## W2 and its control -/

/-- Go's `integrationOverDone`: the integration task `t` implements nothing, reads `a`, done, and `c`, in `state`, and
runs its one tester, which attests both. -/
def integrationOverDone (state : TaskState) : State :=
  { (default : State) with
    issue := issueKey, tree := treeKey, generation := 3, owner, attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "t1", number := 12, task := "t" },
    movedAt := 100,
    tasks := [doneInput "a" cImplA "a1", { doneInput "c" cImplB "c1" with state := state },
      { (default : Task) with
        id := "t",
        line := [{ (default : LineStep) with
                   phase := Testing, role := Tester, claim := cTester, attests := true, type := TypeTesting }],
        «at» := 1, state := TaskRunning, needs := ["a", "c"], joinedHead := "t0",
        joinedInputs := [{ key := "a", head := "a0" }, { key := "c", head := "c0" }], joinAttempt := 1,
        pullState := PullRequestOpen, pullHead := "t1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Implementer, claim := cImplB, entry := 1, given := true },
             { (default : Run) with task := "t", place := 1, role := Tester, claim := cTester, entry := 1, given := true }] }

/-- `t`'s tester fails naming `a` and `c`, its read holding them at `a1` and `c1`. -/
def tReport : Report :=
  attesterFail "t" cTester 1 "t1" [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] ["a", "c"]

def tEvent : Event := NewReport 200 tReport

def w2Out : State × List Effect := step (integrationOverDone TaskDone) tEvent

def controlOut : State × List Effect := step (integrationOverDone TaskPassed) tEvent

/-- W2: the failure of two done inputs runs `t`'s one step again. -/
theorem w2_runs_its_step_again :
    Valid (integrationOverDone TaskDone) tReport ∧ (integrationOverDone TaskDone).attests = true ∧
    ¬ LateReviewed (integrationOverDone TaskDone) tReport ∧ FailedAttest (integrationOverDone TaskDone) 200 tReport ∧
    implements (failTask (integrationOverDone TaskDone) 200 tReport) = false ∧
    failedOf (failBase (integrationOverDone TaskDone) 200 tReport) (Case.index (integrationOverDone TaskDone) tReport) =
      ["a", "c"] ∧
    FailedInputsDone (integrationOverDone TaskDone) 200 tReport ∧
    NormalReturnAttest (integrationOverDone TaskDone) 200 tReport ∧
    (taskIn w2Out.1 "t").«at» = 1 ∧ (taskIn w2Out.1 "t").state = TaskRunning ∧ (taskIn w2Out.1 "t").wait = "" ∧
    (taskIn w2Out.1 "t").pass = 1 ∧ owedAt w2Out.2 "t" 1 = (true, true) ∧
    w2Out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (w2Out.2.getD 3 default).step.entry = 1 ∧ (w2Out.2.getD 3 default).step.result = ResultFailed := by
  decide +kernel

/-- The control of W2: `c` passed and is not done, so the failure returns `c` and holds `t` in its attestation wait
(clause 23, `ReturnsInputs`). -/
theorem passed_input_still_waits :
    Valid (integrationOverDone TaskPassed) tReport ∧ (integrationOverDone TaskPassed).attests = true ∧
    ¬ LateReviewed (integrationOverDone TaskPassed) tReport ∧ FailedAttest (integrationOverDone TaskPassed) 200 tReport ∧
    implements (failTask (integrationOverDone TaskPassed) 200 tReport) = false ∧
    attestedInputs (failBase (integrationOverDone TaskPassed) 200 tReport).s
      (failTask (integrationOverDone TaskPassed) 200 tReport)
      (failTask (integrationOverDone TaskPassed) 200 tReport).«at» ≠ [] ∧
    failedOf (failBase (integrationOverDone TaskPassed) 200 tReport)
      (Case.index (integrationOverDone TaskPassed) tReport) = ["a", "c"] ∧
    ¬ FailedInputsDone (integrationOverDone TaskPassed) 200 tReport ∧
    (taskIn controlOut.1 "t").wait = WaitAttestation ∧
    (taskIn controlOut.1 "c").state = TaskRunning ∧ (taskIn controlOut.1 "c").«at» = 1 ∧
    (taskIn controlOut.1 "a").state = TaskDone ∧
    controlOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (controlOut.2.getD 0 default).owe.task = "c" ∧ (controlOut.2.getD 0 default).owe.failed.input = "c" := by
  decide +kernel

/--
info: 'Workflow.Witnesses.DoneInputs.w1_runs_its_step_again' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms w1_runs_its_step_again
/--
info: 'Workflow.Witnesses.DoneInputs.w2_runs_its_step_again' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms w2_runs_its_step_again
/--
info: 'Workflow.Witnesses.DoneInputs.passed_input_still_waits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms passed_input_still_waits

end Workflow.Witnesses.DoneInputs
