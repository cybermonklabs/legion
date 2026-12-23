import Engine.Proofs.R9.GrantHandoverFrames
import Engine.Proofs.R9.NativeRowProvenance

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem finishConcrete {a b : NativeDrain.State} {s t : TimedFleet.State} {p issue epoch target}
    (step : NativeDrain.Step a s p (.finishSwitch issue epoch target) b t) :
    (a.ledger s issue).epoch = epoch ∧ a.coveredAtSwitch s issue epoch ∧
    (b.ledger t issue).phase = .active target ∧ (b.ledger t issue).epoch = epoch ∧
    t.fleet.occupied = s.fleet.occupied ∧ t.fleet.grants = s.fleet.grants ∧ t.fleet.grantReplies = s.fleet.grantReplies ∧
    b.rows = (a.handoverGrants s issue target epoch).rows := by
  cases step
  exact ⟨by assumption, by assumption, by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put],
    by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put], rfl, rfl, rfl, rfl⟩

private theorem abortConcrete {a b : NativeDrain.State} {s t : TimedFleet.State} {p issue epoch old target}
    (step : NativeDrain.Step a s p (.abortSwitch issue epoch) b t)
    (phase : (a.ledger s issue).phase = .draining old target) :
    (a.ledger s issue).epoch = epoch ∧ a.coveredAtSwitch s issue (epoch + 1) ∧
    (b.ledger t issue).phase = .active old ∧ (b.ledger t issue).epoch = epoch + 1 ∧
    t.fleet.occupied = s.fleet.occupied ∧ t.fleet.grants = s.fleet.grants ∧ t.fleet.grantReplies = s.fleet.grantReplies ∧
    b.rows = (a.handoverGrants s issue old (epoch + 1)).rows := by
  cases step
  expose_names
  obtain ⟨sameOld, _⟩ := OpaqueModeDrain.Phase.draining.inj (phase.symm.trans draining)
  subst old
  exact ⟨current, covered, by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put],
    by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put], rfl, rfl, rfl, rfl⟩

theorem grantAtConclusion (r : Runner Original) (boot : Boots r) (m issue generation : Nat)
    (target : Mode)
    (covered : (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) issue generation)
    (rows : (r.state (m + 1)).native.drain.rows =
      ((r.state m).native.drain.handoverGrants (timed (r.state m)) issue target generation).rows) :
    ∀ id, NativeDrain.HeldPendingGrant (timed (r.state m)) issue id →
      let addr : NativeDrain.Addr := (.admissionGrant generation, id)
      ((r.state (m + 1)).native.drain.rows issue).effects addr = some ⟨id, .admissionGrant generation, target, generation⟩ ∧
      ((r.state (m + 1)).native.drain.rows issue).receipts addr = none ∧
      ((r.state (m + 1)).native.drain.rows issue).dispositions addr = none ∧
      ((r.state (m + 1)).native.drain.rows issue).dispositions
        ((r.state m).native.drain.oldGrantAddr (timed (r.state m)) issue id) = some (.grantHandedOver generation) := by
  intro id held
  have eligible := covered.1 id held
  obtain ⟨noReceipt, noDisposition⟩ := nativeRowsHaveProvenance r boot m issue (.admissionGrant generation, id)
    eligible.2.2.2.2
  rw [rows]
  exact handoverStartsUnanswered target eligible noReceipt noDisposition

/-- Read the actual typed compare-and-set and old-to-new grant writes of the
selected native finish or abort. The scheduler provides the label only. -/
theorem nativeSelectedCutoverRecords (r : Runner Original) (boot : Boots r) (m issue epoch : Nat)
    (old target : Mode) (abort : Bool) (owner : r.owner m = .dispatch)
    (selected : r.event m = .drain (if abort then .abortSwitch issue epoch else .finishSwitch issue epoch target))
    (phase : ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target) :
    CutoverConclusion r m issue epoch old target abort := by
  have actual := r.nativeStepAt m _ selected (by intro a impossible; cases impossible)
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rw [owner, pinned] at actual
  have real := actual.drainEffect
  cases abort
  · obtain ⟨epochEq, covered, active, nextEpoch, held, asks, replies, rows⟩ := finishConcrete real
    exact ⟨owner, Or.inl selected, phase, epochEq, covered, active, nextEpoch, held, asks, replies,
      grantAtConclusion r boot m issue epoch target covered rows⟩
  · obtain ⟨epochEq, covered, active, nextEpoch, held, asks, replies, rows⟩ := abortConcrete real phase
    exact ⟨owner, Or.inl selected, phase, epochEq, covered, active, nextEpoch, held, asks, replies,
      grantAtConclusion r boot m issue (epoch + 1) old covered rows⟩

#print axioms grantAtConclusion
#print axioms nativeSelectedCutoverRecords

end Engine.V7.Contracts.Proofs.R9
