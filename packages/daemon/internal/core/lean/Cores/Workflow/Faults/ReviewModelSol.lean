import Cores.Workflow.Faults.ReviewReturnSol

/-!
# The other-family review's mutants of row 5, refused by `ReturnRule`

The review of row 5 built step functions shaped as the copy's `returnWork` that get the return wrong:

- `endOnly` keeps only the last effect of the copy's return, so it owes no start at the destination;
- `noOp` does nothing at all;
- `ignoreNonFix` returns as the copy does at a step of the type implementation, and does nothing at any other step.

`ReturnRule`, the statement `return_rule` proves of the copy, refuses each of them: `endOnly` by the destination's
start (one more start of the task among the effects), `noOp` by the raised pass at a fix, `ignoreNonFix` by the raised
pass at a tester's step, a failed step that is no fix. `copy_returns` is the control: at the same two fixtures the
copy raises the pass, owes the start, and returns the tester's work to its coder's step 1.
-/

namespace Workflow.Faults.ReviewModelSol

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.ReturnRule Workflow.Faults.ReviewReturnSol

/-- Keep only the last effect of the copy's return: its run's `end_step`, and no start. -/
def endOnly : ReturnFn := fun st ti rt c reason ended worked =>
  let out := returnWork st ti rt c reason ended worked
  { out with effects := out.effects.getLast?.toList }

/-- Change nothing. -/
def noOp : ReturnFn := fun st _ _ _ _ _ _ => st

/-- The copy's return at a step of the type implementation; nothing at any other step. -/
def ignoreNonFix : ReturnFn := fun st ti rt c reason ended worked =>
  let T := st.s.tasks.getD ti default
  if (stepAt T T.«at»).1.implements then returnWork st ti rt c reason ended worked else st

/-- Task `b` at its tester's step 2, after its coder's step 1: a failed step that is no fix. -/
def testerFailing : Stepping :=
  { s := issue [task "b" [coder, tester] 2] [run "b" 1 "coder" 1, run "b" 2 Tester 1], effects := [], «at» := 200 }

/-- The control: at `fixing` the copy raises `b`'s pass and owes one start of `b`; at `testerFailing` it raises the
pass and returns `b` to its coder's step 1. -/
theorem copy_returns :
    ((returnWork fixing 0 0 default "" default default).s.tasks.getD 0 default).pass =
      (fixing.s.tasks.getD 0 default).pass + 1 ∧
    (returnWork fixing 0 0 default "" default default).effects.countP (isStart "b") = 1 ∧
    ((returnWork testerFailing 0 0 default "" default default).s.tasks.getD 0 default).pass =
      (testerFailing.s.tasks.getD 0 default).pass + 1 ∧
    ((returnWork testerFailing 0 0 default "" default default).s.tasks.getD 0 default).«at» = 1 := by
  decide

