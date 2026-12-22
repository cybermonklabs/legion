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
- `old_false`: the statement before a0b5c07f, without its two guards (`settle.go:68-75`, commits 4187ac3c and 54283899:
  a lingering tree starts no rerun, and a replacement's reset takes the place of the start), is false of the copy's
  pass: on `carried` in a lingering tree it starts nothing.
-/

namespace Workflow.Faults.CarriedRerunsIdle

open Workflow Workflow.MergeProgress Workflow.Faults.ResetReruns
open Workflow.Rows.Fixtures (run)

/-- The copy's `settle` before ee7c1f79: no pass starts a carried rerun; the rest as the merged copy's (main's
`releaseVerifying` first, 9b985062). -/
def settleOld (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none)))
  (st.s, st.effects)

/-- The old settle's pass: none. -/
def passOld (st : Stepping) : Stepping := st

/-- ee7c1f79, with a0b5c07f's guards: where the one task at its merge has a first stale step at `place`, a step of its
line that is not a merge, nothing starts it in the state's generation (`rerunStarted`), the tree does not linger and no
replacement's reset takes the place of the start (`resetsForReplacement`), the pass owes or holds that start.
Restated (approved, 20q): the statement before added neither `st.s.lingers = false` nor
`resetsForReplacement st ti = false`, and is false since a0b5c07f (`old_false`). -/
def CarriedStarts (pass : Stepping → Stepping) : Prop :=
  ∀ st ti place, ti < st.s.tasks.length →
    (∀ j, j ≠ ti → standing (st.s.tasks.getD j default) ≠ Merging) →
    (st.s.tasks.getD ti default).reruns.head? = some place →
    (stepAt (st.s.tasks.getD ti default) place).2 = true →
    standing (st.s.tasks.getD ti default) = Merging →
    (stepAt (st.s.tasks.getD ti default) place).1.phase ≠ Merging →
    rerunStarted st.s (st.s.tasks.getD ti default) place = false →
    st.s.lingers = false → resetsForReplacement st ti = false →
    ∃ f ∈ (pass st).effects, StartsAt f (st.s.tasks.getD ti default).id place

/-- The statement before a0b5c07f: no guard for a lingering tree or a replacement's reset. -/
def CarriedStartsOld (pass : Stepping → Stepping) : Prop :=
  ∀ st ti place, ti < st.s.tasks.length →
    (∀ j, j ≠ ti → standing (st.s.tasks.getD j default) ≠ Merging) →
    (st.s.tasks.getD ti default).reruns.head? = some place →
    (stepAt (st.s.tasks.getD ti default) place).2 = true →
    standing (st.s.tasks.getD ti default) = Merging →
    (stepAt (st.s.tasks.getD ti default) place).1.phase ≠ Merging →
    rerunStarted st.s (st.s.tasks.getD ti default) place = false →
    ∃ f ∈ (pass st).effects, StartsAt f (st.s.tasks.getD ti default).id place

/-- A task not at its merge: no replacement's reset (`replacedAtMerge` reads the merge) and no carried rerun reaches
it, so `oweCarriedRerun` leaves the stepping as it was. -/
theorem oweCarriedRerun_other (x : Stepping) (j : Nat) (h : standing (x.s.tasks.getD j default) ≠ Merging) :
    oweCarriedRerun x j = x := by
  have hb : (standing (x.s.tasks.getD j default) == Merging) = false := by simpa using h
  have hr : resetsForReplacement x j = false := by
    unfold resetsForReplacement replacedAtMerge
    simp only [hb, Bool.false_and]
  unfold oweCarriedRerun
  dsimp only
  simp only [hr, Bool.false_eq_true, ↓reduceIte]
  split
  · rfl
  · split
    · rfl
    · rename_i hc
      exact (hc (by rw [Bool.or_eq_true, Bool.or_eq_true]; exact Or.inl (Or.inr (bne_iff_ne.mpr h)))).elim

