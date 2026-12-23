import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.TerminalMarkerAge
import Engine.Proofs.R9BSilent.DrainSlot
import Engine.Proofs.R9BSilent.ConclusionSlot

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def DrainOrRunExit (r : Runner Original) (m : Nat) (key : EscalationKey) : Prop :=
  Outbox.DrainExitLabel (r.state m) (r.event m) key.issue ∨ IssueReplaced r (m + 1) key

private theorem firstWithin (P : Nat → Prop) (n bound : Nat) (witness : ∃ m, n ≤ m ∧ m ≤ bound ∧ P m) :
    ∃ m, n ≤ m ∧ m ≤ bound ∧ P m ∧ ∀ j, n ≤ j → j < m → ¬ P j := by
  induction bound with
  | zero =>
    obtain ⟨m, lo, hi, found⟩ := witness
    exact ⟨m, lo, hi, found, fun j lo hi => (by omega : False).elim⟩
  | succ bound earlier =>
    by_cases old : ∃ m, n ≤ m ∧ m ≤ bound ∧ P m
    · obtain ⟨m, lo, hi, found, first⟩ := earlier old
      exact ⟨m, lo, Nat.le_trans hi (Nat.le_succ _), found, first⟩
    · obtain ⟨m, lo, hi, found⟩ := witness
      exact ⟨m, lo, hi, found, fun j lo hi seen => old ⟨j, lo, by omega, seen⟩⟩

/-- Once this exact drain or run has an actual exit, choose its first
edge. The slot and generation do not change before that edge. A selected
finish or abort installs the same reservation on the same run. For a
terminal edge, use its exact release and disposition service. -/
theorem admittedDrainOfActualExit (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (old target : Mode) (current : (timed (r.state n)).current key)
    (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (phase : IssueDrainPhase (r.state n) key.issue old target)
    (exit : ∃ m ≥ n, Outbox.DrainExitLabel (r.state m) (r.event m) key.issue ∨ IssueReplaced r (m + 1) key)
    (terminal : ∀ m ≥ n, ∀ res epoch,
      (∀ j, n ≤ j → j ≤ m → CutoverRunAt (r.state j) key epoch res ∧ IssueDrainPhase (r.state j) key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch) →
      IssueReplaced r (m + 1) key → CutoverTerminalExit r m key epoch res) :
    CutoverOwed r n key := by
  obtain ⟨bound, after, found⟩ := exit
  obtain ⟨m, later, _, chosen, first⟩ := firstWithin (fun j => DrainOrRunExit r j key) n bound
    ⟨bound, after, Nat.le_refl _, found⟩
  let epoch := ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch
  have keepsKey (j : Nat) (lo : n ≤ j) (hi : j ≤ m) : ¬ IssueReplaced r j key := by
    by_cases same : j = n
    · subst j
      exact currentRunIsNotReplaced r boot n key current
    · intro replaced
      have pred : j = (j - 1) + 1 := by omega
      exact first (j - 1) (by omega) (by omega) (Or.inr (pred ▸ replaced))
  have noEarlier (j : Nat) (lo : n ≤ j) (hi : j < m) : ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue :=
    fun selected => first j lo hi (Or.inl selected)
  obtain ⟨res, held, belongs, paid⟩ := admitted
  have interval (j : Nat) (lo : n ≤ j) (hi : j ≤ m) :=
    R9BSilent.admittedSlotStaysThroughDrain r boot n m key epoch old target res limits config current held belongs paid
      phase rfl keepsKey noEarlier j lo hi
  have through (j : Nat) (lo : n ≤ j) (hi : j ≤ m) :
      CutoverRunAt (r.state j) key epoch res ∧ IssueDrainPhase (r.state j) key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch :=
    ⟨(interval j lo hi).1, (interval j lo hi).2.1, (interval j lo hi).2.2.1⟩
  obtain ⟨row, stored, matchesKey, stamp⟩ := (interval n (Nat.le_refl _) later).1.1
  refine ⟨row, old, target, res, stored, matchesKey, held, belongs, phase, stamp.symm, m, later, ?_, ?_⟩
  · simpa only [stamp] using through
  · rcases chosen with concluded | replaced
    · obtain ⟨generation, label⟩ := exitConcludes concluded
      obtain ⟨oldEpoch, owner, next, abort, edge, _⟩ := actualConclusion r boot config m key.issue generation label
      obtain ⟨sameOld, sameTarget⟩ := OpaqueModeDrain.Phase.draining.inj
        (edge.2.2.1.symm.trans (interval m later (Nat.le_refl _)).2.1)
      subst owner next
      have oldEq : oldEpoch = epoch := edge.2.2.2.1.symm.trans (interval m later (Nat.le_refl _)).2.2.1
      subst oldEpoch
      have kept := R9BSilent.cutoverKeepsRunAndReservation r m epoch key res old target abort
        (interval m later (Nat.le_refl _)).1 edge
      exact Or.inl ⟨abort, by simpa only [stamp] using edge, by simpa only [stamp] using kept⟩
    · exact Or.inr (by simpa only [stamp] using terminal m later res epoch through replaced)

#print axioms admittedDrainOfActualExit

end Engine.V7.Contracts.Proofs.R9
