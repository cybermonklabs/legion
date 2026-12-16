import Cores.Workflow.Faults.ReviewReportFrameSol
import Cores.Workflow.Faults.ReviewReportInputSol

/-!
# Row 1a's statements refuse the reviewer's witnesses

`Faults/ReviewReportFrameSol.lean`'s `overFinish` makes every passed task done with no check of its attestation and adds
an unrelated tell; `Faults/ReviewReportInputSol.lean`'s `badInput` gives a returned input an invented hold, other needs
and an owed start with the wrong place, role and claim. Each satisfied the statements as first written; each fails them
now, at the reviewer's own state.
-/

namespace Workflow.Faults.ReviewReportRefused

open Workflow Workflow.Rows Workflow.Rows.ReportPath Workflow.Faults.ReviewReportFrameSol

/-- The control: at the same state the copy leaves `x` as the merge's gate does, passed, and the effects it adds naming
another task are the gate's. -/
theorem copy_meets_gate :
    (returnWork fixture 2 0 default "" false fEnded fWorked).s.tasks.getD 1 default =
        (gateOf fixture 2).s.tasks.getD 1 default ∧
      (returnWork fixture 2 0 default "" false fEnded fWorked).effects.filter (namesOther "f") =
        (gateOf fixture 2).effects.filter (namesOther "f") ∧
      ((gateOf fixture 2).s.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

/-- At the reviewer's state, `overFinish` makes `x` done, where the merge's gate leaves it passed: its attestation is
not complete, since `f`'s tester failed `a`. -/
theorem overFinish_finishes_x :
    (overFinish fixture 2 0 default "" false fEnded fWorked).s.tasks.getD 1 default ≠
      (gateOf fixture 2).s.tasks.getD 1 default := by
  decide +kernel

/-- `ReportPathRule` refuses `overFinish`: case (a) leaves every other task as the merge's gate does. -/
theorem report_path_refuses_overFinish : ¬ ReportPathRule overFinish := by
  intro h
  have hc := valid_defect_fixture
  have := ((h fixture 2 default "" false fEnded fWorked hc.1 hc.2.1).1 hc.2.2.1 hc.2.2.2).2.2.2.1 1 (by decide)
  exact overFinish_finishes_x this

/-- `DefectFrame` refuses `overFinish`: it makes `x` done where the gate does not. -/
theorem defect_frame_refuses_overFinish : ¬ DefectFrame overFinish := by
  intro h
  have hc := valid_defect_fixture
  have hf := h fixture 2 default "" false fEnded fWorked hc.1 hc.2.1 hc.2.2.1 hc.2.2.2 rfl rfl
  exact overFinish_finishes_x (hf.2.2.2.2.2.2.1 1 (by decide))

/-- `DefectFrame`'s effects clause alone refuses `overFinish`: of the effects naming another task it emits the
unrelated tell to `d` in place of the gate's tell to `d` and read of `x`'s attestations. -/
theorem defect_frame_effects_refuse_overFinish :
    ¬ ∃ l g, (overFinish fixture 2 0 default "" false fEnded fWorked).effects = fixture.effects ++ l ∧
      (gateOf fixture 2).effects = fixture.effects ++ g ∧ l.filter (namesOther "f") = g.filter (namesOther "f") := by
  rintro ⟨l, g, hl, hg, hf⟩
  have hl' : l = (overFinish fixture 2 0 default "" false fEnded fWorked).effects := by
    rw [hl]; rfl
  have hg' : g = (gateOf fixture 2).effects := by
    rw [hg]; rfl
  rw [hl', hg'] at hf
  exact absurd hf (by decide +kernel)

section Input

/-- The reviewer's state for `badInput`: `f`'s tester failed `a`, done with no merge of its own. -/
abbrev inputFixture : Stepping := Workflow.Faults.ReviewReportInputSol.fixture

open Workflow.Faults.ReviewReportInputSol (badInput selected) in
/-- `badInput` leaves the returned `a` awaiting children. -/
theorem badInput_holds_a :
    ((badInput inputFixture 1 0 default "" false default default).s.tasks.getD 0 default).state =
      TaskAwaitingChildren := by
  rw [selected]
  decide +kernel

open Workflow.Faults.ReviewReportInputSol (badInput selected) in
/-- The start `badInput` owes `a` is at place 99, not at `a`'s last implementing place, where the copy owes it. -/
theorem badInput_start_misplaced :
    (¬ ∃ e ∈ (badInput inputFixture 1 0 default "" false default default).effects,
        (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = "a" ∧
          e.owe.place = lastImplementation (inputFixture.s.tasks.getD 0 default)) ∧
      ∃ e ∈ (returnWork inputFixture 1 0 default "" false default default).effects,
        (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = "a" ∧
          e.owe.place = lastImplementation (inputFixture.s.tasks.getD 0 default) := by
  rw [selected]
  decide +kernel

/-- Either cause of a return leaves the input running. -/
theorem running_of_cases {P : Prop} {x A B : Task} (h1 : P → x = A) (h2 : ¬ P → x = B) (hA : A.state = TaskRunning)
    (hB : B.state = TaskRunning) : x.state = TaskRunning := by
  by_cases hp : P
  · rw [h1 hp]; exact hA
  · rw [h2 hp]; exact hB

open Workflow.Faults.ReviewReportInputSol (badInput) in
/-- `ReportPathRule` refuses `badInput`: case (b) returns `a` running, with its Wait following the cause of its
entry; `badInput` leaves it awaiting children. `DefectFrame badInput` holds (`bad_input_defect_frame`): row 6's frame
states case (a), and `badInput` differs from the copy only in case (b). -/
theorem report_path_refuses_badInput : ¬ ReportPathRule badInput := by
  intro h
  have hc : Contract inputFixture.s := by unfold Contract ImplementsAtSteps; decide +kernel
  have ha : Attesting inputFixture.s 1 := by decide +kernel
  have hx := (((h inputFixture 1 default "" false default default hc ha).2 (by decide +kernel)).2.2.2 0
    (by decide +kernel) (by decide +kernel)).2.2 (by decide +kernel)
  obtain ⟨-, hb1, hb2, -⟩ := hx
  have hrun := running_of_cases hb1 hb2 rfl rfl
  rw [badInput_holds_a] at hrun
  exact absurd hrun (by decide)

end Input

/-- info: 'Workflow.Faults.ReviewReportRefused.copy_meets_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets_gate
/--
info: 'Workflow.Faults.ReviewReportRefused.overFinish_finishes_x' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms overFinish_finishes_x
/--
info: 'Workflow.Faults.ReviewReportRefused.report_path_refuses_overFinish' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms report_path_refuses_overFinish
/--
info: 'Workflow.Faults.ReviewReportRefused.defect_frame_refuses_overFinish' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms defect_frame_refuses_overFinish
/--
info: 'Workflow.Faults.ReviewReportRefused.defect_frame_effects_refuse_overFinish' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms defect_frame_effects_refuse_overFinish
/-- info: 'Workflow.Faults.ReviewReportRefused.badInput_holds_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms badInput_holds_a
/--
info: 'Workflow.Faults.ReviewReportRefused.badInput_start_misplaced' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms badInput_start_misplaced
/--
info: 'Workflow.Faults.ReviewReportRefused.report_path_refuses_badInput' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms report_path_refuses_badInput

end Workflow.Faults.ReviewReportRefused
