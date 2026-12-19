import Cores.Workflow.NoObsoleteHoldContractEnter
import Cores.Workflow.PullRequestRules

/-!
# The loader's contract through a report and a pull request event

A taken current report writes the row of its task's own step when it is outside `ForeignReport`. The row's completion
at the event's time makes that task's work stand. The row lookup uses the loader's sorted-row contract.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-- The task a report moves stands at a step whose work stands once the report's row is written. -/
def ReportStepStands (s : State) (at_ : Core.Time) (r : Report) : Prop :=
  Taken s r → Case.current s r = true → (Case.task s r).state = TaskRunning →
    WorkStandsDoc { s with rows := putRow s.rows (completedRow s at_ r) } (Case.task s r)

/-- A step row carrying a commit or record is a row kept in the state, not the default row. -/
theorem stepRow_kept {s : State} {t : Task}
    (hc : (stepRow s t).commit ≠ "" ∨ (stepRow s t).record ≠ "") : stepRow s t ∈ s.rows := by
  unfold stepRow rowAt at hc ⊢
  split at hc ⊢
  · rename_i hf
    exact rowOf_mem hf
  · simp at hc

/-- A task whose own step row carries work stands when the loader's completion contract holds. -/
theorem moveStands_of_row {s : State} {x : Stepping} {i : Nat} (h : HoldContract s) (ht : x.s.tasks = s.tasks)
    (hr : x.s.rows = s.rows)
    (hrow : ¬ ((stepRow s (s.tasks.getD i default)).commit == "" &&
      (stepRow s (s.tasks.getD i default)).record == "") = true) :
    MoveStands x i := by
  intro _
  rw [ht]
  refine workStands_congr hr (Or.inl ?_)
  have hc : (stepRow s (s.tasks.getD i default)).commit ≠ "" ∨
      (stepRow s (s.tasks.getD i default)).record ≠ "" := by
    by_cases h1 : (stepRow s (s.tasks.getD i default)).commit = ""
    · exact Or.inr fun h2 => hrow (by rw [h1, h2]; rfl)
    · exact Or.inl h1
  exact h.completed _ (stepRow_kept hc) hc

theorem completedRow_completed (s : State) (t : Core.Time) (r : Report) : (completedRow s t r).completed = t := by
  unfold completedRow ratedRow
  dsimp only
  split <;> split <;> rfl

theorem rolePlace_of {t : Task} {role : String} (hok : (stepAt t t.«at»).2 = true)
    (hr : (stepAt t t.«at»).1.role = role) : rolePlace t role = t.«at» := by
  have e : stepAt t t.«at» = ((stepAt t t.«at»).1, true) := by rw [← hok]
  unfold rolePlace
  rw [e]
  simp only [Id.run_bind, hr, beq_self_eq_true, Bool.and_self, ↓reduceIte, Id.run_pure]

theorem rowAt_key (rows : List Row) (id : String) (p : Int64) (role : String) :
    (rowAt rows id p role).task = id ∧ (rowAt rows id p role).place = p ∧ (rowAt rows id p role).role = role := by
  unfold rowAt
  dsimp only
  split
  · rename_i hf
    exact rowOf_key hf
  · exact ⟨rfl, rfl, rfl⟩

theorem completedRow_key (s : State) (t : Core.Time) (r : Report) :
    (completedRow s t r).task = (Case.row s r).task ∧ (completedRow s t r).place = (Case.row s r).place ∧
      (completedRow s t r).role = (Case.row s r).role := by
  unfold completedRow ratedRow
  dsimp only
  try (split <;> split <;> exact ⟨rfl, rfl, rfl⟩)

theorem at_ne_zero_of_ok {t : Task} (hok : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by
  intro h0
  unfold stepAt at hok
  rw [h0] at hok
  simp at hok

/-- A taken current report outside the foreign-row exclusion is of its task's own step. -/
theorem ofStep_of_taken_current {s : State} {r : Report} (hx : ¬ ForeignReport s r) (ht : Taken s r)
    (hc : Case.current s r = true) : OfStep (Case.task s r) r.role := by
  obtain ⟨_, _, hf, hp⟩ := ht.1.1.1
  by_contra hn
  exact hx ⟨hf, hp, hc, hn⟩

/-- The written row of a taken current report outside the exclusion is its task's completed step row. -/
theorem reportStepStands {s : State} {at_ : Core.Time} {r : Report} (h : HoldContract s) (hat : at_ ≠ 0)
    (hx : ¬ ForeignReport s r) : ReportStepStands s at_ r := by
  intro ht hc _
  obtain ⟨hok, hrole⟩ := ofStep_of_taken_current hx ht hc
  have hpl : Case.place s r = (Case.task s r).«at» := rolePlace_of hok hrole
  have hne : ((Case.task s r).«at» == 0) = false := by
    rw [beq_eq_false_iff_ne]; exact at_ne_zero_of_ok hok
  have hrow : Case.row s r = rowAt s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
    simp only [Case.row, hpl, hne, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  obtain ⟨k1, k2, k3⟩ := completedRow_key s at_ r
  obtain ⟨r1, r2, r3⟩ := rowAt_key s.rows (Case.task s r).id (Case.task s r).«at» r.role
  rw [hrow] at k1 k2 k3
  have hk1 : (completedRow s at_ r).task = (Case.task s r).id := k1.trans r1
  have hk2 : (completedRow s at_ r).place = (Case.task s r).«at» := k2.trans r2
  have hk3 : (completedRow s at_ r).role = (stepAt (Case.task s r) (Case.task s r).«at»).1.role :=
    k3.trans (r3.trans hrole.symm)
  have hsorted := putRow_sorted (rows := s.rows) h.sorted (completedRow s at_ r)
  have hat' := rowAt_sorted hsorted (mem_putRow_self s.rows (completedRow s at_ r))
  unfold WorkStandsDoc stepRow
  dsimp only
  rw [← hk3, ← hk2, ← hk1, hat']
  exact Or.inl (by rw [completedRow_completed]; exact hat)

/-- info: 'Workflow.NoObsoleteHold.completedRow_completed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completedRow_completed
/-- info: 'Workflow.NoObsoleteHold.rolePlace_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rolePlace_of
/-- info: 'Workflow.NoObsoleteHold.rowAt_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_key
/-- info: 'Workflow.NoObsoleteHold.stepRow_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepRow_kept
/-- info: 'Workflow.NoObsoleteHold.moveStands_of_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveStands_of_row
/-- info: 'Workflow.NoObsoleteHold.completedRow_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completedRow_key
/-- info: 'Workflow.NoObsoleteHold.at_ne_zero_of_ok' depends on axioms: [propext] -/
#guard_msgs in #print axioms at_ne_zero_of_ok
/-- info: 'Workflow.NoObsoleteHold.ofStep_of_taken_current' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ofStep_of_taken_current
/-- info: 'Workflow.NoObsoleteHold.reportStepStands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportStepStands

end Workflow.NoObsoleteHold
