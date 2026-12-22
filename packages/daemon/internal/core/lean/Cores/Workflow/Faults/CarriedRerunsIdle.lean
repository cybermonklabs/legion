import Cores.Workflow.MergeProgress
import Cores.Workflow.Faults.ResetReruns

/-!
# CarriedRerunsIdle: a re-admission's carried reruns that nothing starts stay idle

The planted fault of `settle` before CoreDeletions-2's ee7c1f79 (Go `core/workflow/settle.go` `settle`,
`oweCarriedReruns` and `rerunStarted` at ee7c1f79; CHECK's S3OnMain finding of 2026-12-20 18:16Z): a re-admission
carries a task's reruns into a new generation, while the end of the old generation's runs and of its held and owed starts
leaves none of the rerun's own starts standing, and no pass of the settle starts the first stale step again, so the task
stays idle at its merge with its merger told to hold. Task `a` implements (1), tests (2), is reviewed (3) and merges (4);
it stands at its merge, the reviewer's step at 3 stale, with no start owed or held there, no open run there and no run
raised there.

- `fires`: on that state the old settle (`settleOld`, no `oweCarriedReruns`) answers nothing for `a`: no start of 3 is
  owed or held, and `a` stays at its merge with its reruns `[3]`.
- `refutes`: the old settle's pass, which starts nothing (`passOld`), breaks `CarriedStarts`: where the one task at its
  merge has a first stale step that is a step of its line and not a merge, and nothing starts it, the pass owes or holds
  that start (`MergeProgress.StartsAt`).
- `control`: the copy's pass meets it (`oweCarriedReruns_starts`); `control_here`: the copy's settle on the same state
  owes or holds the start of 3.
- `control_owed`: where the start of 3 is already owed, the copy's settle owes it no second time.
-/

namespace Workflow.Faults.CarriedRerunsIdle

open Workflow Workflow.MergeProgress Workflow.Faults.ResetReruns
open Workflow.Rows.Fixtures (run)

/-- The copy's `settle` before ee7c1f79: no pass starts a carried rerun. -/
def settleOld (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))
  (st.s, st.effects)

/-- The old settle's pass: none. -/
def passOld (st : Stepping) : Stepping := st

/-- ee7c1f79: where the one task at its merge has a first stale step at `place`, a step of its line that is not a merge,
and nothing starts it in the state's generation (`rerunStarted`), the pass owes or holds that start. Restated for
a0b5c07f (commits 4187ac3c and 54283899): a lingering tree starts no rerun, and a task whose merge a replacement pull
request took is reset instead (`resetForReplacement`), so the tree does not linger and the task is no replacement. -/
def CarriedStarts (pass : Stepping → Stepping) : Prop :=
  ∀ st ti place, ti < st.s.tasks.length →
    (∀ j, j ≠ ti → standing (st.s.tasks.getD j default) ≠ Merging) →
    (st.s.tasks.getD ti default).reruns.head? = some place →
    (stepAt (st.s.tasks.getD ti default) place).2 = true →
    standing (st.s.tasks.getD ti default) = Merging →
    (stepAt (st.s.tasks.getD ti default) place).1.phase ≠ Merging →
    rerunStarted st.s (st.s.tasks.getD ti default) place = false →
    st.s.lingers = false → replacedAtMerge (st.s.tasks.getD ti default) = false →
    ∃ f ∈ (pass st).effects, StartsAt f (st.s.tasks.getD ti default).id place

/-- One task of the pass writes no task where that task is no replacement at its merge. -/
theorem oweCarriedRerun_tasks (x : Stepping) (j : Nat) (hr : replacedAtMerge (x.s.tasks.getD j default) = false) :
    (oweCarriedRerun x j).s.tasks = x.s.tasks := by
  unfold oweCarriedRerun
  dsimp only
  rw [Rows.resetsForReplacement_of_not hr, ite_eq_right Bool.false_ne_true]
  split
  · rfl
  · split
    · rfl
    · exact Rows.oweRerun_tasks _ _

theorem oweCarriedRerun_ext (x : Stepping) (j : Nat) (hr : replacedAtMerge (x.s.tasks.getD j default) = false) :
    Rows.Ext x.effects (oweCarriedRerun x j).effects := by
  unfold oweCarriedRerun
  dsimp only
  rw [Rows.resetsForReplacement_of_not hr, ite_eq_right Bool.false_ne_true]
  split
  · exact List.prefix_refl _
  · split
    · exact List.prefix_refl _
    · exact Rows.ext_oweRerun _ _ (List.prefix_refl _)

