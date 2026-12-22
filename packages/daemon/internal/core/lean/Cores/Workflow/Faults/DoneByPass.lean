import Cores.Workflow.DoneOnlyStep
import Cores.Workflow.Witnesses.RevokeInputs

/-!
# DoneByPass: a revoked input marked done by its own pass, refuted by `done_only_through_attestation`

`marksDone` is `Workflow.step` except at `RevokeInputs.done_again_through_finishAttested`'s state and event: after the
failure of `t` revoked `a` (`doneOut`), `a`'s implementer passes at `a2`. There the copy leaves `a` passed, to be made
done only by the settle once `t` attests it again; the plant answers the copy's output with `a` marked done directly,
as a pass of its implementation step that wrote done would. `t`'s attestation of `a` at its place is still the
failure the revoke kept, so `a` is done without a pass from every attester that reads it.

`refutes` reads `DoneOnlyThroughAttestation`: `a` does not merge, is running in the input, done in the output, and
`t` reads it at its step 1 with no pass there. `marks_differs` is the control: the plant differs from the copy, whose
`a` is passed.
-/

namespace Workflow.Faults.DoneByPass

open Workflow Workflow.DoneOnly Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs

/-- The copy's answer to `a`'s pass after the revoke, with `a` marked done. -/
def marked : State × List Effect :=
  let o := step doneOut.1 (NewReport 400 aPass)
  ({ o.1 with tasks := o.1.tasks.set 0 { o.1.tasks.getD 0 default with state := TaskDone } }, o.2)

/-- `Workflow.step`, but at `a`'s pass after the revoke, `a` marked done by the pass. -/
def marksDone (s : State) (e : Event) : State × List Effect :=
  if s = doneOut.1 ∧ e = NewReport 400 aPass then marked else step s e

theorem plant_at : marksDone doneOut.1 (NewReport 400 aPass) = marked := by
  simp only [marksDone, and_self, ↓reduceIte]

/-- The control: the plant marks `a` done where the copy leaves it passed; `a` does not merge and is running in the
input; `t` reads `a` at its step 1, where the evidence holds no pass for `a`. -/
theorem marks_differs :
    marksDone doneOut.1 (NewReport 400 aPass) = marked ∧ marked ≠ step doneOut.1 (NewReport 400 aPass) ∧
    ((step doneOut.1 (NewReport 400 aPass)).1.tasks.getD 0 default).state = TaskPassed ∧
    (marked.1.tasks.getD 0 default).id = "a" ∧ (marked.1.tasks.getD 0 default).state = TaskDone ∧
    merges (marked.1.tasks.getD 0 default) = false ∧ (doneOut.1.tasks.getD 0 default).state = TaskRunning ∧
    (marked.1.tasks.getD 2 default).id = "t" ∧ 0 < (marked.1.tasks.getD 2 default).line.length ∧
    isStepPlace (marked.1.tasks.getD 2 default) (Int64.ofNat (0 + 1)) = true ∧
    "a" ∈ attestedInputs marked.1 (marked.1.tasks.getD 2 default) (Int64.ofNat (0 + 1)) ∧
    ¬ (∃ e ∈ marked.1.evidence, e.task = "a" ∧ e.attester = "t" ∧ e.position = Int64.ofNat (0 + 1) ∧
      e.verdict = VerdictPass) := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

theorem facts :
    (doneOut.1.tasks.map (·.id)).Nodup ∧ doneOut.1.attests = true ∧
    marked.1.tasks.getD 0 default ∈ marked.1.tasks ∧ marked.1.tasks.getD 2 default ∈ marked.1.tasks ∧
    ∀ U ∈ doneOut.1.tasks, U.id = "a" → U.state ≠ TaskDone := by
  decide +kernel

/-- `done_only_through_attestation` refuses the plant: `a`, ordinary work, is done in the output, not in the input,
does not merge, and its attester `t` holds no pass for it. -/
theorem refutes : ¬ DoneOnlyThroughAttestation marksDone := by
  intro h
  obtain ⟨-, -, -, hid, hd, hm, -, htid, hk, hp, hin, hno⟩ := marks_differs
  obtain ⟨hN, ha, hm0, hm2, hU⟩ := facts
  have hpr : (marked.1.tasks.getD 0 default).pullRequestWork = false := by decide +kernel
  have hA := h doneOut.1 (NewReport 400 aPass) hN ha (marked.1.tasks.getD 0 default) (by rw [plant_at]; exact hm0)
    hd hm (by rw [hid]; exact hU)
  simp only [hpr, Bool.false_eq_true, ↓reduceIte] at hA
  rw [plant_at, hid] at hA
  obtain ⟨e, he, h1, h2, h3, h4, -⟩ := hA (marked.1.tasks.getD 2 default) hm2 0 hk hp hin
  exact hno ⟨e, he, h1, by rw [h2, htid], h3, h4⟩

/-- info: 'Workflow.Faults.DoneByPass.marks_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms marks_differs
/-- info: 'Workflow.Faults.DoneByPass.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.DoneByPass