/-- `endOnly` owes no start at the destination. -/
theorem endOnly_refused : ¬ ReturnRule endOnly := by
  intro h
  have hback := h fixing 0 0 default "" default default (by decide) (by decide) (by decide) (by decide) (by decide)
    (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
  simp only [fixing_goesOn, Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd hback.2.2.1 (by decide)

/-- `noOp` does not raise the pass of a failed fix. -/
theorem noOp_refused : ¬ ReturnRule noOp := by
  intro h
  have hback := h fixing 0 0 default "" default default (by decide) (by decide) (by decide) (by decide) (by decide)
    (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
  simp only [fixing_goesOn, Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd hback.2.1 (by decide)

/-- `ignoreNonFix` does not return a failed tester. -/
theorem ignoreNonFix_refused : ¬ ReturnRule ignoreNonFix := by
  intro h
  have hback := h testerFailing 0 0 default "" default default (by decide) (by decide) (by decide) (by decide)
    (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
  simp only [show returnGoesOn testerFailing (testerFailing.s.tasks.getD 0 default) 0 = false from rfl,
    Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd hback.2.1 (by decide)

/-- A first failure before two implementation steps; the early row is completed but not failed. -/
def earlyFailing : Stepping :=
  { s := { issue [task "b" [tester, coder, implementer] 1] [run "b" 1 Tester 1] with
            attests := true,
            rows := [{ (default : Row) with task := "b", place := 1, role := Tester,
              completed := 100, verdict := VerdictPass }] },
    effects := [], «at» := 200 }

/-- The same step run again, after the task's last step passed. -/
def rerunFailing : Stepping :=
  { earlyFailing with
    s.runs := earlyFailing.s.runs ++ [run "b" 3 Implementer 1, run "b" 1 Tester 2]
    s.rows := earlyFailing.s.rows ++
      [{ (default : Row) with task := "b", place := 3, role := Implementer,
        completed := 150, verdict := VerdictPass }] }

theorem earlyFailing_goesOn : returnGoesOn earlyFailing (earlyFailing.s.tasks.getD 0 default) 0 = true := rfl

theorem rerunFailing_counts : returnGoesOn rerunFailing (rerunFailing.s.tasks.getD 0 default) 0 = false := rfl

/-- The first failure stamps the row and enters step 2 without counting a pass or setting a return place. -/
theorem first_failure_goes_on :
    let out := returnWork earlyFailing 0 0 default "failure" default default
    let T := out.s.tasks.getD 0 default
    let ended := out.effects.getLast?.getD default
    (rowAt out.s.rows "b" 1 Tester).verdict = VerdictFail ∧ T.«at» = 2 ∧
      T.pass = (earlyFailing.s.tasks.getD 0 default).pass ∧
      out.effects.countP (isStart "b") = 1 ∧
      out.effects.any (fun e => isStart "b" e && e.owe.place == 2 && !e.owe.movedBack &&
        e.owe.reason == "failure") = true ∧
      ended.kind = EffectEndStep ∧ ended.step.result = ResultFailed ∧ ended.step.returnedTo = 0 := by
  decide

/-- A rerun failure stamps that same row, counts one pass, and enters and ends at place 3. -/
theorem rerun_failure_returns_last :
    let out := returnWork rerunFailing 0 0 default "failure" default default
    let T := out.s.tasks.getD 0 default
    let ended := out.effects.getLast?.getD default
    (rowAt out.s.rows "b" 1 Tester).verdict = VerdictFail ∧ T.«at» = 3 ∧
      T.pass = (rerunFailing.s.tasks.getD 0 default).pass + 1 ∧
      out.effects.countP (isStart "b") = 1 ∧
      out.effects.any (fun e => isStart "b" e && e.owe.place == 3 && e.owe.movedBack &&
        e.owe.reason == "failure") = true ∧
      ended.kind = EffectEndStep ∧ ended.step.result = ResultFailed ∧ ended.step.returnedTo = 3 := by
  decide

/-- Naming place 2 on the rerun bypasses the rerun route without suppressing the stamp. -/
theorem explicit_target_bypasses_rerun :
    let out := returnWork rerunFailing 0 2 default "failure" default default
    let T := out.s.tasks.getD 0 default
    let ended := out.effects.getLast?.getD default
    (rowAt out.s.rows "b" 1 Tester).verdict = VerdictFail ∧ T.«at» = 2 ∧
      T.pass = (rerunFailing.s.tasks.getD 0 default).pass + 1 ∧
      out.effects.countP (isStart "b") = 1 ∧
      out.effects.any (fun e => isStart "b" e && e.owe.place == 2 && e.owe.movedBack) = true ∧
      ended.kind = EffectEndStep ∧ ended.step.result = ResultFailed ∧ ended.step.returnedTo = 2 := by
  decide

/-- Incorrectly send rerun failures forward, as if they were first failures. -/
def rerunGoesOn : ReturnFn := fun st ti rt c reason ended worked =>
  let T := st.s.tasks.getD ti default
  if returnAgain st T rt then goOnTail (earlyFailureBase st T) ti c reason ended worked
  else returnWork st ti rt c reason ended worked

theorem rerunGoesOn_refused : ¬ ReturnRule rerunGoesOn := by
  intro h
  have hback := h rerunFailing 0 0 default "" default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  simp only [rerunFailing_counts, Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd hback.2.1 (by decide)

/-- Keep the move but undo the failed verdict written on the step it left. -/
def dropEarlyFailure : ReturnFn := fun st ti rt c reason ended worked =>
  let T := st.s.tasks.getD ti default
  let role := (stepAt T T.«at»).1.role
  let out := returnWork st ti rt c reason ended worked
  if earlyAttesting st.s T T.«at» then
    let row := rowAt out.s.rows T.id T.«at» role
    { out with s.rows := putRow out.s.rows { row with
        verdict := (rowAt st.s.rows T.id T.«at» role).verdict } }
  else out

theorem dropEarlyFailure_refused : ¬ ReturnRule dropEarlyFailure := by
  intro h
  have hgo := h earlyFailing 0 0 default "" default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  simp only [earlyFailing_goesOn, ↓reduceIte] at hgo
  have hverdict := congrArg (fun rows => (rowAt rows "b" 1 Tester).verdict) hgo.2.2.2.2.2.2
  exact absurd hverdict (by decide)

/-- info: 'Workflow.Faults.ReviewModelSol.copy_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_returns
/-- info: 'Workflow.Faults.ReviewModelSol.endOnly_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endOnly_refused
/-- info: 'Workflow.Faults.ReviewModelSol.noOp_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noOp_refused
/--
info: 'Workflow.Faults.ReviewModelSol.ignoreNonFix_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ignoreNonFix_refused

end Workflow.Faults.ReviewModelSol
