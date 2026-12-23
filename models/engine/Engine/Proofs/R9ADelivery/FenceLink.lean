import Engine.Proofs.R9ADelivery.FinalOrigin
import Engine.Proofs.R9ADelivery.LiveDelivery

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- The first covered conclusion after an A2 fence settles this exact
old duty. A real read, closure or replacement can discharge it instead.
No other duty's final row is used on either branch. -/
theorem exactDutySettlesAtFirstConclusion (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {target : OpaqueModeDrain.Mode} {abort : Bool}
    (afterFirst : n ≤ fence) (ordered : fence < settled)
    (atEntry : DutyOpen (r.state n) key duty) (currentAtEntry : (timed (r.state n)).current key)
    (admittedAtEntry : (fleet (r.state n)).hasAdmittedSlot key)
    (fenced : IssueFenceAt r key.issue old fence .a2 target)
    (conclusion : CutoverConclusion r settled key.issue (old + 1) .a2 target abort)
    (first : ∀ k, fence < k → k < settled → ∀ gen, ¬ Ownership.Concludes (r.state k) (r.event k) key.issue gen) :
    DeliveryOutcome r (project r input) n key duty ∨ DutyModeDispositionAt r n key duty old fence := by
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  have stays := R9A.noReplacementKeepsCurrent r n key currentAtEntry
    (fun k later bad => delivered (Or.inr ⟨k, later, Or.inr (Or.inl bad)⟩))
  have scope (k : Nat) (later : n ≤ k) : DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key := by
    constructor
    · exact Classical.byContradiction (fun closed => delivered (Or.inr ⟨k, later, Or.inr (Or.inr closed)⟩))
    · exact fun replaced => delivered (Or.inr ⟨k, later, Or.inr (Or.inl replaced)⟩)
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨phase, stamp⟩ := fenceStartsAndAdvances r (cfg fence) fenced
  have window (k : Nat) (later : fence < k) (before : k ≤ settled) :=
    drainStaysUntilExactConclusion r configured (fence + 1) k key.issue (old + 1) (by omega) phase stamp
      (fun j lo hi => first j (by omega) (by omega))
  have exactFence : DutyFenceAt r key.issue old fence := ⟨fenced.1, fenced.2.1, target, fenced.2.2⟩
  obtain ⟨snapshot, sameKey, oldClock, captured⟩ := nativeFenceSnapshotsExactDuty r (cfg fence) exactFence
    (stays fence afterFirst) (scope fence afterFirst).1
  have oldRows (k : Nat) (later : fence < k) (before : k ≤ settled) :
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot :=
    (typedSnapshotStaysInBoundedDrain r configured (fence + 1) k key.issue old .a2 target duty.native
      (by omega) (fun j lo hi => (window j (by omega) (by omega)).1)).trans captured
  have noFinal := stillOpenFrozenDutyHasNoEarlyFinal r boot configured fenced ordered
    (fun k lo hi => (window k lo hi).1) oldRows sameKey (fun k lo _ => scope k (by omega))
  have noSuccessor := freshFenceHasNoEarlySuccessor r boot configured fenced ordered
    (fun k lo hi => (window k lo hi).1) duty.native
  have clock := (dutyClockPersists r boot n fence key duty atEntry afterFirst).symm.trans oldClock
  obtain ⟨res, held, exactKey, _⟩ := slotThroughCurrentRun r boot n key stays admittedAtEntry (settled + 1) (by omega)
  obtain ⟨_, installedCert⟩ := Ownership.certifiedConclusionAt r settled key.issue
    (if abort then old + 1 + 1 else old + 1) (cfg settled) (cutoverHasConclusionLabel r conclusion)
  obtain ⟨row, recorded, installedEpoch, _⟩ := installedCert.reflection
  obtain ⟨actual, current, sameRun, _⟩ := stays (settled + 1) (by omega)
  have sameRow := Option.some.inj (current.symm.trans recorded)
  subst actual
  have newRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res :=
    ⟨⟨row, recorded, sameRun.symm, installedEpoch⟩, held, exactKey⟩
  exact Or.inr (coveredOpenDutyInstallsCarry r boot configured exactFence ordered (by omega)
    (fun k lo hi => ⟨R9BSilent.bootedTypedCutIsFrozen r boot k key.issue old, oldRows k lo hi⟩)
    sameKey clock conclusion newRun noFinal noSuccessor (scope settled (by omega)).1 (scope settled (by omega)).2)

#print axioms exactDutySettlesAtFirstConclusion

end Engine.V7.Contracts.Proofs.R9ADelivery
