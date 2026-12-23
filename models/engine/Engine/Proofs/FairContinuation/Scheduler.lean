import Lean.Elab.Tactic.Omega

namespace Engine.V7.Contracts.FairContinuation

universe u v

/-- `serves` names a selector, not a transition. Several selectors can be
served by one edge; each can also match arbitrarily many edges. -/
structure Schedule (State : Type u) (Label : Type v) where
  legal : State → Label → State → Prop
  serves : Nat → State → Label → State → Prop
  next : ∀ s, ∃ e t, legal s e t

namespace Schedule

variable {State : Type u} {Label : Type v}

def Enabled (sched : Schedule State Label) (s : State) (id : Nat) : Prop :=
  ∃ e t, sched.legal s e t ∧ sched.serves id s e t

private structure Selection (sched : Schedule State Label) (s : State) (rank : Nat → Nat) where
  label : Label
  after : State
  selected : Option Nat
  legal : sched.legal s label after
  served : ∀ id, selected = some id → sched.serves id s label after
  minimal : ∀ id, sched.Enabled s id → ∃ j, selected = some j ∧ rank j ≤ rank id

private theorem leastBelow (P : Nat → Prop) (bound : Nat) (nonempty : ∃ n ≤ bound, P n) :
    ∃ n, P n ∧ ∀ j, P j → n ≤ j := by
  induction bound with
  | zero =>
    obtain ⟨n, zero, holds⟩ := nonempty
    have atZero : n = 0 := Nat.eq_zero_of_le_zero zero
    subst n
    exact ⟨0, holds, fun j _ => Nat.zero_le j⟩
  | succ bound ih =>
    classical
    by_cases earlier : ∃ n ≤ bound, P n
    · exact ih earlier
    · obtain ⟨n, within, holds⟩ := nonempty
      have last : n = bound + 1 := by
        have late : ¬ n ≤ bound := fun low => earlier ⟨n, low, holds⟩
        omega
      subst n
      refine ⟨bound + 1, holds, fun j hj => ?_⟩
      have late : ¬ j ≤ bound := fun low => earlier ⟨j, low, hj⟩
      omega

private theorem someSelection (sched : Schedule State Label) (s : State) (rank : Nat → Nat) :
    Nonempty (Selection sched s rank) := by
  classical
  by_cases enabled : ∃ id, sched.Enabled s id
  · obtain ⟨id, witness⟩ := enabled
    obtain ⟨_, ⟨j, actionable, rankEq⟩, minimum⟩ :=
      leastBelow (fun n => ∃ j, sched.Enabled s j ∧ rank j = n) (rank id)
        ⟨rank id, Nat.le_refl _, id, witness, rfl⟩
    obtain ⟨e, t, legal, useful⟩ := actionable
    refine ⟨⟨e, t, some j, legal, ?_, ?_⟩⟩
    · intro i same
      cases Option.some.inj same
      exact useful
    · intro i can
      exact ⟨j, rfl, Nat.le_trans (Nat.le_of_eq rankEq) (minimum (rank i) ⟨i, can, rfl⟩)⟩
  · obtain ⟨e, t, legal⟩ := sched.next s
    refine ⟨⟨e, t, none, legal, ?_, ?_⟩⟩
    · intro _ impossible
      cases impossible
    · intro i can
      exact (enabled ⟨i, can⟩).elim

private noncomputable def choose (sched : Schedule State Label) (s : State) (rank : Nat → Nat) :
    Selection sched s rank := Classical.choice (someSelection sched s rank)

private structure Config (State : Type u) where
  state : State
  rank : Nat → Nat

private noncomputable def config (sched : Schedule State Label) (initial : State) : Nat → Config State
  | 0 => ⟨initial, id⟩
  | n + 1 =>
    let c := config sched initial n
    let edge := choose sched c.state c.rank
    ⟨edge.after, fun j => if edge.selected = some j then n + 1 + j else c.rank j⟩

private noncomputable def stepAt (sched : Schedule State Label) (initial : State) (n : Nat) :
    Selection sched (config sched initial n).state (config sched initial n).rank :=
  choose sched (config sched initial n).state (config sched initial n).rank

private theorem rankBounds (sched : Schedule State Label) (initial : State) (n j : Nat) :
    j ≤ (config sched initial n).rank j ∧ (config sched initial n).rank j ≤ n + j := by
  induction n with
  | zero => exact ⟨Nat.le_refl _, by simp [config]⟩
  | succ n prior =>
    change j ≤ (if (stepAt sched initial n).selected = some j then n + 1 + j else
      (config sched initial n).rank j) ∧
      (if (stepAt sched initial n).selected = some j then n + 1 + j else
        (config sched initial n).rank j) ≤ n + 1 + j
    by_cases picked : (stepAt sched initial n).selected = some j
    · simp only [picked, ite_true]; omega
    · simp only [picked, ite_false]; omega

private theorem rankMonotone (sched : Schedule State Label) (initial : State) (j : Nat) :
    ∀ a b : Nat, a ≤ b → (config sched initial a).rank j ≤ (config sched initial b).rank j := by
  intro a b before
  induction b generalizing a with
  | zero =>
    have same : a = 0 := Nat.eq_zero_of_le_zero before
    subst a
    exact Nat.le_refl _
  | succ b ih =>
    by_cases equal : a = b + 1
    · subst a; exact Nat.le_refl _
    · have earlier : a ≤ b := by omega
      apply Nat.le_trans (ih _ earlier)
      change (config sched initial b).rank j ≤
        (if (stepAt sched initial b).selected = some j then b + 1 + j else (config sched initial b).rank j)
      split
      · have bounded := (rankBounds sched initial b j).2
        omega
      · exact Nat.le_refl _

