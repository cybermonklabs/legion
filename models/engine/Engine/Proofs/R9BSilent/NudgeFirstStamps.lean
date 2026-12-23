import Engine.Proofs.R9BSilent.FirstNudgeInstall
import Engine.Proofs.R9BSilent.DrainFenceOrigin
import Engine.Proofs.R9BSilent.NudgeInstallHistory
import Engine.Proofs.R9BSilent.NudgeEntryDebt
import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9.WorkerNudgeFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem cancellationFreshIdentifier {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue worker source owed}
    (move : NativeDrain.Step d f p (.cancelWorkerReservation issue worker source (some owed)) d' g) :
    (NativeDrain.world f).dispatch.obligations owed = none := by
  cases move
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, fresh, _, _⟩ :=
    ‹d.workerCancellationEnabled f issue worker source (some owed)›
  exact fresh

theorem exactFenceWritesSidecar (r : Runner Original) (fence issue stamp : Nat) (old target : Mode)
    (limits : Limits) (config : (r.state fence).native.limits = some limits)
    (fenced : IssueFenceAt r issue stamp fence old target) :
    (r.state (fence+1)).native.dutyDrain = (r.state fence).native.dutyDrain.fence (timed (r.state fence)) issue old stamp := by
  have pinned : r.policy fence = Original := by simp [Runner.policy]
  obtain ⟨phase, epoch, action⟩ := fenced
  rcases action with plain | ⟨attached, mirrored⟩
  · have step := r.nativeStepAt fence _ plain (by intro _ impossible; cases impossible)
    rw [pinned] at step
    rw [nativeDutyWrite (issue := issue) rfl step]
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, phase, epoch, config, Original]
  · have step := r.nativeStepAt fence _ mirrored (by intro _ impossible; cases impossible)
    rw [pinned] at step
    have agrees := step.attachedControlAgreesAtPhaseEdge config attached rfl
    have viewPhase := agrees.1.symm.trans phase
    have viewEpoch := agrees.2.1.symm.trans epoch
    rw [attachedDutyWrite attached step]
    simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, viewPhase, viewEpoch, config, Original]

#print axioms exactFenceWritesSidecar

private theorem freshFenceHasUnusedWorkerAddress (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (fence issue stamp owed : Nat) (old target : Mode)
    (fenced : IssueFenceAt r issue stamp fence old target)
    (fresh : (world (r.state fence)).dispatch.obligations owed = none) :
    (r.state (fence+1)).native.dutyDrain.snapshots (issue, stamp, .work owed) = none ∧
    (r.state (fence+1)).native.dutyDrain.legacyWorkerCuts (issue, stamp, .work owed) = none := by
  obtain ⟨row, seen, rowEpoch⟩ := R9ADelivery.fenceReadsAlignedRow r (config fence) fenced
  have blank := Outbox.typedRowsBeforeOldEpoch r boot limits config fence issue stamp (by
    intro other found
    have same := Option.some.inj (found.symm.trans seen)
    subst other
    omega)
  have noLegacy : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, stamp, .work owed) = none := by
    cases entry : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, stamp, .work owed) with
    | none => rfl
    | some worker =>
      obtain ⟨other, found, earlier⟩ := legacyCutHasOlderModeEpoch r boot limits (config 0) fence issue stamp (.work owed) worker entry
      have same := Option.some.inj (found.symm.trans seen)
      subst other
      omega
  have noEntry : (r.state fence).native.dutyDrain.workerNudges (issue, owed) = none := by
    cases entry : (r.state fence).native.dutyDrain.workerNudges (issue, owed) with
    | none => rfl
    | some stamp =>
      have durable := inheritedNudgeEntryHasExactOwedClock r boot fence issue owed stamp entry
      rw [fresh] at durable
      cases durable
  have notEligible : NativeDutyDrain.eligible (timed (r.state fence)) issue (.work owed) = none := by
    unfold NativeDutyDrain.eligible
    change (((world (r.state fence)).dispatch.obligations owed).map _).filter _ = none
    rw [fresh]
    rfl
  rw [exactFenceWritesSidecar r fence issue stamp old target limits (config fence) fenced]
  cases old with
  | a1 => simp [NativeDutyDrain.State.fence, noLegacy, noEntry, (blank (.work owed)).1]
  | a2 => simp [NativeDutyDrain.State.fence, notEligible, noLegacy, (blank (.work owed)).1]

