import Cores.Workflow.Witnesses.DoneInputs
import Cores.Workflow.RevokeRules

/-!
# The revoke rule's table cases

LEGION's decision of 2026-12-16 16:46Z, refined at 16:49Z (INFRA-3570): a failure of a task that implements nothing, at
a step that attests inputs, revokes each failed input whose steps passed and whose own pull request did not merge
(`revocable`): it goes back to its last implementation step and is entered there, and the attester waits for
attestation. A failure every failed input of which is on main stands (INFRA-3570 spec v129 R7): it records a defect of
each failed input, sends nothing back, and the attester goes on as after a pass. No Go test of this rule exists yet on
infra-3570/daemon-cutover (94c0e888), so the cases are this module's own; `local/input-return-for-go.md` gives them to
the Go.

The fixture is `Witnesses/DoneInputs.integrationOverDone`: the integration task `t` implements nothing, reads `a` and
`c`, and runs one tester step that attests both. `inputs` sets each input's state and own pull request.

- `done_input_revoked`: `t` fails naming `a`, done, where no task verifies: `a` goes back to place 1, running, its pass
  raised, a start owed there carrying the failure; `c` stays done; `t` waits for attestation and is owed nothing. It is
  the control of `verifying_input_held`.
- `verifying_input_held`: the same with `a` verifying. A task verifies, so nothing goes back (LEGION's rule and ruling
  (a)): `a` stands as it was, `c` stays done, `t` waits for the verifying, and the step ends with no start
  owed and no entry opened.
- `on_main_input_skipped`: `t` fails naming `a` and `c`, both done, `a`'s own pull request merged: `a` stays as it was,
  `c` goes back, `t` waits.
- `all_on_main_stands`: both inputs' own pull requests merged: the report stands, a defect of `a` and of `c` recorded,
  neither sent back, and `t` goes past its one step, its count of returns unchanged.
- The failure that holds no failed input still falls to `returnPlace`: `Witnesses/NoFailedInputs.own_step_runs_again`.
- `done_again_through_finishAttested`: after `done_input_revoked`, `a`'s implementer passes at `a2`: `a` ends passed, not
  done (only `finishAttested` makes it done once its attestation is complete), and `t` rejoins.
-/

namespace Workflow.Witnesses.RevokeInputs

open Workflow Workflow.Witnesses.DoneInputs Workflow.RevokeRules

/-- `integrationOverDone`, `a` and `c` each in the given state and with the given state of its own pull request. -/
def inputs (aState cState : TaskState) (aPull cPull : String) : State :=
  let s := integrationOverDone TaskDone
  { s with tasks := [{ s.tasks.getD 0 default with state := aState, pullState := aPull },
                     { s.tasks.getD 1 default with state := cState, pullState := cPull }, s.tasks.getD 2 default] }

/-- `t`'s tester fails naming `a` alone, its read holding `a` at `a1` and `c` at `c1`. -/
def failsA : Report :=
  attesterFail "t" cTester 1 "t1" [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] ["a"]

def doneOut : State × List Effect := step (inputs TaskDone TaskDone "" "") (NewReport 200 failsA)

theorem done_input_revoked :
    Valid (inputs TaskDone TaskDone "" "") failsA ∧ FailedAttest (inputs TaskDone TaskDone "" "") 200 failsA ∧
    aTaskVerifies (failBase (inputs TaskDone TaskDone "" "") 200 failsA).s.tasks = false ∧
    ¬ LateReviewed (inputs TaskDone TaskDone "" "") failsA ∧
    failedOf (failBase (inputs TaskDone TaskDone "" "") 200 failsA) (Case.index (inputs TaskDone TaskDone "" "") failsA) =
      ["a"] ∧
    (taskIn doneOut.1 "a").state = TaskRunning ∧ (taskIn doneOut.1 "a").«at» = 1 ∧ (taskIn doneOut.1 "a").pass = 1 ∧
    (taskIn doneOut.1 "c").state = TaskDone ∧ (taskIn doneOut.1 "c").pass = 0 ∧
    (taskIn doneOut.1 "t").wait = WaitAttestation ∧ (taskIn doneOut.1 "t").«at» = 1 ∧ (taskIn doneOut.1 "t").pass = 0 ∧
    owedAt doneOut.2 "a" 1 = (true, false) ∧ owedAt doneOut.2 "t" 1 = (false, false) ∧
    doneOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    (doneOut.2.getD 0 default).owe.failed.input = "a" ∧ (doneOut.2.getD 0 default).owe.failed.task = "t" ∧
    (doneOut.2.getD 0 default).owe.movedBack = true ∧ (doneOut.2.getD 2 default).step.result = ResultFailed ∧
    (doneOut.2.getD 2 default).step.returnedTo = 0 := by
  decide +kernel

def verifyingOut : State × List Effect := step (inputs TaskVerifying TaskDone "" "") (NewReport 200 failsA)

theorem verifying_input_held :
    Valid (inputs TaskVerifying TaskDone "" "") failsA ∧ FailedAttest (inputs TaskVerifying TaskDone "" "") 200 failsA ∧
    aTaskVerifies (failBase (inputs TaskVerifying TaskDone "" "") 200 failsA).s.tasks = true ∧
    revocable (taskIn (inputs TaskVerifying TaskDone "" "") "a") = true ∧
    failedOf (failBase (inputs TaskVerifying TaskDone "" "") 200 failsA)
      (Case.index (inputs TaskVerifying TaskDone "" "") failsA) = ["a"] ∧
    taskIn verifyingOut.1 "a" = taskIn (inputs TaskVerifying TaskDone "" "") "a" ∧
    (taskIn verifyingOut.1 "c").state = TaskDone ∧
    (taskIn verifyingOut.1 "t").wait = WaitVerifying ∧ owedAt verifyingOut.2 "a" 1 = (false, false) ∧
    owedAt verifyingOut.2 "t" 1 = (false, false) ∧
    verifyingOut.2.map (·.kind) = [EffectEndStep] := by
  decide +kernel