/-- The task at its merge whose first carried rerun nothing starts, in a tree that does not linger and with no
replacement's reset: `oweCarriedRerun` is the start of that rerun (`oweRerun`). -/
theorem oweCarriedRerun_here (st : Stepping) (ti : Nat) (place : Int64)
    (hrs : resetsForReplacement st ti = false)
    (hh : (st.s.tasks.getD ti default).reruns.head? = some place)
    (hl : st.s.lingers = false) (hs : standing (st.s.tasks.getD ti default) = Merging)
    (hns : rerunStarted st.s (st.s.tasks.getD ti default) place = false) :
    oweCarriedRerun st ti = oweRerun st ti := by
  unfold oweCarriedRerun
  dsimp only
  simp only [hrs, hh, hl, hs, hns, bne_self_eq_false, Bool.or_self, Bool.false_or, Bool.false_eq_true, ↓reduceIte]

theorem oweCarriedReruns_starts : CarriedStarts oweCarriedReruns := by
  intro st ti place hlt hothers hh hok hs hm hns hl hrs
  let Done : Stepping → Prop := fun x => ∃ f ∈ x.effects, StartsAt f (st.s.tasks.getD ti default).id place
  have hhere : Done (oweCarriedRerun st ti) := by
    rw [oweCarriedRerun_here st ti place hrs hh hl hs hns]
    exact (oweRerun_starts st ti place hh hok hs hm).1
  have htasks : (oweCarriedRerun st ti).s.tasks = st.s.tasks := by
    rw [oweCarriedRerun_here st ti place hrs hh hl hs hns]
    exact Rows.oweRerun_tasks st ti
  have hfold : ∀ (l : List Nat) (x : Stepping), l.Nodup → x.s.tasks = st.s.tasks → (ti ∈ l → x = st) →
      (ti ∈ l ∨ Done x → Done (l.foldl oweCarriedRerun x)) := by
    intro l
    induction l with
    | nil => exact fun x _ _ _ h => h.resolve_left List.not_mem_nil
    | cons j l ih =>
      intro x hnd hx hst h
      rw [List.foldl_cons]
      obtain ⟨hj, hnd'⟩ := List.nodup_cons.mp hnd
      by_cases e : j = ti
      · have hxs : x = st := hst (List.mem_cons.mpr (Or.inl e.symm))
        rw [hxs, e]
        exact ih _ hnd' htasks (fun hm' => absurd hm' (e ▸ hj)) (Or.inr hhere)
      · have ho : oweCarriedRerun x j = x := oweCarriedRerun_other x j (by rw [hx]; exact hothers j e)
        rw [ho]
        refine ih x hnd' hx (fun hm' => hst (List.mem_cons_of_mem _ hm')) ?_
        rcases h with h | h
        · rcases List.mem_cons.mp h with h | h
          · exact absurd h.symm e
          · exact Or.inl h
        · exact Or.inr h
  exact hfold (List.range st.s.tasks.length) st (List.nodup_range ..) rfl (fun _ => rfl)
    (Or.inl (List.mem_range.mpr hlt))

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

/-- The control: the copy's pass owes or holds the start of every carried rerun nothing starts, in a tree that does not
linger and where no replacement's reset takes its place. -/
theorem control : CarriedStarts oweCarriedReruns := oweCarriedReruns_starts

/-- `carried` in a lingering tree. -/
def lingering : State := { carried with lingers := true }

/-- The statement before a0b5c07f is false of the copy's pass: on `carried` in a lingering tree every premise of it
holds, and the pass starts nothing (`settle.go:68-75` at a0b5c07f: a lingering tree starts no rerun). -/
theorem old_false : ¬ CarriedStartsOld oweCarriedReruns := fun h => by
  have hlen : lingering.tasks.length = 1 := by decide +kernel
  have hothers : ∀ j, j ≠ 0 → standing (lingering.tasks.getD j default) ≠ Merging := fun j hj => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
    decide +kernel
  have he : (oweCarriedReruns { s := lingering, effects := [], «at» := 500 }).effects = [] := by decide +kernel
  obtain ⟨f, hf, -⟩ := h { s := lingering, effects := [], «at» := 500 } 0 3 (by rw [hlen]; decide) hothers
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
  rw [he] at hf
  exact absurd hf List.not_mem_nil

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
/-- info: 'Workflow.Faults.CarriedRerunsIdle.old_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_false
/-- info: 'Workflow.Faults.CarriedRerunsIdle.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.CarriedRerunsIdle.control_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_owed

end Workflow.Faults.CarriedRerunsIdle
