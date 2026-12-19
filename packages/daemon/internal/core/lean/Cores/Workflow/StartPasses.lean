import Cores.Workflow.Step

/-!
# The start pass runs again while it freed an agent

LEGION's ruling of 2026-12-19 11:23:24Z (INFRA-6532, on the merge of S3 with #10082's head 878283a5): the start pass of
`agentAvailable` runs again while a pass freed an agent (`startPasses`), the form of the settle's fixpoint of 01:41Z.
S3's start of a stale step at its own place (`rerunWaits`) puts its task's occupant in place of the one the task held,
and frees that agent after the pass went past an earlier held start that waits for it.

- `startPasses_induct`: what each pass keeps, the passes keep.
- `startPasses_enough` (termination): each pass that runs again shortens the queue (`agentWaiters.length`, the
  measure), so fuel past the queue's length is never spent, and `agentAvailable`'s fuel (the queue's length and one)
  reaches the fixpoint.
- `startPasses_last`: the passes end on a pass that frees no agent or starts no held start, unless the fuel ran out,
  which `startPasses_enough` rules out for `agentAvailable`'s fuel.
- `startPasses_once` (the control): a pass that frees no agent runs once, and the result is the one pass of today.
-/

namespace Workflow.StartPasses

open Workflow

theorem startPasses_zero (g : Int64) (p : Option WorkPoint) (st : Stepping) : startPasses g p 0 st = st := rfl

theorem startPasses_succ (g : Int64) (p : Option WorkPoint) (n : Nat) (st : Stepping) :
    startPasses g p (n + 1) st =
      if freesAgent st.s (startPass st g p).s &&
          (startPass st g p).s.agentWaiters.length < st.s.agentWaiters.length then
        startPasses g p n (startPass st g p)
      else startPass st g p := rfl

/-- What each pass keeps, the passes keep. -/
theorem startPasses_induct {P : Stepping → Prop} (g : Int64) (p : Option WorkPoint)
    (hstep : ∀ y, P y → P (startPass y g p)) : ∀ (n : Nat) (x : Stepping), P x → P (startPasses g p n x)
  | 0, _, hx => hx
  | n + 1, x, hx => by
    rw [startPasses_succ]
    split
    · exact startPasses_induct g p hstep n _ (hstep x hx)
    · exact hstep x hx

/-- Termination: past the queue's length, more fuel changes nothing. Each pass that runs again shortened the queue by
one at least, so at most `length` passes run again. -/
theorem startPasses_enough (g : Int64) (p : Option WorkPoint) :
    ∀ (n m : Nat) (st : Stepping), st.s.agentWaiters.length < n → n ≤ m →
      startPasses g p n st = startPasses g p m st
  | 0, _, _, h, _ => absurd h (Nat.not_lt_zero _)
  | n + 1, 0, _, _, hm => absurd hm (by omega)
  | n + 1, m + 1, st, h, hm => by
    rw [startPasses_succ, startPasses_succ]
    split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact startPasses_enough g p n m _ (by omega) (by omega)
    · rfl

/-- The passes end on a pass that frees no agent or shortens no queue: the result is one more pass of something, and
where the fuel exceeds the queue's length that last pass is the fixpoint's. -/
theorem startPasses_last (g : Int64) (p : Option WorkPoint) :
    ∀ (n : Nat) (st : Stepping), st.s.agentWaiters.length < n →
      ∃ y, startPasses g p n st = startPass y g p ∧
        ¬ (freesAgent y.s (startPass y g p).s = true ∧
            (startPass y g p).s.agentWaiters.length < y.s.agentWaiters.length)
  | 0, _, h => absurd h (Nat.not_lt_zero _)
  | n + 1, st, h => by
    rw [startPasses_succ]
    split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact startPasses_last g p n _ (by omega)
    · rename_i hc
      refine ⟨st, rfl, fun ⟨h1, h2⟩ => hc ?_⟩
      simp only [Bool.and_eq_true, decide_eq_true_eq]
      exact ⟨h1, h2⟩

/-- The control: a pass that frees no agent runs once, and the result is today's one pass. -/
theorem startPasses_once (g : Int64) (p : Option WorkPoint) (n : Nat) (st : Stepping)
    (h : freesAgent st.s (startPass st g p).s = false) : startPasses g p (n + 1) st = startPass st g p := by
  rw [startPasses_succ, h, Bool.false_and]
  rfl

/-- info: 'Workflow.StartPasses.startPasses_induct' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startPasses_induct
/-- info: 'Workflow.StartPasses.startPasses_enough' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startPasses_enough
/-- info: 'Workflow.StartPasses.startPasses_last' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startPasses_last
/-- info: 'Workflow.StartPasses.startPasses_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startPasses_once

end Workflow.StartPasses
