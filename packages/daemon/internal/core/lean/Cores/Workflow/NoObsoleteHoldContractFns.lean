import Cores.Workflow.NoObsoleteHoldContractWalk
import Cores.Workflow.StartAgentStep

/-!
# The loader's contract through the copy's functions

A rejoin clears the row of the step it enters. The row map below keeps the loader's contract when it keeps each key,
keeps completion on every row, and changes only rows of a task that does not wait for attestation.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-- A key-preserving row map finds the mapped row whenever the original lookup finds a row. -/
theorem rowOf_map_key (f : Row → Row)
    (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    (task : String) (place : Int64) (role : String) : ∀ rows : List Row,
    rowOf (rows.map f) task place role =
      if (rowOf rows task place role).2 then (f (rowOf rows task place role).1, true) else rowOf rows task place role
  | [] => rfl
  | x :: rows => by
    rw [List.map_cons, rowOf_cons, rowOf_cons]
    obtain ⟨h1, h2, h3⟩ := hkey x
    rw [h1, h2, h3, rowOf_map_key f hkey task place role rows]
    split <;> simp_all

/-- A key-preserving map that changes only another task's rows leaves this row lookup unchanged. -/
theorem rowAt_map_other (f : Row → Row)
    (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    {target id : String} (hother : id ≠ target) (hfixed : ∀ r, r.task ≠ target → f r = r)
    (rows : List Row) (place : Int64) (role : String) :
    rowAt (rows.map f) id place role = rowAt rows id place role := by
  by_cases hf : (rowOf rows id place role).2 = true
  · have hk := (rowOf_key hf).1
    have he : f (rowOf rows id place role).1 = (rowOf rows id place role).1 :=
      hfixed _ (by rw [hk]; exact hother)
    unfold rowAt
    rw [rowOf_map_key f hkey, if_pos hf, he]
    rcases hq : rowOf rows id place role with ⟨r, b⟩
    rw [hq] at hf
    cases b <;> simp_all
  · unfold rowAt
    rw [rowOf_map_key f hkey, if_neg hf]

/-- Mapping rows preserves the contract when keys and completion are kept, and every changed row belongs to a task
that is not waiting for attestation. -/
theorem CK.mapRows {x : Stepping} {f : Row → Row} {target : String} (h : CK x)
    (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    (hcomplete : ∀ r ∈ x.s.rows, RowC (f r))
    (hfixed : ∀ r, r.task ≠ target → f r = r)
    (hnot : ∀ t ∈ x.s.tasks, t.id = target → ¬ (t.state = TaskRunning ∧ t.wait = WaitAttestation)) :
    CK { x with s.rows := x.s.rows.map f } := by
  refine ⟨h.ids, h.good, h.backed, ?_, h.merge, h.episodes, h.reserves, h.apart, h.lines, h.occupants, ?_, ?_⟩
  · intro t ht hr hw
    obtain ⟨hok, hwork⟩ := h.stands t ht hr hw
    refine ⟨hok, ?_⟩
    have hne : t.id ≠ target := fun he => hnot t ht he ⟨hr, hw⟩
    unfold WorkStandsDoc stepRow at hwork ⊢
    dsimp only
    rw [rowAt_map_other f hkey hne hfixed]
    exact hwork
  · intro r hr hc
    obtain ⟨r0, hr0, rfl⟩ := List.mem_map.mp hr
    exact hcomplete r0 hr0 hc
  · rw [List.pairwise_map]
    apply h.sorted.imp
    intro a b hab
    obtain ⟨a1, a2, a3⟩ := hkey a
    obtain ⟨b1, b2, b3⟩ := hkey b
    simpa only [a1, a2, a3, b1, b2, b3] using hab

/-- info: 'Workflow.NoObsoleteHold.rowOf_map_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowOf_map_key
/-- info: 'Workflow.NoObsoleteHold.rowAt_map_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_map_other
/-- info: 'Workflow.NoObsoleteHold.CK.mapRows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mapRows

end Workflow.NoObsoleteHold
