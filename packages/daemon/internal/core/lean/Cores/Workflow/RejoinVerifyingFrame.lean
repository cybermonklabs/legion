import Cores.Workflow.StepVerifying

/-!
# RejoinVerifyingFrame: what the wait for a verifying writes

`waitVerifying` (`Step.lean`) writes only the wait of the task at its index, and only where that task is `holdable` (it
passed, or it runs and waits for its attestation) and does not already wait for the verifying. Every other field of the
stepping, and every other task, stays. These lemmas split on that condition (`Writes`) where `StepVerifying.lean`'s
`waitVerifying_cases` splits on the result.

- `waitVerifying_noop`, `waitVerifying_eq`: the two branches of `waitVerifying`.
- `waitVerifying_frame`: everything but the tasks stays; `waitVerifying_length`, `waitVerifying_ids`.
- `waitVerifying_getD_self`, `waitVerifying_getD_ne`: the task at the index now waits for the verifying, every other
  task stays.
- `waitVerifying_mem`: each task of the result is a task of the input, or a holdable one of them waiting for the
  verifying.
-/

namespace Workflow.RejoinVerifyingFrame

open Workflow

/-- `waitVerifying` writes the task at `ti`: that task is holdable and does not wait for the verifying yet. -/
def Writes (st : Stepping) (ti : Nat) : Prop :=
  holdable (st.s.tasks.getD ti default) = true ∧ (st.s.tasks.getD ti default).wait ≠ WaitVerifying

instance (st : Stepping) (ti : Nat) : Decidable (Writes st ti) := by unfold Writes; infer_instance

theorem writes_iff (st : Stepping) (ti : Nat) :
    (!holdable (st.s.tasks.getD ti default) || (st.s.tasks.getD ti default).wait == WaitVerifying) = false ↔
      Writes st ti := by
  unfold Writes
  simp only [Bool.or_eq_false_iff, Bool.not_eq_eq_eq_not, Bool.not_false, beq_eq_false_iff_ne, ne_eq]

theorem waitVerifying_noop (st : Stepping) (ti : Nat) (h : ¬ Writes st ti) : waitVerifying st ti = st := by
  unfold waitVerifying
  rw [if_pos]
  cases hc : (!holdable (st.s.tasks.getD ti default) || (st.s.tasks.getD ti default).wait == WaitVerifying)
  · exact absurd ((writes_iff st ti).1 hc) h
  · rfl

theorem waitVerifying_eq (st : Stepping) (ti : Nat) (h : Writes st ti) :
    waitVerifying st ti =
      { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitVerifying } } := by
  unfold waitVerifying
  rw [if_neg (by rw [(writes_iff st ti).2 h]; exact Bool.false_ne_true)]

/-- The write leaves every field of the stepping but the tasks. -/
theorem waitVerifying_frame (st : Stepping) (ti : Nat) :
    waitVerifying st ti = { st with s.tasks := (waitVerifying st ti).s.tasks } := by
  by_cases h : Writes st ti
  · rw [waitVerifying_eq st ti h]
  · rw [waitVerifying_noop st ti h]

theorem waitVerifying_length (st : Stepping) (ti : Nat) :
    (waitVerifying st ti).s.tasks.length = st.s.tasks.length :=
  (waitVerifying_tasks st ti).1

/-- A written task stands at an index of the tasks: the task past their end is not holdable. -/
theorem writes_lt {st : Stepping} {ti : Nat} (h : Writes st ti) : ti < st.s.tasks.length := by
  refine Nat.lt_of_not_le fun hn => ?_
  have hd : st.s.tasks.getD ti default = default := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none hn]
  have hp := h.1
  rw [hd] at hp
  exact absurd hp (by decide)

theorem waitVerifying_getD_self (st : Stepping) (ti : Nat) (h : Writes st ti) :
    (waitVerifying st ti).s.tasks.getD ti default = { st.s.tasks.getD ti default with wait := WaitVerifying } := by
  rw [waitVerifying_eq st ti h]
  show (st.s.tasks.set ti _).getD ti default = _
  simp [List.getD_eq_getElem?_getD, writes_lt h]

theorem waitVerifying_getD_ne (st : Stepping) (ti j : Nat) (hj : j ≠ ti) :
    (waitVerifying st ti).s.tasks.getD j default = st.s.tasks.getD j default := by
  rcases waitVerifying_getD st ti j with h | ⟨h, -⟩
  · exact h
  · exact absurd h hj

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    simp only [List.set_cons_succ, List.getD_cons_succ]
    rw [set_getD_self l i]

theorem waitVerifying_ids (st : Stepping) (ti : Nat) :
    (waitVerifying st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
  (waitVerifying_tasks st ti).2.1

/-- Each task of the write's result is a task of its input, or a holdable one of them waiting for the verifying. -/
theorem waitVerifying_mem (st : Stepping) (ti : Nat) :
    ∀ u ∈ (waitVerifying st ti).s.tasks,
      u ∈ st.s.tasks ∨ ∃ t ∈ st.s.tasks, holdable t = true ∧ u = { t with wait := WaitVerifying } := by
  intro u hu
  by_cases h : Writes st ti
  · rw [waitVerifying_eq st ti h] at hu
    rcases List.mem_or_eq_of_mem_set hu with hm | rfl
    · exact Or.inl hm
    · have hlt := writes_lt h
      refine Or.inr ⟨_, ?_, h.1, rfl⟩
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
      exact List.getElem_mem hlt
  · rw [waitVerifying_noop st ti h] at hu
    exact Or.inl hu

/-- info: 'Workflow.RejoinVerifyingFrame.waitVerifying_frame' depends on axioms: [propext] -/
#guard_msgs in #print axioms waitVerifying_frame
/-- info: 'Workflow.RejoinVerifyingFrame.waitVerifying_length' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms waitVerifying_length
/-- info: 'Workflow.RejoinVerifyingFrame.waitVerifying_getD_self' depends on axioms: [propext] -/
#guard_msgs in #print axioms waitVerifying_getD_self
/-- info: 'Workflow.RejoinVerifyingFrame.waitVerifying_getD_ne' depends on axioms: [propext] -/
#guard_msgs in #print axioms waitVerifying_getD_ne
/-- info: 'Workflow.RejoinVerifyingFrame.waitVerifying_ids' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms waitVerifying_ids
/-- info: 'Workflow.RejoinVerifyingFrame.waitVerifying_mem' depends on axioms: [propext] -/
#guard_msgs in #print axioms waitVerifying_mem

end Workflow.RejoinVerifyingFrame
