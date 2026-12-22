import Cores.Workflow.Step

/-!
# The settle of the attestations, pass by pass

`settleAttestations` repeats its whole pass (`settlePass`: the finish, then the rejoins, the gate reads and the moves)
until a pass changes nothing, bounded by the task count (`settleRounds`, `Step.lean`). This module reads that loop
pass by pass, for the proofs of the pass to reach the settle:

- `passes n st`: `n` passes from `st`, every one of them run.
- `settleRounds_stop`: the loop ran every pass its fuel allows, or it stopped at the first pass that emitted no effect,
  made no task done and left the count of tasks waiting for a verifying (`PassQuiet`), and returned that pass's output.
- `settleRounds_inv`, `settle_inv`: a property each pass keeps, the settle keeps.
- `settleRounds_rel`, `settle_rel`: a reflexive and transitive relation that each pass's input stands in to its output,
  wherever a property holds that each pass keeps, holds from a settle's input where that property holds to its output.
- `settle_from`: a relation from a fixed stepping that holds of the settle's input and that each pass keeps holds of
  the settle's output.
- `settle_of_pass_eq`: where the pass from `st` changes nothing, the settle is `st`.
-/

namespace Workflow

namespace SettleRepeat

/-- `n` passes of the settle from `st`, every one run. -/
def passes : Nat → Stepping → Stepping
  | 0, st => st
  | n + 1, st => passes n (settlePass st)

theorem passes_succ' : ∀ (n : Nat) (st : Stepping), passes (n + 1) st = settlePass (passes n st)
  | 0, _ => rfl
  | n + 1, st => by
    show passes (n + 1) (settlePass st) = settlePass (passes n (settlePass st))
    exact passes_succ' n (settlePass st)

/-- The loop's stop test (`settleRounds`): the pass from `x` emitted no effect, made no task done, and left the count
of tasks waiting for a verifying as it was (`verifyingWaits`: a rejoin held while a task verifies writes only that wait,
`waitVerifying`, and emits nothing). -/
def PassQuiet (x : Stepping) : Prop :=
  (settlePass x).effects.length = x.effects.length ∧ doneTasks (settlePass x).s.tasks = doneTasks x.s.tasks ∧
    verifyingWaits (settlePass x).s.tasks = verifyingWaits x.s.tasks

instance (x : Stepping) : Decidable (PassQuiet x) := by unfold PassQuiet; infer_instance

/-- The loop ran every pass its fuel allows, none of them quiet, or it stopped at the first quiet pass and returned that
pass's output. -/
theorem settleRounds_stop : ∀ (f : Nat) (st : Stepping),
    ((∀ i, i < f → ¬ PassQuiet (passes i st)) ∧ settleRounds f st = passes f st) ∨
      ∃ k, k < f ∧ PassQuiet (passes k st) ∧ (∀ i, i < k → ¬ PassQuiet (passes i st)) ∧
        settleRounds f st = settlePass (passes k st)
  | 0, _ => Or.inl ⟨fun i hi => absurd hi (Nat.not_lt_zero i), rfl⟩
  | f + 1, st => by
    unfold settleRounds
    dsimp only
    by_cases hq : PassQuiet st
    · have hb : ((settlePass st).effects.length == st.effects.length &&
          doneTasks (settlePass st).s.tasks == doneTasks st.s.tasks &&
          verifyingWaits (settlePass st).s.tasks == verifyingWaits st.s.tasks) = true := by
        simp only [Bool.and_eq_true, beq_iff_eq, and_assoc]
        exact hq
      rw [if_pos hb]
      exact Or.inr ⟨0, Nat.zero_lt_succ f, hq, fun i hi => absurd hi (Nat.not_lt_zero i), rfl⟩
    · have hb : ¬ ((settlePass st).effects.length == st.effects.length &&
          doneTasks (settlePass st).s.tasks == doneTasks st.s.tasks &&
          verifyingWaits (settlePass st).s.tasks == verifyingWaits st.s.tasks) = true := by
        simp only [Bool.and_eq_true, beq_iff_eq, and_assoc]
        exact hq
      rw [if_neg hb]
      rcases settleRounds_stop f (settlePass st) with ⟨hnq, h⟩ | ⟨k, hk, hqk, hfirst, h⟩
      · refine Or.inl ⟨fun i hi => ?_, h⟩
        cases i with
        | zero => exact hq
        | succ i => exact hnq i (Nat.lt_of_succ_lt_succ hi)
      · refine Or.inr ⟨k + 1, Nat.succ_lt_succ hk, hqk, fun i hi => ?_, h⟩
        cases i with
        | zero => exact hq
        | succ i => exact hfirst i (Nat.lt_of_succ_lt_succ hi)

