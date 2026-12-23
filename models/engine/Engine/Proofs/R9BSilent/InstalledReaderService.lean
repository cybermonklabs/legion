import Engine.Proofs.R9BSilent.SilentProgress
import Engine.Proofs.R9BSilent.ActiveNudgeFrame
import Engine.Proofs.R9BSilent.InheritedNudgeOrigin
import Engine.Proofs.R9BSilent.WorkerNudgeLineage
import Engine.Proofs.R9.NativeStampFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- The same live stamped reader cannot silently move to another mode era.
At all its later samples the unchanged start stamp still names that era. -/
private theorem readerSamplesShareEpoch (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (attempt : SessionId) (after : n ≤ m)
    (initial : NativeSilentArchitect (r.state n) key attempt)
    (later : NativeSilentArchitect (r.state m) key attempt) :
    ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).epoch =
      ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch := by
  have kept := R9.queuedEffectPersists r n key.issue (.start, attempt) _ initial.2.2 m after
  exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj (later.2.2.symm.trans kept))

/-- For a stable reader it suffices to recover the inherited entry at a
single sample. Subsequent quiet-sample service keeps that same cancellation
and installed era; there is no separate recurrence assumption. -/
theorem stableReaderOffersInstalledNudge (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ m, (r.state m).native.limits = some limits) (n id : Nat) (owed : OwedRecord) (reader : SessionId)
    (stays : ∀ m ≥ n, (world (r.state m)).dispatch.obligations id = some owed ∧
      (world (r.state m)).dispatch.decided id = none ∧ (timed (r.state m)).current owed.key ∧
      NativeSilentArchitect (r.state m) owed.key reader)
    (installation : ∀ m ≥ n, ∀ attempt record stamp,
      (r.state m).native.drain.workerCancellations attempt = some record → record.successor = some id →
      record.source.nudge = some stamp → (world (r.state m)).daemon.nudged id = none →
      let era := ((r.state m).native.drain.ledger (timed (r.state m)) owed.key.issue).epoch
      (r.state m).native.dutyDrain.workerNudges (owed.key.issue, id) =
        some ⟨attempt, record.source, record.fence, some era⟩ ∧ record.fence ≤ era) :
    InheritedNudgeOffers r n id := by
  intro empty k lower pending
  obtain ⟨attempt, record, stamp, cancelled, successor, oldNudge, emptyAt⟩ := pending
  let epoch := ((r.state k).native.drain.ledger (timed (r.state k)) owed.key.issue).epoch
  obtain ⟨installed, earlier⟩ := installation k lower attempt record stamp cancelled successor oldNudge emptyAt
  obtain ⟨_, _, _, clock⟩ := workerCancellationKeepsSourceSample r boot k attempt record cancelled
  have sameDuty := Option.some.inj ((clock id successor).symm.trans (stays k lower).1)
  have keyEq : record.source.clock.key = owed.key := congrArg OwedRecord.key sameDuty
  refine ⟨attempt, fun j after => ?_⟩
  obtain ⟨m, quietAt, quiet⟩ := R9.nextQuietSample r limits j config
  have kToM := Nat.le_trans after quietAt
  have fromStart := Nat.le_trans lower kToM
  obtain ⟨stored, undecided, current, authorized⟩ := stays m fromStart
  have ledger := readerSamplesShareEpoch r k m owed.key reader kToM (stays k lower).2.2.2 authorized
  have keeps := activeWindowKeepsInheritedNudge r limits config k m owed.key.issue id .a2 kToM (by
    intro j after _
    obtain ⟨_, _, _, authorized⟩ := stays j (Nat.le_trans lower after)
    obtain ⟨_, _, _, _, native, _⟩ := authorized.2.1
    exact native)
  have retained := recordedWorkerCancellationPersists r k attempt record cancelled m kToM
  obtain ⟨row, known, _, stepless, native, era⟩ := authorized.2.1
  have mode : NativeDrain.issueMode row = .a2 := by simp [NativeDrain.issueMode, stepless]
  have rowEpoch : row.modeEpoch = epoch := era.symm.trans ledger
  have cfg : (r.state m).native.limits.isSome = true := by rw [config]; rfl
  have exactEntry : (r.state m).native.dutyDrain.workerNudges (owed.key.issue, id) =
      some ⟨attempt, record.source, record.fence, some row.modeEpoch⟩ := by
    rw [rowEpoch]
    exact keeps.trans installed
  have ready := installedInheritedWorkerNudgeOffers (r.state m) owed.key.issue attempt id stamp record
    retained successor oldNudge (congrArg EscalationKey.issue keyEq) (sameDuty.symm ▸ stored)
    undecided (keyEq.symm ▸ current) (empty m fromStart) cfg row known (mode.symm ▸ native) era exactEntry
    (rowEpoch.symm ▸ earlier) quiet
  have base : r.policy m = Original := by simp [Runner.policy]
  exact ⟨m, quietAt, stamp, ready.1, base.symm ▸ ready.2⟩

#print axioms stableReaderOffersInstalledNudge

end Engine.V7.Contracts.Proofs.R9BSilent
