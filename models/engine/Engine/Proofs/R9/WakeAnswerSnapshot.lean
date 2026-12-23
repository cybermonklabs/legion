import Engine.Proofs.R9.WakeLedgerFrame
import Engine.Proofs.R9.WakeAnswerSource
import Engine.Proofs.Outbox.TodoDrainCoverage
import Engine.Proofs.R9ADelivery.SwitchExit
import Engine.Proofs.R9BSilent.DrainNudgeFrame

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

/-- A real native fence snapshots the exact open answered work row, including
its original clock; neither the later settlement nor a new duty chooses it. -/
theorem fenceRecordsWakeAnswer (r : Runner Original) (fence epoch owed : Nat) (key : EscalationKey)
    (limits : Limits) (configured : (r.state fence).native.limits = some limits)
    (atFence : DutyFenceAt r key.issue epoch fence) (current : (timed (r.state fence)).current key)
    (record : OwedRecord) (stored : (world (r.state fence)).dispatch.obligations owed = some record)
    (belongs : record.key = key) (unhandled : (world (r.state fence)).dispatch.decided owed = none) :
    ∃ debt, (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt ∧
      debt.key = key ∧ debt.since = record.since ∧ debt.deadline = record.deadline := by
  have openAtFence : DutyOpen (r.state fence) key (.work owed) := ⟨record, stored, belongs, unhandled⟩
  obtain ⟨debt, debtKey, clock, snapshot⟩ :=
    R9ADelivery.nativeFenceSnapshotsExactDuty r configured atFence current openAtFence
  have exactClock : some (record.since, record.deadline) = some (debt.since, debt.deadline) := by
    simpa [DutyClock, stored] using clock
  obtain ⟨since, deadline⟩ := Prod.mk.inj (Option.some.inj exactClock)
  exact ⟨debt, snapshot, debtKey, since.symm, deadline.symm⟩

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
        cases conclusion : disposition.conclusion <;> simpa [NativeDutyDrain.State.record, conclusion] using prior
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

/-- The fence and its draining window keep the answer's original nudge
value, including none. The fact concerns this exact durable answer row. -/
theorem wakeAnswerNudgeStaysThroughDrain (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (fence m owed : Nat)
    (key : EscalationKey) (record : OwedRecord) (keyOfRecord : record.key = key)
    (event : IssueFenceEvent r key.issue fence .a1)
    (stored : (world (r.state fence)).dispatch.obligations owed = some record)
    (later : fence < m)
    (window : ∀ j, fence < j → j < m → IssueDrainPhase (r.state j) key.issue .a2 .a1) :
    (world (r.state m)).daemon.nudged owed = (world (r.state fence)).daemon.nudged owed := by
  have afterFence : (world (r.state (fence + 1))).daemon.nudged owed =
      (world (r.state fence)).daemon.nudged owed := by
    apply Classical.byContradiction
    intro changed
    rcases R9BSilent.workNudgeChangeHasWriter r fence owed changed with ordinary | ⟨attempt, inherited⟩
    · change timedEvent (r.event fence) = some (.base (.engine (.engine (.nudgeArchitect owed)))) at ordinary
      rcases event with selected | ⟨_, selected⟩ <;> rw [selected] at ordinary <;> cases ordinary
    · rcases event with selected | ⟨_, selected⟩ <;> rw [selected] at inherited <;> cases inherited
  have persists (d : Nat) : fence + 1 + d ≤ m →
      (world (r.state (fence + 1 + d))).daemon.nudged owed = (world (r.state fence)).daemon.nudged owed := by
    induction d with
    | zero => intro _; exact afterFence
    | succ d prior =>
      intro upper
      let j := fence + 1 + d
      have after : fence < j := by dsimp [j]; omega
      have before : j < m := by dsimp [j]; omega
      have storedNow := (recordedWakeRowsPersist r fence j (Nat.le_of_lt after)).2.2 owed record stored
      have phase := window j after before
      have same := R9BSilent.frozenWorkNudgeStays r j owed record .a2 .a1 limits
        ((r.configurationIsImmutable j).trans config) storedNow (by rw [keyOfRecord]; exact phase)
      exact same.trans (prior (Nat.le_of_lt before))
  obtain ⟨d, exactCut⟩ := Nat.exists_eq_add_of_le (Nat.succ_le_of_lt later)
  rw [exactCut]
  exact persists d (by omega)

#print axioms wakeAnswerNudgeStaysThroughDrain

#print axioms oldWakeAnswerSnapshotPersists
#print axioms fenceRecordsWakeAnswer

end Engine.V7.Contracts.Proofs.R9
