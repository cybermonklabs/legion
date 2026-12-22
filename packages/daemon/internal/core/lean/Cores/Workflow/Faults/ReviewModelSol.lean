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
  simp only [show goesOn testerFailing.s (testerFailing.s.tasks.getD 0 default) 0 = false from rfl,
    Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd hback.2.1 (by decide)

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
