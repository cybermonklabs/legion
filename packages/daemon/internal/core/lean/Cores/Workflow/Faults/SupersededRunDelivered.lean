import Cores.Workflow.Faults.ResetReruns

/-!
# SupersededRunDelivered: a run under a later owe reads as delivered

The planted fault of `rerunDelivered` before CoreDeletions-2's c4ff4dda (Go `rerunDelivered`,
`core/workflow/approval.go:340-352` at 1d26d7c0): the start of a rerun place was read as delivered where its highest run
stood and no owe of that task, place and role had the run's own entry. A start owed after a newer commit has a later
entry, which no run has taken yet; read by equality, the run before it looked delivered. A reset then owed nothing at the
place (`rerunAgain`), while `supersedeReruns` withdrew the later owe, so nothing ran there again (CHECK's S3OnMain finding
C of 2026-12-20: owe 6 refused after run 5, then an approval's dismissal; Go red 521ab8b9). Since c4ff4dda an owe of
that place at the run's entry or a later one makes it undelivered (`o.Entry >= run.Entry`, `approval.go:354`).

Task `a` at its merge (4) with the reviewer's step (3) running again (`Faults/ResetReruns.lean`'s stepping), the
reviewer's run of entry 2 the highest there, and a start of entry 3 owed there after it.

- `fires`: the old reading takes the run of entry 2 for delivered, and the reset of the approval by a dismissal, through
  the copy's `rerunAgain` with the old reading (`rerunAgainWith`), owes no start at 3.
- `refutes`: that reset breaks `ResetRerun.ResetOwesUndelivered`; `control`: the copy meets it
  (`resetApproval_owes_undelivered`); `copy_is`: `rerunAgainWith` over the copy's reading is the copy's `rerunAgain`.
- `control_here`: the copy reads the place as undelivered and the same reset owes the start at 3; and with no later owe
  (the run of entry 2 alone) both readings take it for delivered and the reset owes nothing more there.
-/

namespace Workflow.Faults.SupersededRunDelivered

open Workflow Workflow.ResetRerun Workflow.Faults.ResetReruns
open Workflow.Rows.Fixtures (run)

/-- The copy's `rerunDelivered` before c4ff4dda: an owe of the run's own entry, and only that, makes the place
undelivered. -/
def rerunDeliveredEq (s : State) (t : Task) (place : Int64) : Bool :=
  let (step, ok) := stepAt t place
  if !ok || s.agentWaiters.any (fun w => w.task == t.id && w.place == place) then false
  else
    let (run, ran) := entryRun s.runs t.id place step.role
    ran && run.given &&
      !s.owed.any (fun o => o.task == t.id && o.place == place && o.role == step.role && o.entry == run.entry)

/-- The copy's `rerunAgain` (since 08819779 `bindMergePull`, then `bindReruns`, then `tellMerger`), reading whether the
first rerun was delivered by `deliv`. -/
def rerunAgainWith (deliv : State → Task → Int64 → Bool) (st : Stepping) (ti : Nat) (why : String)
    (stale : List Int64) (newCommit : Bool) : Stepping :=
  let st := bindMergePull st ti
  let before := st.s.tasks.getD ti default
  let joined := joinReruns before stale
  let delivered := match joined.head? with
    | none => false
    | some first => before.reruns.contains first && deliv st.s before first
  let st := supersedeReruns st before
  let t := withoutReruns before
  let t := if joined.isEmpty then t else { t with reruns := joined, rerunWhy := why }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := if newCommit || !delivered then oweRerun st ti else st
  tellMerger st ti

/-- Over the copy's reading, `rerunAgainWith` is the copy's `rerunAgain`. -/
theorem copy_is : rerunAgainWith rerunDelivered = rerunAgain := rfl

/-- The reviewer's run of entry 2 at 3, and a start of entry 3 owed there after it (a newer commit's), which no run has
taken. -/
def superseded : Stepping :=
  here true [3] (runs ++ [run "a" 3 Reviewer 2])
    [{ effect := 9, claim := "LEG-7/" ++ Reviewer, task := "a", place := 3, role := Reviewer, entry := 3 }] []

/-- The reviewer's run of entry 2 at 3, with no start owed after it. -/
def deliveredOnly : Stepping := here true [3] (runs ++ [run "a" 3 Reviewer 2]) [] []

/-- The fault fires: the old reading takes the run of entry 2 for delivered under the owe of entry 3, and the reset by a
dismissal owes no start at 3. -/
theorem fires :
    0 < superseded.s.tasks.length ∧ standing (superseded.s.tasks.getD 0 default) = Merging ∧
    superseded.s.pullRequest.approval.yes = true ∧
    (joinReruns (superseded.s.tasks.getD 0 default) [3]).head? = some 3 ∧
    (stepAt (superseded.s.tasks.getD 0 default) 3).2 = true ∧
    (stepAt (superseded.s.tasks.getD 0 default) 3).1.phase ≠ Merging ∧
    (false = true ∨ 3 ∉ (superseded.s.tasks.getD 0 default).reruns ∨
      rerunDelivered superseded.s (superseded.s.tasks.getD 0 default) 3 = false) ∧
    (superseded.s.tasks.getD 0 default).id = "a" ∧
    rerunDeliveredEq superseded.s (superseded.s.tasks.getD 0 default) 3 = true ∧
    ¬ OwesRerunAt (resetWith (rerunAgainWith rerunDeliveredEq) superseded 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- CLOSED: `ResetOwesUndelivered` refuses the reset through the old reading. -/
theorem refutes : ¬ ResetOwesUndelivered (resetWith (rerunAgainWith rerunDeliveredEq)) := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, -, h10⟩ := fires
  have e := h superseded 0 dismissed [3] false 3 h1 h2 h3 h4 h5 h6 h7
  rw [h8] at e
  exact h10 e

/-- The control: the copy's reset meets `ResetOwesUndelivered` (`resetApproval_owes_undelivered`). -/
theorem control : ResetOwesUndelivered Workflow.resetApproval := resetApproval_owes_undelivered

/-- The control on the same stepping: the copy reads the place as undelivered and the reset owes the start at 3. With no
start owed after the run of entry 2, both readings take it for delivered and the reset owes nothing more there. -/
theorem control_here :
    rerunDelivered superseded.s (superseded.s.tasks.getD 0 default) 3 = false ∧
    OwesRerunAt (Workflow.resetApproval superseded 0 dismissed [3] false).effects "a" 3 ∧
    rerunDelivered deliveredOnly.s (deliveredOnly.s.tasks.getD 0 default) 3 = true ∧
    rerunDeliveredEq deliveredOnly.s (deliveredOnly.s.tasks.getD 0 default) 3 = true ∧
    ¬ OwesRerunAt (Workflow.resetApproval deliveredOnly 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- info: 'Workflow.Faults.SupersededRunDelivered.copy_is' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_is
/-- info: 'Workflow.Faults.SupersededRunDelivered.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.SupersededRunDelivered.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SupersededRunDelivered.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.SupersededRunDelivered.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.SupersededRunDelivered
