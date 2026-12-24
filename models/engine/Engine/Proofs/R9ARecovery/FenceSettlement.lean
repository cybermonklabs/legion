import Engine.Proofs.R9ARecovery.ConclusionBridge
import Engine.Proofs.R9ARecovery.DrainProgress

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Coverage for the finite cut of an actual fence on a surviving admitted
run. This is the common link to the mode-specific coverage proofs, not an
extra premise of RecoveryRecords. -/
def AdmittedFenceCoverage (r : Runner Original) : Prop :=
  ∀ fence epoch (key : EscalationKey) old target,
    ActiveStampWindow (r.state fence) key.issue epoch old →
    StartsExactFence r fence key.issue epoch old target →
    (∀ n ≥ fence, (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key) →
    (∀ n ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state n) (r.event n) key.issue) →
    ∃ coveredFrom ≥ fence+1, ∀ n ≥ coveredFrom,
      (r.state n).native.drain.coveredAtSwitch (timed (r.state n)) key.issue (epoch+2) ∧
      (r.state n).native.dutyDrain.covered (timed (r.state n)) key.issue old epoch

theorem coveredAdmittedFenceReachesExactConclusion (r : Runner Original) (boot : Boots r)
    (service : DispatchService r) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (covers : AdmittedFenceCoverage r) (fence epoch : Nat) (key : EscalationKey) (old target : OpaqueModeDrain.Mode)
    (initial : ActiveStampWindow (r.state fence) key.issue epoch old)
    (fenced : StartsExactFence r fence key.issue epoch old target)
    (survives : ∀ n ≥ fence, (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key) :
    ∃ install ≥ fence+1, (∃ abort, CutoverConclusion r install key.issue (epoch+1) old target abort) ∧
      ∀ m, fence+1 ≤ m → m < install → ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue := by
  have ⟨phase, stamp, row⟩ := fenced.2
  apply coveredSurvivingFenceConcludes r boot service limits configured (fence+1) key.issue (epoch+1)
    old target phase stamp row
  intro noExit
  simpa only [Nat.add_sub_cancel] using covers fence epoch key old target initial fenced survives noExit

#print axioms coveredAdmittedFenceReachesExactConclusion

/-- The ordinary result required by the installing CAS was written by a
real handler in this very fence. Its source is still the authoring stamp,
and a transfer is credited only at the actual install edge. -/
theorem firstFenceConclusionSettlesExactAddress (r : Runner Original) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (origin fence install : Nat) (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (target : OpaqueModeDrain.Mode) (abort : Bool)
    (later : origin ≤ fence) (afterFence : fence+1 ≤ install)
    (initial : ((r.state origin).native.drain.rows key.issue).effects (NativeDrain.address stamp) = some stamp)
    (fresh : ((r.state origin).native.drain.rows key.issue).dispositions (NativeDrain.address stamp) = none)
    (notGrant : ∀ gen, stamp.kind ≠ .admissionGrant gen)
    (noDaemonCancel : ∀ m ≥ origin, stamp.kind = .start → r.event m ≠ .drain (.cancelStart key.issue stamp.id))
    (active : ∀ m, origin ≤ m → m ≤ fence → ActiveStampWindow (r.state m) key.issue stamp.epoch stamp.mode)
    (fenced : StartsExactFence r fence key.issue stamp.epoch stamp.mode target)
    (concluded : CutoverConclusion r install key.issue (stamp.epoch+1) stamp.mode target abort)
    (first : ∀ m, fence+1 ≤ m → m < install → ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue)
    (survival : ∀ m ≥ origin, (timed (r.state m)).current key) :
    ∃ write result, origin ≤ write ∧ write < install ∧ NativeRecoveryDrainAt r write key stamp result ∧
      NativeRecoverySettledBy r write (install+1) key stamp result := by
  let address := NativeDrain.address stamp
  have stored := R9.queuedEffectPersists r origin key.issue address stamp initial install (by omega)
  obtain ⟨_, recorded⟩ := ordinaryEffectDisposedBeforeConclusion install key.issue (stamp.epoch+1) stamp.mode
    target abort address stamp concluded stored notGrant
  obtain ⟨write, before, absent, changed, event⟩ :=
    ordinaryDispositionHasFirstEdge r boot install key.issue address notGrant (by rw [recorded]; intro impossible; cases impossible)
  have afterOrigin : origin ≤ write := Classical.byContradiction fun tooEarly => by
    cases known : ((r.state (write+1)).native.drain.rows key.issue).dispositions address with
    | none => exact changed known
    | some result =>
      have persisted := Outbox.nativeDispositionPersists r (write+1) key.issue address result known origin (by omega)
      rw [fresh] at persisted
      cases persisted
  have selected := ordinaryHandlerWithoutDaemonCancellation (noDaemonCancel write afterOrigin) event
  have inside : fence+1 ≤ write := Classical.byContradiction fun tooEarly => by
    have beforeFence := (active write afterOrigin (by omega)).1
    obtain ⟨old, target, phase⟩ := ordinarySelectorIsDraining r write key.issue address selected
    rw [phase] at beforeFence
    cases beforeFence
  have noExit (m : Nat) (after : fence+1 ≤ m) (earlier : m < write) : ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue :=
    first m after (by omega)
  obtain ⟨_, phase, epoch, rows⟩ := fenced
  obtain ⟨stillDraining, stillEpoch⟩ := Outbox.keepsDrainingThrough r limits configured (fence+1) key.issue
    (stamp.epoch+1) stamp.mode target phase epoch write inside noExit
  obtain ⟨row, found, rowEpoch⟩ := drainingRowKeepsFenceBeforeExit r limits configured (fence+1) write key.issue
    (stamp.epoch+1) stamp.mode target inside rows phase epoch noExit
  obtain ⟨current, actual, scope, _⟩ := survival write afterOrigin
  have same := Option.some.inj (actual.symm.trans found)
  subst current
  have source := R9.queuedEffectPersists r origin key.issue address stamp initial write afterOrigin
  obtain ⟨result, witness⟩ := nativeDispositionSelectionWrites r boot write (stamp.epoch+1) key stamp row
    ⟨⟨stamp.mode, target, stillDraining⟩, stillEpoch, source, absent, selected⟩
    found scope.symm rowEpoch (Nat.lt_succ_self _)
  refine ⟨write, result, afterOrigin, before, witness, ?_⟩
  cases result with
  | transferred deadline =>
    have cfg := (r.configurationIsImmutable write).trans configured
    obtain ⟨now, known, same, _⟩ := survival install (by omega)
    have exactConclusion : CutoverConclusion r install key.issue
        ((r.state write).native.drain.ledger (timed (r.state write)) key.issue).epoch stamp.mode target abort := by
      rw [stillEpoch]
      exact concluded
    exact ⟨install, Nat.lt_succ_self _, transferSettlesAtExactConclusion r write install key stamp deadline
      stamp.mode target abort cfg witness before exactConclusion ⟨now, known, same.symm⟩⟩
  | completed | cancelled | grantHandedOver => exact Nat.lt_succ_of_lt before

#print axioms firstFenceConclusionSettlesExactAddress

theorem firstFenceConclusionSettlesOriginalEffect (r : Runner Original) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (origin fence install : Nat) (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (target : OpaqueModeDrain.Mode) (abort : Bool)
    (later : origin ≤ fence) (afterFence : fence+1 ≤ install)
    (initial : ((r.state origin).native.drain.rows key.issue).effects (NativeDrain.address stamp) = some stamp)
    (fresh : ((r.state origin).native.drain.rows key.issue).dispositions (NativeDrain.address stamp) = none)
    (notGrant : ∀ gen, stamp.kind ≠ .admissionGrant gen) (notStart : stamp.kind ≠ .start)
    (active : ∀ m, origin ≤ m → m ≤ fence → ActiveStampWindow (r.state m) key.issue stamp.epoch stamp.mode)
    (fenced : StartsExactFence r fence key.issue stamp.epoch stamp.mode target)
    (concluded : CutoverConclusion r install key.issue (stamp.epoch+1) stamp.mode target abort)
    (first : ∀ m, fence+1 ≤ m → m < install → ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue)
    (survival : ∀ m ≥ origin, (timed (r.state m)).current key) :
    ∃ write result, origin ≤ write ∧ write < install ∧ NativeRecoveryDrainAt r write key stamp result ∧
      NativeRecoverySettledBy r write (install+1) key stamp result :=
  firstFenceConclusionSettlesExactAddress r boot limits configured origin fence install key stamp target abort later afterFence
    initial fresh notGrant (fun _ _ isStart => (notStart isStart).elim) active fenced concluded first survival

#print axioms firstFenceConclusionSettlesOriginalEffect

end Engine.V7.Contracts.Proofs.R9ARecovery
