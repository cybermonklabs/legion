import Engine.Proofs.R9ADelivery.InstalledCutover
import Engine.Proofs.R9ADelivery.LegacyOwnership

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- At the immediate poststate of the last A2→A1 finish, a source born
inside that drain has a legacy birth certificate even without a typed carry. -/
theorem sourceBornInsideFirstDrainHasLegacyEntry (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence birth install old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (laterBirth : fence < birth) (beforeInstall : birth < install)
    (fenced : IssueFenceAt r key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) key old res)
    (writer : r.owner birth = .dispatch) (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (window : ∀ k, fence < k → k ≤ install →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1)
    (finish : CutoverConclusion r install key.issue (old + 1) .a2 .a1 false)
    (installed : CutoverRunAt (r.state (install + 1)) key (old + 1) res)
    (current : (timed (r.state (install + 1))).current key)
    (opened : DutyOpen (r.state (install + 1)) key duty) :
    LegacyDeciderOwns r (install + 1) key ∧ LegacyDutySource r (install + 1) key duty := by
  have cfg := (r.configurationIsImmutable install).trans configured
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ install) := (window k lo hi).2
  have epoch (k : Nat) (lo : fence < k) (hi : k ≤ install) :
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 := by
    obtain ⟨row, found, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue .a2 .a1 (phase k lo hi)
    obtain ⟨recorded, stored, _, stamp⟩ := (window k lo hi).1.1
    have same := Option.some.inj (stored.symm.trans found)
    subst recorded
    exact aligned.symm.trans stamp
  have blank := lateBirthInEitherDrainHasNoOldTypedRows r boot configured (last := install) fenced laterBirth
    duty missing phase epoch
  have saved := sourceDebtStaysInsideDrain r boot configured (duty := duty) born sameKey
    (show birth + 1 ≤ install by omega) (fun k lo hi => phase k (by omega) (by omega))
  have owner := cutoverInstallsLegacyImmediately r cfg finish rfl installed
  obtain ⟨_, noLegacy, _, _, noSuccessor⟩ := blank install (by omega) (Nat.le_refl _)
  refine ⟨owner, legacyLateSourceOfExactHistory r boot cfg laterBirth beforeInstall (Nat.lt_succ_self _) fenced
    before writer sameKey missing born ?_ saved finish rfl installed noSuccessor noLegacy ?_ opened owner⟩
  · intro k lo hi
    obtain ⟨snapshot, _, proposal, disposition, _⟩ := blank k lo hi
    exact ⟨(window k lo hi).1, phase k lo hi, epoch k lo hi, snapshot, proposal, disposition⟩
  · intro k lo hi
    have same : k = install + 1 := by omega
    subst k
    exact ⟨installed.2.1, current, fun active => by cases finish.2.2.2.2.2.1.symm.trans active⟩

#print axioms sourceBornInsideFirstDrainHasLegacyEntry

end Engine.V7.Contracts.Proofs.R9ADelivery