theorem oweCarriedReruns_starts : CarriedStarts oweCarriedReruns := by
  intro st ti place hlt hothers hh hok hs hm hns hlg hrep
  let Done : Stepping → Prop := fun x => ∃ f ∈ x.effects, StartsAt f (st.s.tasks.getD ti default).id place
  let Inv : Stepping → Prop := fun x => x.s.tasks = st.s.tasks ∧ (x = st ∨ Done x)
  -- No task of the pass is a replacement at its merge: the others do not stand there, and `ti` is none.
  have hrj : ∀ (x : Stepping) (j : Nat), x.s.tasks = st.s.tasks →
      replacedAtMerge (x.s.tasks.getD j default) = false := by
    intro x j hx
    rw [hx]
    by_cases hj : j = ti
    · rw [hj]; exact hrep
    · exact Rows.replacedAtMerge_of_standing (hothers j hj)
  have hdone : ∀ x j, x.s.tasks = st.s.tasks → Done x → Done (oweCarriedRerun x j) := fun x j hx ⟨f, hf, hsf⟩ =>
    ⟨f, mem_of_ext hf (oweCarriedRerun_ext x j (hrj x j hx)), hsf⟩
  have hstep : ∀ x j, Inv x → Inv (oweCarriedRerun x j) ∧ (j = ti → Done (oweCarriedRerun x j)) := by
    intro x j ⟨hxt, hx⟩
    have hat : x = st → j = ti → Done (oweCarriedRerun x j) := by
      intro e hj
      rw [e, hj]
      unfold oweCarriedRerun
      dsimp only
      rw [Rows.resetsForReplacement_of_not hrep, ite_eq_right Bool.false_ne_true, hh]
      dsimp only
      rw [ite_eq_right (by rw [hlg, hs, hns]; simp)]
      exact (oweRerun_starts _ _ place hh hok hs hm).1
    refine ⟨⟨(oweCarriedRerun_tasks x j (hrj x j hxt)).trans hxt, ?_⟩, fun hj => ?_⟩
    · rcases hx with e | hx
      · by_cases hj : j = ti
        · exact Or.inr (hat e hj)
        · left
          rw [e]
          unfold oweCarriedRerun
          dsimp only
          rw [Rows.resetsForReplacement_of_not (hrj st j rfl), ite_eq_right Bool.false_ne_true]
          split
          · rfl
          · rw [ite_eq_left (by
              rw [Bool.or_eq_true, Bool.or_eq_true]
              exact Or.inl (Or.inr (bne_iff_ne.mpr (hothers j hj))))]
      · exact Or.inr (hdone x j hxt hx)
    · rcases hx with e | hx
      · exact hat e hj
      · exact hdone x j hxt hx
  have hfold : ∀ (l : List Nat) (x : Stepping), Inv x →
      Inv (l.foldl oweCarriedRerun x) ∧ (ti ∈ l ∨ Done x → Done (l.foldl oweCarriedRerun x)) := by
    intro l
    induction l with
    | nil => exact fun x hx => ⟨hx, fun h => h.resolve_left List.not_mem_nil⟩
    | cons j l ih =>
      intro x hx
      obtain ⟨hi, hd⟩ := hstep x j hx
      obtain ⟨hi', hd'⟩ := ih _ hi
      refine ⟨hi', fun h => hd' ?_⟩
      rcases h with h | h
      · rcases List.mem_cons.mp h with e | h
        · exact Or.inr (hd e.symm)
        · exact Or.inl h
      · exact Or.inr (hdone x j hx.1 h)
  exact (hfold (List.range st.s.tasks.length) st ⟨rfl, Or.inl rfl⟩).2 (Or.inl (List.mem_range.mpr hlt))

/-- Task `a` at its merge, the reviewer's step at 3 stale; the runs raised are the implementer's and the tester's, the
re-admission having ended the reviewer's; nothing owed or held. -/
def carried : State :=
  let st := here false [3] [run "a" 1 Implementer 1, run "a" 2 Tester 1] [] []
  { st.s with pullRequest := { st.s.pullRequest with resetWhy := newWorkWhy, mergerTold := "hold@h2" } }

/-- The fault fires: the old settle starts nothing for `a`: no start of 3 owed or held, `a` at its merge with its reruns
`[3]`. -/
theorem fires :
    0 < carried.tasks.length ∧ standing (carried.tasks.getD 0 default) = Merging ∧
    (carried.tasks.getD 0 default).reruns = [3] ∧
    rerunStarted carried (carried.tasks.getD 0 default) 3 = false ∧
    (settleOld carried 500).2.any (fun f => (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) &&
      f.owe.task == "a" && f.owe.place == 3) = false ∧
    ((settleOld carried 500).1.tasks.getD 0 default).reruns = [3] ∧
    standing ((settleOld carried 500).1.tasks.getD 0 default) = Merging := by
  decide +kernel

/-- CLOSED: `CarriedStarts` refuses the old settle's pass, which starts nothing. -/
theorem refutes : ¬ CarriedStarts passOld := fun h => by
  have hlen : carried.tasks.length = 1 := by decide +kernel
  have hothers : ∀ j, j ≠ 0 → standing (carried.tasks.getD j default) ≠ Merging := fun j hj => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
    decide +kernel
  obtain ⟨f, hf, -⟩ := h { s := carried, effects := [], «at» := 500 } 0 3 (by rw [hlen]; decide) hothers
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
  exact absurd hf List.not_mem_nil

/-- The control: the copy's pass owes or holds the start of every carried rerun nothing starts. -/
theorem control : CarriedStarts oweCarriedReruns := oweCarriedReruns_starts

/-- The control on the same state: the copy's settle owes or holds the start of 3. -/
theorem control_here :
    (settle carried 500).2.any (fun f => (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) &&
      f.owe.task == "a" && f.owe.place == 3) = true := by
  decide +kernel

/-- The start of 3 already owed, of entry 2. -/
def owedAlready : State :=
  { carried with
    owed := [{ effect := 9, claim := "LEG-7/" ++ Reviewer, task := "a", place := 3, role := Reviewer, entry := 2 }] }

/-- The second control: where the start of 3 is already owed, the copy's settle owes it no second time. -/
theorem control_owed :
    rerunStarted owedAlready (owedAlready.tasks.getD 0 default) 3 = true ∧
    (settle owedAlready 500).2.any (fun f => (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) &&
      f.owe.task == "a" && f.owe.place == 3) = false := by
  decide +kernel

/-- info: 'Workflow.Faults.CarriedRerunsIdle.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.CarriedRerunsIdle.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.CarriedRerunsIdle.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.CarriedRerunsIdle.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.CarriedRerunsIdle.control_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_owed

end Workflow.Faults.CarriedRerunsIdle
