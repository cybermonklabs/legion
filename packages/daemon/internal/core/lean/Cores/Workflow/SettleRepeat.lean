import Cores.Workflow.Step

/-!
# The settle of the attestations, round by round

`settleAttestations` repeats its round (`attestRound`: the owner's sign-off pass, `settleSignOffs`, then the whole pass
of the attestation settle, `settlePass`) until a round changes nothing, bounded by the task count (`settleRounds`,
`Step.lean`). This module reads that loop round by round, for the proofs of the round to reach the settle:

- `rounds n st`: `n` rounds from `st`, every one of them run; `passes n st`: `n` passes of the attestation settle
  alone (`settlePass`), which `SettleFixpoint` counts within the rounds, and `PassQuiet`, the stop test read of one pass.
- `settleRounds_stop`: the loop ran every round its fuel allows, or it stopped at the first round that emitted no
  effect, made no task done and left the count of tasks waiting for a verifying (`RoundQuiet`), and returned that
  round's output.
- `settleRounds_inv`: the rounds keep what one round keeps. `settle_inv` and `settle_inv_of` also check
  deferred verification, so their conclusions describe the full settle.
- `settleRounds_rel`, `settle_rel`, `settle_rel_of`: a reflexive, transitive relation preserved by each
  round holds from the input to the end of the rounds, before deferred verification.
- `settle_from`, `settle_from_of`: a relation from a fixed stepping that holds at the input and is
  preserved by each round and by deferred verification holds at the settle's output.
- `settle_of_round_eq`: where the round from `st` changes nothing, the settle applies only `verifyUnmerged`.
-/

namespace Workflow

namespace SettleRepeat

/-- The round checks parts before the owner's sign-offs and the attestation pass. -/
theorem attestRound_eq (st : Stepping) : attestRound st = settlePass (settleSignOffs (settleParts st)) := rfl

/-- The part pass keeps any invariant preserved by a group return or the append of its notice. -/
theorem settleParts_inv (K : Stepping → Prop)
    (hReturn : ∀ x i, subOwnerTask (x.s.tasks.getD i default) = true →
      onMain (x.s.tasks.getD i default) = false → K x → K (returnSubOwner x i))
    (hNotice : ∀ x mark notice, K x →
      K (emit { x with s.told := putTold x.s.told mark }
        { (default : Effect) with kind := EffectNotice, notice := notice }).2)
    (x : Stepping) (hx : K x) : K (settleParts x) := by
  have step (x : Stepping) (i : Nat) (h : K x) : K (settlePart x i) := by
    rcases settlePart_cases x i with e | ⟨e, hg, hm⟩ | ⟨mark, notice, e⟩
    · rw [e]; exact h
    · rw [e]; exact hReturn x i hg hm h
    · rw [e]; exact hNotice x mark notice h
  have loop : ∀ (indices : List Nat) (x : Stepping), K x →
      K (forIn (m := Id) indices x (fun i y => pure (ForInStep.yield (settlePart y i)))) := by
    intro indices
    induction indices with
    | nil => exact fun _ h => h
    | cons i indices ih =>
      intro x h
      rw [List.forIn_cons]
      exact ih _ (step x i h)
  unfold settleParts
  dsimp only [Id.run, pure, bind]
  split
  · exact hx
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact loop _ _ hx

/-- `n` rounds of the settle from `st`, every one run. -/
def rounds : Nat → Stepping → Stepping
  | 0, st => st
  | n + 1, st => rounds n (attestRound st)

theorem rounds_succ' : ∀ (n : Nat) (st : Stepping), rounds (n + 1) st = attestRound (rounds n st)
  | 0, _ => rfl
  | n + 1, st => by
    show rounds (n + 1) (attestRound st) = attestRound (rounds n (attestRound st))
    exact rounds_succ' n (attestRound st)

/-- The loop's stop test (`settleRounds`): the round from `x` emitted no effect, made no task done, and left the count
of tasks waiting for a verifying as it was (`verifyingWaits`: a rejoin held while a task verifies writes only that wait,
`waitVerifying`, and emits nothing). -/
def RoundQuiet (x : Stepping) : Prop :=
  (attestRound x).effects.length = x.effects.length ∧ doneTasks (attestRound x).s.tasks = doneTasks x.s.tasks ∧
    verifyingWaits (attestRound x).s.tasks = verifyingWaits x.s.tasks

instance (x : Stepping) : Decidable (RoundQuiet x) := by unfold RoundQuiet; infer_instance

/-- `n` passes of the attestation settle alone from `st`, every one run. -/
def passes : Nat → Stepping → Stepping
  | 0, st => st
  | n + 1, st => passes n (settlePass st)

theorem passes_succ' : ∀ (n : Nat) (st : Stepping), passes (n + 1) st = settlePass (passes n st)
  | 0, _ => rfl
  | n + 1, st => by
    show passes (n + 1) (settlePass st) = settlePass (passes n (settlePass st))
    exact passes_succ' n (settlePass st)

