import Engine.Proofs.Outbox.DrainProgress
import Engine.Proofs.R9BSilent.DrainProgress
import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9ARecovery.FirstFence
import Engine.Proofs.R9A.ReceiptProgress

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem conclusionLabelImpliesExit {s : RuleRunner.State} {event issue generation}
    (concludes : Ownership.Concludes s event issue generation) : Outbox.DrainExitLabel s event issue := by
  rcases concludes with ⟨epoch, target, label, _⟩ | ⟨epoch, label, _⟩ | ⟨attached, ⟨epoch, target, label, _⟩ | ⟨epoch, label, _⟩⟩
  · exact Or.inl ⟨epoch, target, label⟩
  · exact Or.inr (Or.inl ⟨epoch, label⟩)
  · exact Or.inr (Or.inr ⟨attached, Or.inl ⟨epoch, target, label⟩⟩)
  · exact Or.inr (Or.inr ⟨attached, Or.inr ⟨epoch, label⟩⟩)

private theorem nativeExitHasDispatchOwner {s t : NativeDrain.State} {f g : TimedFleet.State} {p e issue}
    (move : NativeDrain.Step s f p e t g)
    (exit : (∃ epoch target, e = .finishSwitch issue epoch target) ∨ (∃ epoch, e = .abortSwitch issue epoch)) :
    p = .dispatch := by
  rcases exit with ⟨epoch, target, rfl⟩ | ⟨epoch, rfl⟩ <;> cases move <;> rfl

private theorem attachedExitHasDispatchOwner {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p (.mode event) t)
    (exit : (∃ epoch target, event = .finishSwitch epoch target) ∨ (∃ epoch, event = .abortSwitch epoch)) :
    p = .dispatch := by
  rcases exit with ⟨epoch, target, rfl⟩ | ⟨epoch, rfl⟩ <;> cases move <;> cases ‹OpaqueModeDrain.Step _ _ _ _ _› <;> rfl

