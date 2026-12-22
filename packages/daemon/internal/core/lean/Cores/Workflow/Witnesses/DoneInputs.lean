import Cores.Workflow.Proofs

/-!
# A failure of done inputs revokes them: each goes back to its implementation step

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570), on the owner's comment
dispatch://INFRA-3570/comment/55f56ed3-548c-4b43-b08d-b4ed7da355a1, replaced the decision of 07:45Z, by which a failure
whose failed inputs were all done fell to `returnPlace` and ran the attester's step again at the same failing head, with
nothing ever sending the inputs' work back. Now a tester's or reviewer's failure that names inputs revokes each failed
input whose steps passed (passed, verifying or done) and whose own pull request did not merge (`revocable`): it goes
back to its last implementation step, which is entered, and the attester waits for attestation. Clause 23 of
`valid_report_advances` states the outcome (`ReturnsInputs`).

The three fixtures are, field for field, those of LEGION's Go tests in
`internal/core/workflow/attester_done_inputs_test.go` (`655c5344`): the same state, the same report event, and the
same checks of the output, read through the same helpers (`owedAt`, `taskIn`). The expected outputs are the new rule's;
on today's Go (94c0e888) the first two still run the attester's step again.

- `w1_revokes_its_done_input` (`TestAFailureOfDoneInputsGoesBackToTheImplementationStep`): task `b`, a planner then a
  tester, fails at the tester naming its one input `a`, which is done. `a` goes back to its implementation step, place
  1, running, its pass raised, a start owed there carrying the failure; `b` stays at its tester waiting for attestation;
  the failed run of entry 1 ends returning nowhere.
- `w2_revokes_both_done_inputs` (`TestAnIntegrationTasksFailureOfDoneInputsRunsItsStepAgain`): the integration task
  `t`, whose one step is its tester, fails naming `a` and `c`, both done. Both go back to their implementation steps,
  each owed a start, and `t` waits for attestation at its place: it does not run its step again.
- `passed_and_done_inputs_return` (`TestAFailureOfAPassedInputStillWaitsForAttestation`): `c` passed and `a` is done;
  both go back, as both did not merge on their own, and `t` waits.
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
    commit := head, verdict := VerdictFail, summary := "tests fail", body := failBody,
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
        attestationTargets := some ["a"],
        joinedInputs := [{ key := "a", head := "a0" }], joinAttempt := 1, pullState := PullRequestOpen,
        pullHead := "b1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
             { (default : Run) with task := "b", place := 2, role := Tester, claim := cTester, entry := 1, given := true }] }

/-- W1's report: `b`'s tester fails naming `a`, its read holding `a` at `a1`. -/
def w1Report : Report := attesterFail "b" cTester 2 "b1" [{ key := "a", head := "a1" }] ["a"]

def w1Event : Event := NewReport 200 w1Report

def w1Out : State × List Effect := step w1 w1Event

/-- W1: the failure of a done input revokes it, and `b` waits for attestation at its tester. -/
theorem w1_revokes_its_done_input :
    Valid w1 w1Report ∧ w1.attests = true ∧ ¬ LateReviewed w1 w1Report ∧ FailedAttest w1 200 w1Report ∧
    implements (failTask w1 200 w1Report) = false ∧
    failedOf (failBase w1 200 w1Report) (Case.index w1 w1Report) = ["a"] ∧
    revocable (taskIn w1 "a") = true ∧
    (taskIn w1Out.1 "b").«at» = 2 ∧ (taskIn w1Out.1 "b").state = TaskRunning ∧
    (taskIn w1Out.1 "b").wait = WaitAttestation ∧ (taskIn w1Out.1 "b").pass = 0 ∧
    owedAt w1Out.2 "b" 2 = (false, false) ∧ owedAt w1Out.2 "a" 1 = (true, false) ∧
    (taskIn w1Out.1 "a").state = TaskRunning ∧ (taskIn w1Out.1 "a").«at» = 1 ∧ (taskIn w1Out.1 "a").pass = 1 ∧
    w1Out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (w1Out.2.getD 0 default).owe.role = Implementer ∧ (w1Out.2.getD 0 default).owe.movedBack = true ∧
    (w1Out.2.getD 0 default).owe.failed.input = "a" ∧ (w1Out.2.getD 0 default).owe.failed.task = "b" ∧
    (w1Out.2.getD 2 default).step.entry = 1 ∧ (w1Out.2.getD 2 default).step.result = ResultFailed ∧
    (w1Out.2.getD 2 default).step.returnedTo = 0 := by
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
        attestationTargets := some ["a", "c"],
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

