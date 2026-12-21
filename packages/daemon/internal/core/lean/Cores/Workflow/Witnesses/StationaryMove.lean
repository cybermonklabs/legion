import Cores.Workflow.SettlePasses
set_option maxErrors 100000

/-!
# The stationary move is no settle

ReviewJoinSol (another model family) found that at `e6eeae0941b6` `AttestRule`'s moving clause constrained only the
effects: a settle that writes the task's correctly shaped `end_step` and leaves the task where it was satisfied the
rule, and the first pass with it (commit `a2f8d26dbaad`). The moving clause now states the move (`MovedOn`): past its
last place the task is left waiting for nothing. `stationary_is_not_a_settle` states that the stationary output fails
the rule and the first pass; `actual_move_changes_task_but_admitted_output_does_not` is the control, that the real
`settleAttestations` does move the task.
-/

namespace ReviewStationaryMove
open Workflow Workflow.SettleAttest Workflow.SettlePasses

def before : Stepping := SettleFrame.soloCase

def endOnly : Effect :=
  { (default : Effect) with
    id := 1
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := (before.s.tasks.getD 0 default).id
      place := (before.s.tasks.getD 0 default).«at»
      role := (stepAt (before.s.tasks.getD 0 default) (before.s.tasks.getD 0 default).«at»).1.role
      claim := (stepRow before.s (before.s.tasks.getD 0 default)).claim
      record := (stepRow before.s (before.s.tasks.getD 0 default)).record
      result := ResultPassed } }

def stationary : Stepping :=
  { before with s.lastEffect := 1, effects := [endOnly] }

theorem normal_case : MovesOn before.s (before.s.tasks.getD 0 default) ∧
    ¬ GateRead (before.s.tasks.getD 0 default) := by
  decide +kernel

/-- The stationary output fails the rule of its task, and so the first pass of a `Settle`. -/
theorem stationary_is_not_a_settle :
    ¬ AttestRule before 0 (before.s.tasks.getD 0 default) [endOnly] ∧ ¬ AttestationsSettled before stationary := by
  have hRule : ∀ m, ¬ AttestRule before 0 (before.s.tasks.getD 0 default) m := by
    intro m h
    unfold AttestRule at h
    obtain ⟨-, -, h3, -⟩ := h
    have hs := h3 normal_case.1 (Or.inl normal_case.2)
    rw [ite_eq_right (show ¬ (settleAt before 0).group.isSome = true by decide +kernel)] at hs
    obtain ⟨-, hmv⟩ := hs
    have hw := movedOn_last_wait hmv (by decide +kernel)
    exact absurd hw (by decide +kernel)
  refine ⟨hRule _, ?_⟩
  rintro ⟨-, -, -, -, -, m, -, -, hr⟩
  exact hRule m ((hr rfl rfl).1 0 (by decide))

theorem actual_move_changes_task_but_admitted_output_does_not :
    stationary.s.tasks = before.s.tasks ∧
    (settleAttestations before).s.tasks ≠ stationary.s.tasks := by
  decide +kernel

/--
info: 'ReviewStationaryMove.stationary_is_not_a_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stationary_is_not_a_settle

end ReviewStationaryMove