private theorem drainExitOwned (r : Runner Original) (n issue : Nat)
    (exit : Outbox.DrainExitLabel (r.state n) (r.event n) issue) : r.owner n = .dispatch := by
  rcases exit with ⟨epoch, target, label⟩ | ⟨epoch, label⟩ | ⟨bound, ⟨epoch, target, label⟩ | ⟨epoch, label⟩⟩
  · have edge := (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
    exact nativeExitHasDispatchOwner edge (Or.inl ⟨epoch, target, rfl⟩)
  · have edge := (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
    exact nativeExitHasDispatchOwner edge (Or.inr ⟨epoch, rfl⟩)
  · have edge := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    exact attachedExitHasDispatchOwner edge (Or.inl ⟨epoch, target, rfl⟩)
  · have edge := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    exact attachedExitHasDispatchOwner edge (Or.inr ⟨epoch, rfl⟩)

/-- A surviving fence does not drift to a later issue mode stamp before its
first actual finish or abort. This applies to either control route. -/
theorem drainingRowKeepsFenceBeforeExit (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (start m issue epoch : Nat) (old target : Mode)
    (later : start ≤ m) (initial : ∃ row, (world (r.state start)).dispatch.issues issue = some row ∧ row.modeEpoch = epoch)
    (phase : IssueDrainPhase (r.state start) issue old target)
    (stamp : ((r.state start).native.drain.ledger (timed (r.state start)) issue).epoch = epoch)
    (noExit : ∀ j, start ≤ j → j < m → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue) :
    ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ row.modeEpoch = epoch := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  revert noExit
  induction k with
  | zero => intro _; exact initial
  | succ k previous =>
    intro noExit
    let n := start+k
    have lower : start ≤ n := by dsimp [n]; omega
    have next : n < start+(k+1) := by dsimp [n]; omega
    obtain ⟨row, known, rowEpoch⟩ := previous (fun j after before => noExit j after (by omega))
    obtain ⟨after, found, _⟩ := R9.issueModeEpochNeverBackwards r limits configured n issue row known (n+1) (by omega)
    have cfg := (r.configurationIsImmutable n).trans configured
    rcases Ownership.runPhaseMove r n issue cfg with stable | ⟨wrongOld, wrongTarget, fence, _, _⟩ | ⟨generation, exit⟩
    · exact ⟨after, found, (stable.1 row after known found).1.symm.trans rowEpoch⟩
    · obtain ⟨_, active⟩ := selectedFenceRequiresActive r n issue wrongTarget cfg fence
      have draining := (Outbox.keepsDrainingThrough r limits configured start issue epoch old target phase stamp n lower
        (fun j since earlier => noExit j since (by omega))).1
      rw [draining] at active
      cases active
    · exact (noExit n lower next (conclusionLabelImpliesExit exit)).elim

/-- Use the selected exact exit only after proving that it is the first
exit of this fence. In particular this cannot pick a later generation. -/
theorem firstExactDrainExit (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (start finishBy issue epoch : Nat)
    (old target : Mode) (phase : IssueDrainPhase (r.state start) issue old target)
    (stamp : ((r.state start).native.drain.ledger (timed (r.state start)) issue).epoch = epoch)
    (existsExit : ∃ n, start ≤ n ∧ n ≤ finishBy ∧ Outbox.DrainExitLabel (r.state n) (r.event n) issue) :
    ∃ m, start ≤ m ∧ m ≤ finishBy ∧ (∃ abort, CutoverConclusion r m issue epoch old target abort) ∧
      ∀ j, start ≤ j → j < m → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue := by
  obtain ⟨m, later, earlier, exit, first⟩ := earliestAtMost
    (fun j => Outbox.DrainExitLabel (r.state j) (r.event j) issue) start finishBy existsExit
  obtain ⟨draining, fence⟩ := Outbox.keepsDrainingThrough r limits configured start issue epoch old target phase stamp m later first
  have cfg := (r.configurationIsImmutable m).trans configured
  exact ⟨m, later, earlier, R9BSilent.actualDrainExitConcludes r boot m issue epoch old target limits
    cfg (drainExitOwned r m issue exit) exit draining fence, first⟩

/-- Once all coverage obligations of a surviving fence are recorded,
Dispatch fairness cannot leave it draining. The resulting witness is the
actual finish or abort of that exact generation. -/
theorem coveredSurvivingFenceConcludes (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (start issue epoch : Nat) (old target : Mode)
    (phase : IssueDrainPhase (r.state start) issue old target)
    (stamp : ((r.state start).native.drain.ledger (timed (r.state start)) issue).epoch = epoch)
    (initial : ∃ row, (world (r.state start)).dispatch.issues issue = some row ∧ row.modeEpoch = epoch)
    (coverage : (∀ m ≥ start, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) issue) →
      ∃ coveredFrom ≥ start, ∀ m ≥ coveredFrom,
        (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) issue (epoch+1) ∧
        (r.state m).native.dutyDrain.covered (timed (r.state m)) issue old (epoch-1)) :
    ∃ m ≥ start, (∃ abort, CutoverConclusion r m issue epoch old target abort) ∧
      ∀ j, start ≤ j → j < m → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue := by
  have actualExit : ∃ m ≥ start, Outbox.DrainExitLabel (r.state m) (r.event m) issue := by
    apply Classical.byContradiction
    intro noneExit
    have noExit (m : Nat) (later : start ≤ m) : ¬ Outbox.DrainExitLabel (r.state m) (r.event m) issue :=
      fun exit => noneExit ⟨m, later, exit⟩
    have stays := Outbox.keepsDrainingUntilConclusion r limits configured start issue epoch old target phase stamp noExit
    have rowAt (m : Nat) (later : start ≤ m) := drainingRowKeepsFenceBeforeExit r limits configured start m issue epoch
      old target later initial phase stamp (fun j since _ => noExit j since)
    obtain ⟨cut, after, kept⟩ := coverage noExit
    obtain ⟨m, later, _, exit⟩ := Outbox.coveredDrainGetsConclusion r boot service limits
      (fun j => (r.configurationIsImmutable j).trans configured) cut issue epoch old target
      (fun j since => stays j (Nat.le_trans after since))
      (fun j since => rowAt j (Nat.le_trans after since))
      (fun j since => (kept j since).1) (fun j since => (kept j since).2)
      (fun j since => by
        obtain ⟨row, known, _⟩ := rowAt j (Nat.le_trans after since)
        exact R9A.existingIssueKeepsMode r boot j issue row known)
    exact noExit m (Nat.le_trans after later) exit
  obtain ⟨finishBy, later, exit⟩ := actualExit
  obtain ⟨m, after, _, selected, first⟩ := firstExactDrainExit r boot limits configured start finishBy issue epoch old target
    phase stamp ⟨finishBy, later, Nat.le_refl _, exit⟩
  exact ⟨m, after, selected, first⟩

/-- Ordinary typed effects are already disposed before the installing CAS.
Only a held admission grant can use the distinct handover allowance. -/
theorem ordinaryEffectDisposedBeforeConclusion {r : Runner Original} (m issue epoch : Nat) (old target : Mode)
    (abort : Bool) (address : NativeDrain.Addr) (stamp : OpaqueModeDrain.Effect)
    (selected : CutoverConclusion r m issue epoch old target abort)
    (saved : ((r.state m).native.drain.rows issue).effects address = some stamp)
    (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen) :
    ∃ result, ((r.state m).native.drain.rows issue).dispositions address = some result := by
  obtain ⟨_, _, _, _, covered, _⟩ := selected
  rcases covered.2.1 address stamp saved with recorded | ⟨id, matching, _⟩
  · exact recorded
  · exact (ordinary _ (congrArg Prod.fst matching)).elim

#print axioms drainingRowKeepsFenceBeforeExit
#print axioms firstExactDrainExit
#print axioms coveredSurvivingFenceConcludes
#print axioms ordinaryEffectDisposedBeforeConclusion

end Engine.V7.Contracts.Proofs.R9ARecovery