/-- W2: the failure of two done inputs revokes both, and `t` waits for attestation: its step does not run again. -/
theorem w2_revokes_both_done_inputs :
    Valid (integrationOverDone TaskDone) tReport ∧ (integrationOverDone TaskDone).attests = true ∧
    ¬ LateReviewed (integrationOverDone TaskDone) tReport ∧ FailedAttest (integrationOverDone TaskDone) 200 tReport ∧
    implements (failTask (integrationOverDone TaskDone) 200 tReport) = false ∧
    failedOf (failBase (integrationOverDone TaskDone) 200 tReport) (Case.index (integrationOverDone TaskDone) tReport) =
      ["a", "c"] ∧
    (taskIn w2Out.1 "t").«at» = 1 ∧ (taskIn w2Out.1 "t").state = TaskRunning ∧
    (taskIn w2Out.1 "t").wait = WaitAttestation ∧ (taskIn w2Out.1 "t").pass = 0 ∧ owedAt w2Out.2 "t" 1 = (false, false) ∧
    (taskIn w2Out.1 "a").state = TaskRunning ∧ (taskIn w2Out.1 "a").pass = 1 ∧
    (taskIn w2Out.1 "c").state = TaskRunning ∧ (taskIn w2Out.1 "c").pass = 1 ∧
    owedAt w2Out.2 "a" 1 = (true, false) ∧ owedAt w2Out.2 "c" 1 = (true, false) ∧
    w2Out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectOweTask, EffectOpen, EffectEndStep] ∧
    (w2Out.2.getD 4 default).step.entry = 1 ∧ (w2Out.2.getD 4 default).step.result = ResultFailed := by
  decide +kernel

/-- The third case: `c` passed and `a` is done, and the failure revokes both; `t` waits for attestation. -/
theorem passed_and_done_inputs_return :
    Valid (integrationOverDone TaskPassed) tReport ∧ (integrationOverDone TaskPassed).attests = true ∧
    ¬ LateReviewed (integrationOverDone TaskPassed) tReport ∧ FailedAttest (integrationOverDone TaskPassed) 200 tReport ∧
    implements (failTask (integrationOverDone TaskPassed) 200 tReport) = false ∧
    attestedInputs (failBase (integrationOverDone TaskPassed) 200 tReport).s
      (failTask (integrationOverDone TaskPassed) 200 tReport)
      (failTask (integrationOverDone TaskPassed) 200 tReport).«at» ≠ [] ∧
    failedOf (failBase (integrationOverDone TaskPassed) 200 tReport)
      (Case.index (integrationOverDone TaskPassed) tReport) = ["a", "c"] ∧
    (taskIn controlOut.1 "t").wait = WaitAttestation ∧
    (taskIn controlOut.1 "c").state = TaskRunning ∧ (taskIn controlOut.1 "c").«at» = 1 ∧
    (taskIn controlOut.1 "a").state = TaskRunning ∧ (taskIn controlOut.1 "a").«at» = 1 ∧
    controlOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectOweTask, EffectOpen, EffectEndStep] ∧
    (controlOut.2.getD 0 default).owe.task = "a" ∧ (controlOut.2.getD 2 default).owe.task = "c" ∧
    (controlOut.2.getD 2 default).owe.failed.input = "c" := by
  decide +kernel

/--
info: 'Workflow.Witnesses.DoneInputs.w1_revokes_its_done_input' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms w1_revokes_its_done_input
/--
info: 'Workflow.Witnesses.DoneInputs.w2_revokes_both_done_inputs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms w2_revokes_both_done_inputs
/--
info: 'Workflow.Witnesses.DoneInputs.passed_and_done_inputs_return' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms passed_and_done_inputs_return

end Workflow.Witnesses.DoneInputs
