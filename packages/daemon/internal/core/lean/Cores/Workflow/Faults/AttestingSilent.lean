import Cores.Workflow.Proofs
set_option maxErrors 100000

/-!
# An attesting plan's taken report that moves nothing, made silent

Two faulted steps, each `Workflow.step` except on one input of an attesting plan, which they take (the key spent,
`movedAt` the time) and then emit nothing:

- `silentMerger`: the merger's completion at verifying while the issue waits for it. Clause 17 states its outcome on
  any plan, the attestations settled after: the wait cleared, the receipt kept and the close asked judged.
- `silentHeld`: an implementer's completion the route read no pull request for, while the pull request is open at
  another head. Clause 18 states it on an attesting plan: no task moves and the owner is told `pr-missing`.

The settle of the attestations only appends effects (`settle_grows`), so a step that emits nothing fails both.
-/

namespace Workflow.Faults.AttestingSilent

open Workflow Workflow.Witness

def mergerPlan : State := { verifying with attests := true }

def silentMerger (s : State) (e : Event) : State × List Effect :=
  if s = mergerPlan ∧ e = NewReport 200 merger then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

def heldPlan : State := { at_ 2 with attests := true }

def heldReport : Report := { implementer with gitHubUnread := true, commit := "h9" }

def silentHeld (s : State) (e : Event) : State × List Effect :=
  if s = heldPlan ∧ e = NewReport 200 heldReport then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

theorem silences :
    (Taken mergerPlan merger ∧ ¬ Current mergerPlan merger ∧ MergerCompletes mergerPlan merger ∧
      (silentMerger mergerPlan (NewReport 200 merger)).2 = [] ∧ (step mergerPlan (NewReport 200 merger)).2 ≠ []) ∧
    (Valid heldPlan heldReport ∧ ¬ LateReviewed heldPlan heldReport ∧ HeldImplementation heldPlan heldReport ∧
      (silentHeld heldPlan (NewReport 200 heldReport)).2 = [] ∧ (step heldPlan (NewReport 200 heldReport)).2 ≠ []) := by
  decide +kernel

theorem settled_ne {pre : Stepping} {out : State × List Effect} (hS : Settles pre out) (h : pre.effects ≠ []) :
    out.2 ≠ [] := by
  obtain ⟨m, hm⟩ := settle_grows pre
  intro he
  have h2 := congrArg Prod.snd hS
  simp only at h2
  rw [he, hm] at h2
  exact h (List.append_eq_nil_iff.mp h2.symm).1

/-- Clause 17 fails: the merger's completion asks the close judged, and `silentMerger` emits nothing. -/
theorem refutes_merger : ¬ ValidReportAdvances silentMerger := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hM, -, -, -, -⟩ :=
    h.at mergerPlan 200 merger (by decide +kernel)
  obtain ⟨⟨hT, hnc, hmc, he, -⟩, -⟩ := silences
  obtain ⟨pre, hS, hO⟩ := hM hT hnc hmc
  exact settled_ne hS (same_ne hO.2.2.2.2.2.2.2 (by simp)) he

/-- Clause 18 fails: the held implementation tells the owner `pr-missing`, and `silentHeld` emits nothing. -/
theorem refutes_held : ¬ ValidReportAdvances silentHeld := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hH, -, -⟩ :=
    h.at heldPlan 200 heldReport (by decide +kernel)
  obtain ⟨-, ⟨hv, hnl, hh, he, -⟩⟩ := silences
  obtain ⟨pre, hS, -, -, -, -, -, hSame, -⟩ := hH hv rfl hnl hh
  exact settled_ne hS (same_ne hSame (by simp)) he

/-- info: 'Workflow.Faults.AttestingSilent.refutes_merger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_merger
/-- info: 'Workflow.Faults.AttestingSilent.refutes_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_held
/-- info: 'Workflow.Faults.AttestingSilent.silences' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silences

end Workflow.Faults.AttestingSilent
