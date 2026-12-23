import Engine.Proofs.R9BSilent.InheritedNudgeOrigin
import Engine.Proofs.R9BSilent.WorkerNudgeLineage
import Engine.Proofs.R9ARecovery.PreTicketOutcome
import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- The actual daemon applies the inherited stamp if the source is still
open in its installed active era. An old row detached from the exact
cancellation is not sufficient evidence for the offer. -/
theorem installedInheritedNudgeIsServed (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ m, (r.state m).native.limits = some limits) (service : DaemonService r)
    (n attempt owed stamp : Nat) (record : NativeDrain.WorkerCancellation)
    (written : (r.state n).native.drain.workerCancellations attempt = some record)
    (successor : record.successor = some owed) (inherited : record.source.nudge = some stamp)
    (stays : ∀ m ≥ n,
      let s := r.state m
      let key := record.source.clock.key
      RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∧ s.fleet.current key ∧
      (world s).dispatch.decided owed = none ∧ (world s).daemon.nudged owed = none)
    (installed : ∀ m ≥ n,
      let s := r.state m
      let issue := record.source.clock.key.issue
      let era := (s.native.drain.ledger s.fleet issue).epoch
      s.native.dutyDrain.workerNudges (issue, owed) = some ⟨attempt, record.source, record.fence, some era⟩ ∧
      record.fence ≤ era) :
    ∃ m ≥ n, r.event m = .applyCarriedWorkerNudge attempt owed ∧
      (world (r.state (m+1))).daemon.nudged owed = some stamp := by
  obtain ⟨m, later, actualStamp, selected, enabled, wrote⟩ :=
    R9ARecovery.recurringCarriedWorkerNudgeIsApplied r service n attempt owed (by
      intro j lower
      obtain ⟨m, after, quiet⟩ := R9.nextQuietSample r limits j configured
      have past := Nat.le_trans lower after
      obtain ⟨⟨row, seen, _, stepless, phase, era⟩, current, undecided, unnudged⟩ := stays m past
      obtain ⟨stored, afterFence⟩ := installed m past
      have kept := recordedWorkerCancellationPersists r n attempt record written m past
      obtain ⟨_, _, _, clock⟩ := workerCancellationKeepsSourceSample r boot m attempt record kept
      have ownerMode : NativeDrain.issueMode row = .a2 := by simp [NativeDrain.issueMode, stepless]
      have cfg : (r.state m).native.limits.isSome = true := by rw [configured]; rfl
      obtain ⟨ready, urgency⟩ := installedInheritedWorkerNudgeOffers (r.state m) record.source.clock.key.issue attempt owed stamp
        record kept successor inherited rfl (clock owed successor) undecided current unnudged cfg row seen
        (ownerMode.symm ▸ phase) era (era ▸ stored) (era ▸ afterFence) quiet
      have pinned : r.policy m = Original := by simp [Runner.policy]
      exact ⟨m, after, stamp, ready, pinned.symm ▸ urgency⟩)
  obtain ⟨actual, found, _, fromRecord, _⟩ := enabled
  have same := Option.some.inj (found.symm.trans (recordedWorkerCancellationPersists r n attempt record written m later))
  subst actual
  exact ⟨m, later, selected, Option.some.inj (fromRecord.symm.trans inherited) ▸ wrote⟩

#print axioms installedInheritedNudgeIsServed

end Engine.V7.Contracts.Proofs.R9BSilent
