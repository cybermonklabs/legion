import Engine.Proofs.R9.WakeLedgerFrame
import Engine.Proofs.R9.WakeAnswerSource
import Engine.Proofs.Outbox.TodoDrainCoverage

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- An earlier sample in this answer's lineage cannot have already handled
that record if the same answer debt is still open later. -/
theorem wakeAnswerOpenEarlier (r : Runner Original) (n j k owed : Nat) (key : EscalationKey)
    (record : OwedRecord) (created : n ≤ j) (later : j ≤ k)
    (stored : (world (r.state n)).dispatch.obligations owed = some record) (keyOfDebt : record.key = key)
    (unhandled : (world (r.state k)).dispatch.decided owed = none) : DutyOpen (r.state j) key (.work owed) := by
  refine ⟨record, (recordedWakeRowsPersist r n j created).2.2 owed record stored, keyOfDebt, ?_⟩
  cases decided : (world (r.state j)).dispatch.decided owed with
  | none => rfl
  | some decision => cases unhandled.symm.trans (recordedDecisionPersists r j k owed later decision decided)

private theorem typedWorkAtFence (r : Runner Original) (fence issue epoch : Nat) (limits : Limits)
    (configured : (r.state fence).native.limits = some limits) (atFence : DutyFenceAt r issue epoch fence) :
    (r.state (fence + 1)).native.dutyDrain =
      (r.state fence).native.dutyDrain.fence (timed (r.state fence)) issue .a2 epoch := by
  obtain ⟨phase, generation, target, routed | ⟨attached, routed⟩⟩ := atFence
  · have actual := r.nativeStepAt fence _ routed (by intro sender bad; cases bad)
    have pin : r.policy fence = Original := by simp [Runner.policy]
    rw [pin] at actual
    cases actual with
    | drain _ scope _ _ _ _ =>
      cases Option.some.inj scope
      change Original.afterNativeDutyDrain (r.state fence) issue _ (.fence issue target) = _
      simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, configured, phase, generation, Original]
  · have actual := r.nativeStepAt fence _ routed (by intro sender bad; cases bad)
    have pin : r.policy fence = Original := by simp [Runner.policy]
    rw [pin] at actual
    have agrees := actual.attachedControlAgreesAtPhaseEdge configured attached rfl
    have modePhase : (r.state fence).mode.phase = .active .a2 := agrees.1.symm.trans phase
    have modeEpoch : (r.state fence).mode.epoch = epoch := agrees.2.1.symm.trans generation
    cases actual with
    | mode _ _ bound _ _ _ =>
      cases Option.some.inj (attached.symm.trans bound)
      change Original.afterAttachedDutyDrain (r.state fence) issue (.fence target) = _
      simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, configured, modePhase, modeEpoch, Original]

/-- A real native fence snapshots the exact open answered work row, including
its original clock; neither the later settlement nor a new duty chooses it. -/
theorem fenceRecordsWakeAnswer (r : Runner Original) (fence epoch owed : Nat) (key : EscalationKey)
    (limits : Limits) (configured : (r.state fence).native.limits = some limits)
    (atFence : DutyFenceAt r key.issue epoch fence) (current : (timed (r.state fence)).current key)
    (record : OwedRecord) (stored : (world (r.state fence)).dispatch.obligations owed = some record)
    (belongs : record.key = key) (unhandled : (world (r.state fence)).dispatch.decided owed = none) :
    ∃ debt, (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt ∧
      debt.key = key ∧ debt.since = record.since ∧ debt.deadline = record.deadline := by
  let debt : NativeDutyDrain.Debt := ⟨key, record.since, record.deadline, (world (r.state fence)).daemon.nudged owed⟩
  have source : NativeDutyDrain.source (timed (r.state fence)) (.work owed) = some debt := by
    change ((world (r.state fence)).dispatch.obligations owed).map _ = _
    rw [stored]
    simp [debt, belongs]
  have eligible := NativeDutyDrain.eligibleOfSource source (rfl : debt.key.issue = key.issue) current
    (show NativeDuties.Open (timed (r.state fence)) key (.work owed) from ⟨record, stored, belongs, unhandled⟩)
  refine ⟨debt, ?_, rfl, rfl, rfl⟩
  rw [typedWorkAtFence r fence key.issue epoch limits configured atFence]
  simp [NativeDutyDrain.State.fence, eligible]

#print axioms wakeAnswerOpenEarlier
/-- The old frozen address cannot be overwritten by a later mode fence.
An exact new fence may change another generation, not this snapshot. -/
theorem oldWakeAnswerSnapshotPersists (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue epoch owed : Nat)
    (row : Issue) (known : (world (r.state n)).dispatch.issues issue = some row) (old : epoch < row.modeEpoch)
    (debt : NativeDutyDrain.Debt) (saved : (r.state n).native.dutyDrain.snapshots (issue, epoch, .work owed) = some debt) :
    ∀ m ≥ n, (r.state m).native.dutyDrain.snapshots (issue, epoch, .work owed) = some debt := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact saved
  | succ d prior =>
    cases sender : r.senderEvent (n + d) with
    | some action =>
      change (r.state (n + d + 1)).native.dutyDrain.snapshots (issue, epoch, .work owed) = _
      rw [((r.senderMoveAt (n + d) action).mp sender).2.1]
      exact prior
    | none =>
      let k := n + d
      have actual := r.valid k
      rw [show r.senderEvent k = none from sender] at actual
      have edge : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k + 1)) := by
        simpa only [Runner.policy, ite_self] using actual.1
      change (r.state (k + 1)).native.dutyDrain.snapshots (issue, epoch, .work owed) = _
      cases Outbox.typedChange edge ((r.configurationIsImmutable k).trans configured) with
      | stable snapshots _ => exact (congrFun snapshots _).trans prior
      | record owner generation duty disposition _ written =>
        rw [written]
        exact prior
      | fence owner previousMode target before after label beforeAt _ _ written =>
        have distinct : ¬ (issue = owner ∧ epoch = before.modeEpoch) := by
          rintro ⟨same, sameEpoch⟩
          subst owner
          obtain ⟨current, found, advanced⟩ :=
            issueModeEpochNeverBackwards r limits configured n issue row known k (by dsimp [k]; omega)
          have sameRow := Option.some.inj (found.symm.trans beforeAt)
          subst current
          omega
        rw [written]
        cases previousMode <;> simpa [NativeDutyDrain.State.fence, distinct] using prior

#print axioms oldWakeAnswerSnapshotPersists
#print axioms fenceRecordsWakeAnswer

end Engine.V7.Contracts.Proofs.R9