/-- The pass from `x` emitted no effect, made no task done, and left the count of tasks waiting for a verifying as it was
(`verifyingWaits`: a rejoin held while a task verifies writes only that wait, `waitVerifying`, and emits nothing). -/
def PassQuiet (x : Stepping) : Prop :=
  (settlePass x).effects.length = x.effects.length ∧ doneTasks (settlePass x).s.tasks = doneTasks x.s.tasks ∧
    verifyingWaits (settlePass x).s.tasks = verifyingWaits x.s.tasks

instance (x : Stepping) : Decidable (PassQuiet x) := by unfold PassQuiet; infer_instance

/-- The loop ran every round its fuel allows, none of them quiet, or it stopped at the first quiet round and returned
that round's output. -/
theorem settleRounds_stop : ∀ (f : Nat) (st : Stepping),
    ((∀ i, i < f → ¬ RoundQuiet (rounds i st)) ∧ settleRounds f st = rounds f st) ∨
      ∃ k, k < f ∧ RoundQuiet (rounds k st) ∧ (∀ i, i < k → ¬ RoundQuiet (rounds i st)) ∧
        settleRounds f st = attestRound (rounds k st)
  | 0, _ => Or.inl ⟨fun i hi => absurd hi (Nat.not_lt_zero i), rfl⟩
  | f + 1, st => by
    unfold settleRounds
    dsimp only
    by_cases hq : RoundQuiet st
    · have hb : ((attestRound st).effects.length == st.effects.length &&
          doneTasks (attestRound st).s.tasks == doneTasks st.s.tasks &&
          verifyingWaits (attestRound st).s.tasks == verifyingWaits st.s.tasks) = true := by
        simp only [Bool.and_eq_true, beq_iff_eq, and_assoc]
        exact hq
      rw [if_pos hb]
      exact Or.inr ⟨0, Nat.zero_lt_succ f, hq, fun i hi => absurd hi (Nat.not_lt_zero i), rfl⟩
    · have hb : ¬ ((attestRound st).effects.length == st.effects.length &&
          doneTasks (attestRound st).s.tasks == doneTasks st.s.tasks &&
          verifyingWaits (attestRound st).s.tasks == verifyingWaits st.s.tasks) = true := by
        simp only [Bool.and_eq_true, beq_iff_eq, and_assoc]
        exact hq
      rw [if_neg hb]
      rcases settleRounds_stop f (attestRound st) with ⟨hnq, h⟩ | ⟨k, hk, hqk, hfirst, h⟩
      · refine Or.inl ⟨fun i hi => ?_, h⟩
        cases i with
        | zero => exact hq
        | succ i => exact hnq i (Nat.lt_of_succ_lt_succ hi)
      · refine Or.inr ⟨k + 1, Nat.succ_lt_succ hk, hqk, fun i hi => ?_, h⟩
        cases i with
        | zero => exact hq
        | succ i => exact hfirst i (Nat.lt_of_succ_lt_succ hi)

/-- A property each round keeps, the loop keeps. -/
theorem settleRounds_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (attestRound x)) :
    ∀ (f : Nat) (st : Stepping), I st → I (settleRounds f st)
  | 0, _, h => h
  | f + 1, st, h => by
    unfold settleRounds
    dsimp only
    split
    · exact hI st h
    · exact settleRounds_inv I hI f (attestRound st) (hI st h)

/-- A property the rounds and the deferred verification keep, the settle keeps. -/
theorem settle_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (attestRound x))
    (hV : ∀ x, I x → I (verifyUnmerged x)) (st : Stepping) (h : I st) :
    I (settleAttestations st) :=
  hV _ (settleRounds_inv I hI _ st h)

/-- A property each of the round's passes and deferred verification keeps, the settle keeps. -/
theorem settle_inv_of (I : Stepping → Prop) (hP : ∀ x, I x → I (settlePass x))
    (hS : ∀ x, I x → I (settleSignOffs x)) (hParts : ∀ x, I x → I (settleParts x))
    (hV : ∀ x, I x → I (verifyUnmerged x)) (st : Stepping) (h : I st) : I (settleAttestations st) :=
  settle_inv I (fun x hx => hP _ (hS _ (hParts x hx))) hV st h

/-- A reflexive and transitive relation that each round's input stands in to its output, wherever `I` holds, which
each round keeps, holds from a loop's input where `I` holds to its output. -/
theorem settleRounds_rel (I : Stepping → Prop) (hI : ∀ x, I x → I (attestRound x)) (R : Stepping → Stepping → Prop)
    (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c) (hstep : ∀ x, I x → R x (attestRound x)) :
    ∀ (f : Nat) (st : Stepping), I st → R st (settleRounds f st)
  | 0, st, _ => hrefl st
  | f + 1, st, h => by
    unfold settleRounds
    dsimp only
    split
    · exact hstep st h
    · exact htrans _ _ _ (hstep st h) (settleRounds_rel I hI R hrefl htrans hstep f (attestRound st) (hI st h))