def onMainOut : State × List Effect := step (inputs TaskDone TaskDone PullRequestMerged "") (NewReport 200 tReport)

theorem on_main_input_skipped :
    Valid (inputs TaskDone TaskDone PullRequestMerged "") tReport ∧
    FailedAttest (inputs TaskDone TaskDone PullRequestMerged "") 200 tReport ∧
    failedOf (failBase (inputs TaskDone TaskDone PullRequestMerged "") 200 tReport)
      (Case.index (inputs TaskDone TaskDone PullRequestMerged "") tReport) = ["a", "c"] ∧
    revocable (taskIn (inputs TaskDone TaskDone PullRequestMerged "") "a") = false ∧
    revocable (taskIn (inputs TaskDone TaskDone PullRequestMerged "") "c") = true ∧
    taskIn onMainOut.1 "a" = taskIn (inputs TaskDone TaskDone PullRequestMerged "") "a" ∧
    (taskIn onMainOut.1 "c").state = TaskRunning ∧ (taskIn onMainOut.1 "c").«at» = 1 ∧
    (taskIn onMainOut.1 "c").pass = 1 ∧ (taskIn onMainOut.1 "t").wait = WaitAttestation ∧
    owedAt onMainOut.2 "a" 1 = (false, false) ∧ owedAt onMainOut.2 "c" 1 = (true, false) ∧
    owedAt onMainOut.2 "t" 1 = (false, false) ∧
    onMainOut.2.map (·.kind) = [EffectRecordDefect, EffectOweTask, EffectOpen, EffectEndStep] ∧
    (onMainOut.2.getD 0 default).defect.task = "a" ∧ (onMainOut.2.getD 0 default).defect.allOnMain = false ∧
    (onMainOut.2.getD 1 default).owe.failed.input = "c" := by
  decide +kernel

/-- Both inputs' own pull requests merged. -/
def allOnMain : State := inputs TaskDone TaskDone PullRequestMerged PullRequestMerged

def allOnMainOut : State × List Effect := step allOnMain (NewReport 200 tReport)

theorem all_on_main_stands :
    Taken allOnMain tReport ∧ Current allOnMain tReport ∧ Case.late allOnMain tReport = false ∧
    namedFailed allOnMain (Case.task allOnMain tReport)
      { Case.row allOnMain tReport with verdict := tReport.verdict, failedTasks := tReport.failedTasks } = ["a", "c"] ∧
    onMainFailure allOnMain ["a", "c"] = true ∧
    allOnMainOut.2.all (fun f => f.kind != EffectRefuse) = true ∧
    allOnMainOut.1.applied = putApplied allOnMain.applied { key := tReport.key, report := tReport.body } ∧
    (allOnMainOut.2.filter (fun f => f.kind == EffectRecordDefect)).map (fun f => f.defect.task) = ["a", "c"] ∧
    taskIn allOnMainOut.1 "a" = taskIn allOnMain "a" ∧ taskIn allOnMainOut.1 "c" = taskIn allOnMain "c" ∧
    (taskIn allOnMainOut.1 "t").pass = 0 ∧ owedAt allOnMainOut.2 "a" 1 = (false, false) ∧
    owedAt allOnMainOut.2 "c" 1 = (false, false) := by
  decide +kernel

/-- `a`'s implementer passes at `a2` after `done_input_revoked`. -/
def aPass : Report := { (default : Report) with
  key := "a-pass", claim := cImplA, role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
  commit := "a2", summary := "fixed", body := "{\"head\":\"a2\"}", record := "rec-a",
  version := 1, session := "s-impl" }

def passedAgainOut : State × List Effect := step doneOut.1 (NewReport 400 aPass)

theorem done_again_through_finishAttested :
    (taskIn passedAgainOut.1 "a").state = TaskPassed ∧ (taskIn passedAgainOut.1 "a").passedHead = "a2" ∧
    (taskIn passedAgainOut.1 "t").wait = WaitJoin ∧ (taskIn passedAgainOut.1 "t").joinAttempt = 2 ∧
    passedAgainOut.2.map (·.kind) =
      [EffectClose, EffectNotice, EffectEndStep, EffectReadInputs, EffectJoin] ∧
    doneState doneOut.1 (taskIn doneOut.1 "a") = TaskPassed := by
  decide +kernel

/-- info: 'Workflow.Witnesses.RevokeInputs.done_input_revoked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_input_revoked
/--
info: 'Workflow.Witnesses.RevokeInputs.verifying_input_held' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms verifying_input_held
/--
info: 'Workflow.Witnesses.RevokeInputs.on_main_input_skipped' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms on_main_input_skipped
/-- info: 'Workflow.Witnesses.RevokeInputs.all_on_main_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms all_on_main_stands
/--
info: 'Workflow.Witnesses.RevokeInputs.done_again_through_finishAttested' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms done_again_through_finishAttested

end Workflow.Witnesses.RevokeInputs