/-- The first CAS after a cancellation seed necessarily stamps the exact
inherited entry, provided the queried debt is still unhandled and unnudged
at the later active sample. Freshness makes both old-cut tables empty. -/
theorem firstInheritedNudgeInstallationIsExact (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (n attempt owed stamp : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record)
    (successor : record.successor = some owed) (nudged : record.source.nudge = some stamp)
    (pending : (world (r.state n)).dispatch.decided owed = none)
    (unwritten : (world (r.state n)).daemon.nudged owed = none)
    (active : ∃ installed,
      ((r.state n).native.drain.ledger (timed (r.state n)) record.source.clock.key.issue).phase = .active installed) :
    let issue := record.source.clock.key.issue
    ∃ seed install old target abort, seed < install ∧ install < n ∧
      r.event seed = .drain (.cancelWorkerReservation issue attempt record.source (some owed)) ∧
      CutoverConclusion r install issue record.fence old target abort ∧
      (r.state (install+1)).native.dutyDrain.workerNudges (issue, owed) =
        some ⟨attempt, record.source, record.fence, some (if abort then record.fence+1 else record.fence)⟩ := by
  let issue := record.source.clock.key.issue
  obtain ⟨seed, install, old, target, abort, afterSeed, before, actualSeed, atSeed, seedPhase, throughSeed, conclusion, seeded, source⟩ :=
    seededNudgeReachesFirstExactCAS r boot limits config n attempt owed stamp record saved successor nudged active
  obtain ⟨fence, beforeSeed, epoch, actualFence, throughFence, oldWindow⟩ :=
    bootedDrainHasExactFenceOrigin r boot limits config seed issue old target seedPhase
  have fenceStamp : record.fence = epoch+1 := atSeed.symm.trans (throughFence seed beforeSeed (Nat.le_refl _)).2
  have beforeSeedRow := cancellationFreshIdentifier (r.nativeStepAt seed _ actualSeed (by intro _ impossible; cases impossible)).drainEffect
  change (world (r.state seed)).dispatch.obligations owed = none at beforeSeedRow
  have fresh : (world (r.state fence)).dispatch.obligations owed = none := by
    cases found : (world (r.state fence)).dispatch.obligations owed with
    | none => rfl
    | some debt =>
      have stable := (R9.recordedWakeRowsPersist r fence seed (Nat.le_of_lt beforeSeed)).2.2 owed debt found
      rw [beforeSeedRow] at stable
      cases stable
  obtain ⟨emptySnapshot, emptyLegacy⟩ := freshFenceHasUnusedWorkerAddress r boot limits config fence issue epoch owed old target actualFence fresh
  have interval (m : Nat) (later : fence+1 ≤ m) (through : m ≤ install) :=
    Outbox.keepsDrainingThrough r limits (config 0) (fence+1) issue (epoch+1) old target
      (throughFence (fence+1) (Nat.lt_succ_self _) (by omega)).1
      (throughFence (fence+1) (Nat.lt_succ_self _) (by omega)).2 m later (by
        intro j lower upper
        by_cases prior : j < seed
        · exact oldWindow j (by omega) prior
        · exact throughSeed j (by omega) (Nat.lt_of_lt_of_le upper through))
  have absent : (r.state install).native.dutyDrain.snapshots (issue, record.fence-1, .work owed) = none := by
    rw [fenceStamp, Nat.add_sub_cancel]
    exact (R9ADelivery.typedSnapshotStaysInBoundedDrain r (config 0) (fence+1) install issue epoch old target (.work owed)
      (by omega) (fun j lo hi => (interval j lo (Nat.le_of_lt hi)).1)).trans emptySnapshot
  have noLegacy : (r.state install).native.dutyDrain.legacyWorkerCuts (issue, record.fence-1, .work owed) = none := by
    rw [fenceStamp, Nat.add_sub_cancel]
    apply Eq.trans (legacyCutsStayThroughLaterEpoch r limits config (fence+1) install issue epoch (.work owed) (by omega) ?_) emptyLegacy
    intro j lower upper
    obtain ⟨row, found, aligned⟩ := Outbox.drainingUsesDispatchEpoch r boot limits (config 0) j issue (epoch+1)
      ⟨⟨old, target, (interval j lower (Nat.le_of_lt upper)).1⟩, (interval j lower (Nat.le_of_lt upper)).2⟩
    exact ⟨row, found, by omega⟩
  have openAtInstall : (world (r.state install)).dispatch.decided owed = none := by
    cases found : (world (r.state install)).dispatch.decided owed with
    | none => rfl
    | some decision =>
      have past := R9.recordedDecisionPersists r install n owed (Nat.le_of_lt before) decision found
      rw [pending] at past
      cases past
  have noNudge : (world (r.state install)).daemon.nudged owed = none := by
    cases found : (world (r.state install)).daemon.nudged owed with
    | none => rfl
    | some time =>
      have past := R9.recordedNudgePersists r install owed time found n (Nat.le_of_lt before)
      rw [unwritten] at past
      cases past
  refine ⟨seed, install, old, target, abort, afterSeed, before, actualSeed, conclusion, ?_⟩
  exact actualFirstCASInstallsSeededNudge r boot install issue record.fence owed old target abort limits (config install)
    conclusion _ seeded rfl rfl rfl source openAtInstall noNudge absent noLegacy

#print axioms firstInheritedNudgeInstallationIsExact

end Engine.V7.Contracts.Proofs.R9BSilent