private theorem rankFixed (sched : Schedule State Label) (initial : State) (first j : Nat)
    (notPicked : ∀ n ≥ first, (stepAt sched initial n).selected ≠ some j) :
    ∀ n ≥ first, (config sched initial n).rank j = (config sched initial first).rank j := by
  intro n later
  induction n with
  | zero =>
    have same : first = 0 := Nat.eq_zero_of_le_zero later
    subst first
    rfl
  | succ n ih =>
    by_cases same : first = n + 1
    · subst first; rfl
    · have earlier : first ≤ n := by omega
      change (if (stepAt sched initial n).selected = some j then n + 1 + j else
        (config sched initial n).rank j) = _
      rw [ite_eq_right (notPicked n earlier)]
      exact ih earlier

private theorem latePicksExceed (sched : Schedule State Label) (initial : State) (bound j : Nat) :
    ∃ cut, ∀ n ≥ cut, (stepAt sched initial n).selected = some j →
      bound < (config sched initial n).rank j := by
  classical
  by_cases picked : ∃ n ≥ bound, (stepAt sched initial n).selected = some j
  · obtain ⟨n, later, seen⟩ := picked
    refine ⟨n + 1, fun k after _ => ?_⟩
    have grows : (config sched initial (n + 1)).rank j ≤ (config sched initial k).rank j :=
      rankMonotone sched initial j (n + 1) k after
    have refreshed : (config sched initial (n + 1)).rank j = n + 1 + j := by
      change (if (stepAt sched initial n).selected = some j then n + 1 + j else
        (config sched initial n).rank j) = n + 1 + j
      rw [ite_eq_left seen]
    omega
  · exact ⟨bound, fun n later seen => (picked ⟨n, later, seen⟩).elim⟩

private theorem finitelyManyLatePicksExceed (sched : Schedule State Label) (initial : State) (rankBound : Nat)
    (indexBound : Nat) : ∃ cut, ∀ n ≥ cut, ∀ j ≤ indexBound,
      (stepAt sched initial n).selected = some j → rankBound < (config sched initial n).rank j := by
  induction indexBound with
  | zero =>
    obtain ⟨cut, done⟩ := latePicksExceed sched initial rankBound 0
    refine ⟨cut, fun n later j zero picked => ?_⟩
    have same : j = 0 := Nat.eq_zero_of_le_zero zero
    subst j
    exact done n later picked
  | succ j ih =>
    obtain ⟨previous, done⟩ := ih
    obtain ⟨last, doneLast⟩ := latePicksExceed sched initial rankBound (j + 1)
    refine ⟨max previous last, fun n later i within picked => ?_⟩
    have prior : previous ≤ n := Nat.le_trans (Nat.le_max_left _ _) later
    have beyond : last ≤ n := Nat.le_trans (Nat.le_max_right _ _) later
    by_cases same : i = j + 1
    · subst i; exact doneLast n beyond picked
    · exact done n prior i (by omega) picked

/-- An opportunity that recurs infinitely often is served, even if it is
never present on a predetermined round-robin turn. A selected index moves
behind every fixed finite rank bound once the clock passes that bound. -/
theorem recurrentFairRun (sched : Schedule State Label) (initial : State) :
    ∃ state : Nat → State, ∃ label : Nat → Label,
      state 0 = initial ∧ (∀ n, sched.legal (state n) (label n) (state (n + 1))) ∧
      ∀ first id, (∀ k ≥ first, ∃ n ≥ k, sched.Enabled (state n) id) →
        ∃ n ≥ first, sched.serves id (state n) (label n) (state (n + 1)) := by
  refine ⟨fun n => (config sched initial n).state, fun n => (stepAt sched initial n).label,
    rfl, fun n => (stepAt sched initial n).legal, ?_⟩
  intro first id recurring
  classical
  apply Classical.byContradiction
  intro missing
  have neverPick : ∀ n ≥ first, (stepAt sched initial n).selected ≠ some id := by
    intro n later selected
    exact missing ⟨n, later, (stepAt sched initial n).served id selected⟩
  let bound := (config sched initial first).rank id
  obtain ⟨cut, past⟩ := finitelyManyLatePicksExceed sched initial bound bound
  obtain ⟨n, late, enabled⟩ := recurring (max first cut) (Nat.le_max_left _ _)
  have afterFirst : first ≤ n := Nat.le_trans (Nat.le_max_left _ _) late
  have afterCut : cut ≤ n := Nat.le_trans (Nat.le_max_right _ _) late
  obtain ⟨j, picked, preferred⟩ := (stepAt sched initial n).minimal id enabled
  have fixed := rankFixed sched initial first id neverPick n afterFirst
  have lower := (rankBounds sched initial n j).1
  have near : (config sched initial n).rank j ≤ bound := Nat.le_trans preferred (Nat.le_of_eq fixed)
  exact Nat.not_lt_of_ge near (past n afterCut j (Nat.le_trans lower near) picked)

#print axioms Enabled
#print axioms recurrentFairRun

end Schedule
end Engine.V7.Contracts.FairContinuation