/-- A property each pass keeps, the loop keeps. -/
theorem settleRounds_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePass x)) :
    ∀ (f : Nat) (st : Stepping), I st → I (settleRounds f st)
  | 0, _, h => h
  | f + 1, st, h => by
    unfold settleRounds
    dsimp only
    split
    · exact hI st h
    · exact settleRounds_inv I hI f (settlePass st) (hI st h)

/-- A property each pass keeps, the settle keeps. -/
theorem settle_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePass x)) (st : Stepping) (h : I st) :
    I (settleAttestations st) :=
  settleRounds_inv I hI _ st h

/-- A reflexive and transitive relation that each pass's input stands in to its output, wherever `I` holds, which each
pass keeps, holds from a loop's input where `I` holds to its output. -/
theorem settleRounds_rel (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePass x)) (R : Stepping → Stepping → Prop)
    (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c) (hstep : ∀ x, I x → R x (settlePass x)) :
    ∀ (f : Nat) (st : Stepping), I st → R st (settleRounds f st)
  | 0, st, _ => hrefl st
  | f + 1, st, h => by
    unfold settleRounds
    dsimp only
    split
    · exact hstep st h
    · exact htrans _ _ _ (hstep st h) (settleRounds_rel I hI R hrefl htrans hstep f (settlePass st) (hI st h))

/-- The same of the settle. -/
theorem settle_rel (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePass x)) (R : Stepping → Stepping → Prop)
    (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c) (hstep : ∀ x, I x → R x (settlePass x))
    (st : Stepping) (h : I st) : R st (settleAttestations st) :=
  settleRounds_rel I hI R hrefl htrans hstep _ st h

/-- A relation between a stepping and one later in the loop: each pass of an invariant keeps it with its first
argument fixed. -/
theorem settle_from (I : Stepping → Prop) (hI : ∀ x, I x → I (settlePass x)) (R : Stepping → Stepping → Prop)
    (hstep : ∀ a x, I x → R a x → R a (settlePass x)) (a st : Stepping) (h : I st) (hR : R a st) :
    R a (settleAttestations st) :=
  settle_inv (fun x => I x ∧ R a x) (fun x hx => ⟨hI x hx.1, hstep a x hx.1 hx.2⟩) st ⟨h, hR⟩ |>.2

/-- Where the pass from `st` changes nothing, the settle is `st`. -/
theorem settle_of_pass_eq {st : Stepping} (h : settlePass st = st) : settleAttestations st = st := by
  unfold settleAttestations settleRounds
  dsimp only
  rw [h]
  simp

end SettleRepeat

/-- info: 'Workflow.SettleRepeat.passes_succ'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.passes_succ'
/-- info: 'Workflow.SettleRepeat.settleRounds_stop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settleRounds_stop
/-- info: 'Workflow.SettleRepeat.settleRounds_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settleRounds_inv
/-- info: 'Workflow.SettleRepeat.settle_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_inv
/-- info: 'Workflow.SettleRepeat.settleRounds_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settleRounds_rel
/-- info: 'Workflow.SettleRepeat.settle_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_rel
/-- info: 'Workflow.SettleRepeat.settle_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_from
/-- info: 'Workflow.SettleRepeat.settle_of_pass_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_of_pass_eq

end Workflow