/-- The same through the settle's rounds, before deferred verification. -/
theorem settle_rel (I : Stepping → Prop) (hI : ∀ x, I x → I (attestRound x)) (R : Stepping → Stepping → Prop)
    (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c) (hstep : ∀ x, I x → R x (attestRound x))
    (st : Stepping) (h : I st) : R st (settleRounds (st.s.tasks.length + 1) st) :=
  settleRounds_rel I hI R hrefl htrans hstep _ st h

/-- The same, from what each of the round's passes keeps and stands in. -/
theorem settle_rel_of (I : Stepping → Prop) (hP : ∀ x, I x → I (settlePass x)) (hS : ∀ x, I x → I (settleSignOffs x))
    (hParts : ∀ x, I x → I (settleParts x))
    (R : Stepping → Stepping → Prop) (hrefl : ∀ x, R x x) (htrans : ∀ a b c, R a b → R b c → R a c)
    (hstepP : ∀ x, I x → R x (settlePass x)) (hstepS : ∀ x, I x → R x (settleSignOffs x))
    (hstepParts : ∀ x, I x → R x (settleParts x))
    (st : Stepping) (h : I st) : R st (settleRounds (st.s.tasks.length + 1) st) :=
  settle_rel I (fun x hx => hP _ (hS _ (hParts x hx))) R hrefl htrans
    (fun x hx => htrans _ _ _ (hstepParts x hx)
      (htrans _ _ _ (hstepS _ (hParts x hx)) (hstepP _ (hS _ (hParts x hx))))) st h

/-- A relation between a stepping and one later in the loop: each round of an invariant keeps it with its first
argument fixed. -/
theorem settle_from (I : Stepping → Prop) (hI : ∀ x, I x → I (attestRound x)) (R : Stepping → Stepping → Prop)
    (hstep : ∀ a x, I x → R a x → R a (attestRound x)) (hV : ∀ a x, I x → R a x → R a (verifyUnmerged x))
    (a st : Stepping) (h : I st) (hR : R a st) : R a (settleAttestations st) := by
  have hx := settleRounds_inv (fun x => I x ∧ R a x)
    (fun x hx => ⟨hI x hx.1, hstep a x hx.1 hx.2⟩) (st.s.tasks.length + 1) st ⟨h, hR⟩
  exact hV a _ hx.1 hx.2

/-- The same, from what each round's passes keep with the first argument fixed. -/
theorem settle_from_of (I : Stepping → Prop) (hP : ∀ x, I x → I (settlePass x)) (hS : ∀ x, I x → I (settleSignOffs x))
    (hParts : ∀ x, I x → I (settleParts x))
    (R : Stepping → Stepping → Prop) (hstepP : ∀ a x, I x → R a x → R a (settlePass x))
    (hstepS : ∀ a x, I x → R a x → R a (settleSignOffs x)) (hstepParts : ∀ a x, I x → R a x → R a (settleParts x))
    (hV : ∀ a x, I x → R a x → R a (verifyUnmerged x)) (a st : Stepping) (h : I st) (hR : R a st) :
    R a (settleAttestations st) :=
  settle_from I (fun x hx => hP _ (hS _ (hParts x hx))) R
    (fun a x hx hr => hstepP a _ (hS _ (hParts x hx))
      (hstepS a _ (hParts x hx) (hstepParts a x hx hr))) hV a st h hR

/-- Where the round from `st` changes nothing, only deferred verification can change it. -/
theorem settle_of_round_eq {st : Stepping} (h : attestRound st = st) : settleAttestations st = verifyUnmerged st := by
  unfold settleAttestations settleRounds
  dsimp only
  rw [h]
  simp

end SettleRepeat

/-- info: 'Workflow.SettleRepeat.attestRound_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.attestRound_eq
/-- info: 'Workflow.SettleRepeat.rounds_succ'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.rounds_succ'
/-- info: 'Workflow.SettleRepeat.passes_succ'' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.passes_succ'
/-- info: 'Workflow.SettleRepeat.settleRounds_stop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settleRounds_stop
/-- info: 'Workflow.SettleRepeat.settleRounds_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settleRounds_inv
/-- info: 'Workflow.SettleRepeat.settle_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_inv
/-- info: 'Workflow.SettleRepeat.settle_inv_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_inv_of
/-- info: 'Workflow.SettleRepeat.settleRounds_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settleRounds_rel
/-- info: 'Workflow.SettleRepeat.settle_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_rel
/-- info: 'Workflow.SettleRepeat.settle_rel_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_rel_of
/-- info: 'Workflow.SettleRepeat.settle_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_from
/-- info: 'Workflow.SettleRepeat.settle_from_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_from_of
/-- info: 'Workflow.SettleRepeat.settle_of_round_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleRepeat.settle_of_round_eq

end Workflow
