import Engine.Proofs.R9BSilent.TerminalCutoverFrame
import Engine.Proofs.R9BSilent.TerminalGrantFrame
import Engine.Proofs.R9BSilent.AdmittedConclusion

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- After a terminal edge, an outstanding ordinary address has an actual
same-epoch writer: either the subsequent CAS requires an already-disposed
row or the address-selective service writes it in the permanent drain. -/
theorem terminalDrainGetsOrdinaryWriter (r : Runner Original) (boot : Boots r) (service : Temporal r)
    (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (fence terminal epoch : Nat) (key : EscalationKey) (old target : Mode)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) key.issue target)
    (beforeTerminal : fence+1 ≤ terminal)
    (beginPhase : IssueDrainPhase (r.state (fence+1)) key.issue old target)
    (beginEpoch : ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) key.issue).epoch = epoch)
    (early : ∀ k, fence+1 ≤ k → k ≤ terminal → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) key.issue)
    (admitted : (fleet (r.state terminal)).hasAdmittedSlot key)
    (startQueued : ((r.state (fence+1)).native.drain.rows key.issue).effects addr = some effect)
    (queued : ((r.state terminal).native.drain.rows key.issue).effects addr = some effect)
    (empty : ((r.state (terminal+1)).native.drain.rows key.issue).dispositions addr = none)
    (stale : effect.epoch < epoch)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (sentSettles : addr.1 = .start →
      (∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue) →
      ∃ ready ≥ fence+1, ∀ m ≥ ready, ∀ stamp, ((r.state m).native.drain.rows key.issue).receipts addr = some stamp →
        (r.state m).native.drain.mayCompleteStart (timed (r.state m)) key.issue effect stamp)
    (executionSettles : addr.1 = .executionGrant →
      (∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue) →
      ∃ ready ≥ terminal, ∀ m ≥ ready, NativeDrain.NoLiveStart (timed (r.state m)) key.issue addr) :
    ∃ k > terminal, ∃ outcome,
      let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
      ledger.epoch = epoch ∧ ledger.effects addr = some effect ∧ ledger.dispositions addr = none ∧
      (NativeDispositionSelects key.issue epoch addr effect (r.state k) (r.event k) ∨
        (addr = (.start, effect.id) ∧ r.event k = .drain (.cancelStart key.issue effect.id))) ∧
      ((r.state (k+1)).native.drain.rows key.issue).dispositions addr = some outcome ∧
      (outcome = .completed → ∃ stamp, ((r.state terminal).native.drain.rows key.issue).receipts addr = some stamp) := by
  classical
  let Exit (m : Nat) := Outbox.DrainExitLabel (r.state m) (r.event m) key.issue
  have phaseThrough (m : Nat) (later : fence+1 ≤ m) (noExit : ∀ k, fence+1 ≤ k → k < m → ¬ Exit k) :=
    Outbox.keepsDrainingThrough r limits (config 0) (fence+1) key.issue epoch old target beginPhase beginEpoch m later noExit
  have queueAt (m : Nat) (later : fence+1 ≤ m) := R9.queuedEffectPersists r (fence+1) key.issue addr effect startQueued m later
  by_cases selected : ∃ bound ≥ terminal, Exit bound
  · obtain ⟨bound, later, exit⟩ := selected
    obtain ⟨k, afterEnd, _, label, first⟩ := firstWitness Exit terminal bound ⟨bound, later, Nat.le_refl _, exit⟩
    have beforeCAS : ∀ j, fence+1 ≤ j → j < k → ¬ Exit j := by
      intro j since earlier
      by_cases after : terminal ≤ j
      · exact first j after earlier
      · exact early j since (by omega)
    have stays (m : Nat) (after : fence+1 ≤ m) (before : m ≤ k) := phaseThrough m after
      (fun j lo hi => beforeCAS j lo (Nat.lt_of_lt_of_le hi before))
    have atCAS := stays k (Nat.le_trans beforeTerminal afterEnd) (Nat.le_refl _)
    obtain ⟨abort, exactCAS⟩ := actualDrainExitConcludes r boot k key.issue epoch old target limits (config k)
      (drainExitFromDispatch r k key.issue label) label atCAS.1 atCAS.2
    have noHeld (id : Nat) := admittedTerminalDrainCannotGainHeldGrant r boot limits (config 0) terminal k key admitted afterEnd
      (fun j lo hi => ⟨old, target, (stays j (Nat.le_trans beforeTerminal lo) hi).1⟩) id
    rcases exactCAS.2.2.2.2.1.2.1 addr effect (queueAt k (Nat.le_trans beforeTerminal afterEnd)) with ⟨outcome, written⟩ | ⟨id, _, pending⟩
    · have after : terminal+1 < k := by
        by_cases later : terminal+1 < k
        · exact later
        have exactIndex : k = terminal+1 := by
          have different : k ≠ terminal := fun eq => (early terminal beforeTerminal (Nat.le_refl _)) (eq ▸ label)
          omega
        rw [exactIndex, empty] at written
        cases written
      exact terminalDrainSettlementNamesFirstWriter r limits config terminal k key.issue epoch old target addr effect queued empty
        (fun j lower upper => (stays j (Nat.le_trans beforeTerminal lower) (Nat.le_of_lt upper)).1)
        (fun j lower upper => (stays j (Nat.le_trans beforeTerminal lower) (Nat.le_of_lt upper)).2)
        first after (by rw [written]; intro bad; cases bad)
    · exact (noHeld id pending.1).elim
  · have noExit : ∀ k ≥ fence+1, ¬ Exit k := by
      intro k after
      by_cases late : terminal ≤ k
      · exact fun label => selected ⟨k, late, label⟩
      · exact early k after (by omega)
    have stays (m : Nat) (after : fence+1 ≤ m) := phaseThrough m after (fun j lo _ => noExit j lo)
    have noHeld (m : Nat) (after : terminal ≤ m) (id : Nat) :=
      admittedTerminalDrainCannotGainHeldGrant r boot limits (config 0) terminal m key admitted after
        (fun j lower _ => ⟨old, target, (stays j (Nat.le_trans beforeTerminal lower)).1⟩) id
    have addrShape := (Outbox.nativeQueueEpochBound r boot limits (config 0) terminal key.issue addr effect queued).1.address
    have eventual : ∃ ready ≥ fence+1, ∀ m ≥ ready, ∃ d,
        ((r.state m).native.drain.rows key.issue).dispositions addr = some d := by
      by_cases isStart : addr.1 = .start
      · have exactAddr : addr = (.start, addr.2) := Prod.ext isStart rfl
        rw [exactAddr]
        exact workingDrainSettlesStart r boot service.2.1 service.1 limits config fence key.issue epoch addr.2 old target effect
          fenced stays mode (fun m later => exactAddr ▸ queueAt m later) (addrShape.trans exactAddr) stale
          (exactAddr ▸ sentSettles isStart noExit)
      · have clean : ∃ ready ≥ terminal, ∀ m ≥ ready, NativeDrain.NoLiveStart (timed (r.state m)) key.issue addr := by
          by_cases execution : addr.1 = .executionGrant
          · exact executionSettles execution noExit
          · exact ⟨terminal, Nat.le_refl _, fun _ _ bad => (bad.elim isStart execution).elim⟩
        obtain ⟨ready, late, noStart⟩ := clean
        obtain ⟨k, later, disposed⟩ := Outbox.ordinaryDrainEventuallyDisposes r boot service.2.1 limits config ready
          key.issue epoch old target addr effect stale (fun m after => stays m (by omega)) (queueAt ready (by omega))
          (fun _ _ _ _ startKind => (isStart ((congrArg Prod.fst addrShape).symm.trans startKind)).elim)
          noStart (fun m after _ _ => noHeld m (Nat.le_trans late after) addr.2) (fun m after => mode m (by omega))
        exact ⟨k, by omega, disposed⟩
    obtain ⟨whenReady, _, writes⟩ := eventual
    let bound := max whenReady (terminal+2)
    have boundReady : whenReady ≤ bound := Nat.le_max_left ..
    have strict : terminal+1 < bound := Nat.lt_of_lt_of_le (Nat.lt_succ_self _) (Nat.le_max_right ..)
    obtain ⟨outcome, written⟩ := writes bound boundReady
    exact terminalDrainSettlementNamesFirstWriter r limits config terminal bound key.issue epoch old target addr effect queued empty
      (fun j lower _ => (stays j (Nat.le_trans beforeTerminal lower)).1)
      (fun j lower _ => (stays j (Nat.le_trans beforeTerminal lower)).2)
      (fun j lower _ => noExit j (Nat.le_trans beforeTerminal lower)) strict (by rw [written]; intro bad; cases bad)

#print axioms terminalDrainGetsOrdinaryWriter

end Engine.V7.Contracts.Proofs.R9BSilent
