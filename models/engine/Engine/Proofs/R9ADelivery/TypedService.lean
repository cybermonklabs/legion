import Engine.Proofs.R9ADelivery.SwitchExit
import Engine.Proofs.R9ADelivery.DrainAlignment
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9.WorkerNudgeFrame
import Engine.Proofs.R9BSilent.FrozenMarker

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem selectedTypedRecordAppears (r : Runner Original) {m issue old : Nat} {duty : NativeDuties.Duty}
    (selected : DutyDispositionSelects issue old duty (r.state m) (r.event m)) :
    ∃ record, (r.state (m + 1)).native.dutyDrain.dispositions (issue, old, duty) = some record ∨
      (r.state (m + 1)).native.dutyDrain.proposals (issue, old, duty) = some record := by
  obtain ⟨record, ran, _⟩ := selected
  have frame := (dutyRecordEdge (r.nativeStepAt m _ ran (by intro _ h; cases h))).2
  refine ⟨record, ?_⟩
  rw [frame]
  cases kind : record.conclusion <;> simp [NativeDutyDrain.State.record, kind, put]

/-- If the exact old debt remains available to be carried in a continuing
A2 drain, Dispatch must record a real proposal or a real final disposition.
The proposal branch does not claim that the switch has installed it. -/
theorem exactOpenTypedDutyGetsRecord (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n issue old : Nat) (duty : NativeDuties.Duty) (snapshot : NativeDutyDrain.Debt)
    (window : ∀ k ≥ n, DutyDrainAt (r.state k) issue old)
    (captured : ∀ k ≥ n,
      (r.state k).native.dutyDrain.cut (timed (r.state k)) issue .a2 old duty = some snapshot)
    (ready : ∃ first ≥ n, ∀ k ≥ first, ∃ debt,
      NativeDutyDrain.eligible (timed (r.state k)) issue duty = some debt ∧
      snapshot.key = debt.key ∧ snapshot.since = debt.since ∧ snapshot.deadline = debt.deadline ∧
      ∀ stamp, snapshot.nudged = some stamp → debt.nudged = some stamp) :
    ∃ m ≥ n, ∃ record, (r.state m).native.dutyDrain.dispositions (issue, old, duty) = some record ∨
      (r.state m).native.dutyDrain.proposals (issue, old, duty) = some record := by
  apply Classical.byContradiction
  intro never
  obtain ⟨start, lowerStart, available⟩ := ready
  have mode (k : Nat) (lower : n ≤ k) : (r.state k).keepsMode (r.state k).fleet := by
    obtain ⟨_, target, phase⟩ := window k lower
    obtain ⟨row, seen, _⟩ := drainingUsesIssueEpoch r boot limits configured k issue .a2 target phase
    exact R9A.existingIssueKeepsMode r boot k issue row seen
  have unrecorded (k : Nat) (lower : n ≤ k) :
      (r.state k).native.dutyDrain.dispositions (issue, old, duty) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, duty) = none := by
    constructor
    · cases h : (r.state k).native.dutyDrain.dispositions (issue, old, duty) with
      | none => rfl
      | some record => exact (never ⟨k, lower, record, Or.inl h⟩).elim
    · cases h : (r.state k).native.dutyDrain.proposals (issue, old, duty) with
      | none => rfl
      | some record => exact (never ⟨k, lower, record, Or.inr h⟩).elim
  have typed : DrainDispositionService r := dispatch.2.2.2.2.2.2.2.2.2.2.2.1
  obtain ⟨m, later, _, picked⟩ := typed.2.2.1 issue old duty start (by
    intro k threshold
    have since := Nat.le_trans lowerStart threshold
    obtain ⟨sample, after, quiet, live⟩ := Outbox.quietLiveIssueRecurs r boot dispatch limits
      (fun j => (r.configurationIsImmutable j).trans configured) k issue
      (fun j lower => mode j (Nat.le_trans since lower))
    have pastStart := Nat.le_trans threshold after
    have pastEntry := Nat.le_trans lowerStart pastStart
    obtain ⟨debt, eligible, same, since, deadline, nudge⟩ := available sample pastStart
    obtain ⟨noFinal, noProposal⟩ := unrecorded sample pastEntry
    have sampleConfig : (r.state sample).native.limits.isSome := by
      rw [(r.configurationIsImmutable sample).trans configured]
      rfl
    obtain ⟨next, selected, step, urgent⟩ := frozenDutyCarryOffered (r.state sample) issue old duty snapshot debt
      sampleConfig live quiet (window sample pastEntry) (captured sample pastEntry)
      eligible same since deadline nudge noProposal noFinal
    have uniform : r.policy sample = Original := by simp [Runner.policy]
    exact ⟨sample, after, _, next, selected, uniform.symm ▸ step, uniform.symm ▸ urgent⟩)
  obtain ⟨record, appears⟩ := selectedTypedRecordAppears r picked
  exact never ⟨m + 1, Nat.le_trans lowerStart (Nat.le_succ_of_le later), record, appears⟩

#print axioms exactOpenTypedDutyGetsRecord

private theorem storedWorkReadsNudge (s : RuleRunner.State) (id : Nat) (debt : NativeDutyDrain.Debt)
    (stored : NativeDutyDrain.source (timed s) (.work id) = some debt) :
    (world s).daemon.nudged id = debt.nudged := by
  change ((world s).dispatch.obligations id).map _ = some debt at stored
  cases found : (world s).dispatch.obligations id <;> rw [found] at stored
  · cases stored
  · exact congrArg NativeDutyDrain.Debt.nudged (Option.some.inj stored)

private theorem existingSourceKeepsNudge (r : Runner Original) {first last : Nat} {duty : DutyId}
    {old new : NativeDutyDrain.Debt}
    (before : NativeDutyDrain.source (timed (r.state first)) duty.native = some old)
    (after : NativeDutyDrain.source (timed (r.state last)) duty.native = some new)
    (later : first ≤ last) (stamp : Nat) (sample : old.nudged = some stamp) : new.nudged = some stamp := by
  cases duty with
  | work id =>
    exact (storedWorkReadsNudge _ id new after).symm.trans
      (R9.recordedNudgePersists r first id stamp ((storedWorkReadsNudge _ id old before).trans sample) last later)
  | parent id =>
    change ((fleet (r.state first)).engine.owed id).map _ = _ at before
    cases row : (fleet (r.state first)).engine.owed id <;> rw [row] at before
    · cases before
    · have absent : none = old.nudged := congrArg NativeDutyDrain.Debt.nudged (Option.some.inj before)
      cases absent.trans sample
  | refusal id =>
    change ((timed (r.state first)).refusalDuties id).map _ = _ at before
    cases row : (timed (r.state first)).refusalDuties id <;> rw [row] at before
    · cases before
    · have absent : none = old.nudged := congrArg NativeDutyDrain.Debt.nudged (Option.some.inj before)
      cases absent.trans sample

/-- A still-open source on the same run can be carried without
rewriting its key, deadline, or already-recorded nudge. -/
theorem openDutyCanCarryOriginalSource (r : Runner Original) (boot : Boots r)
    {first last : Nat} {key : EscalationKey} {duty : DutyId} {snapshot : NativeDutyDrain.Debt}
    (stored : NativeDutyDrain.source (timed (r.state first)) duty.native = some snapshot)
    (sameKey : snapshot.key = key) (later : first ≤ last)
    (current : (timed (r.state last)).current key) (opened : DutyOpen (r.state last) key duty) :
    ∃ debt, NativeDutyDrain.eligible (timed (r.state last)) key.issue duty.native = some debt ∧
      snapshot.key = debt.key ∧ snapshot.since = debt.since ∧ snapshot.deadline = debt.deadline ∧
      ∀ stamp, snapshot.nudged = some stamp → debt.nudged = some stamp := by
  obtain ⟨debt, actual, keyEq, since, deadline⟩ :=
    dutySourceKeepsKeyAndClock r boot first last duty snapshot stored later
  have exactKey := keyEq.trans sameKey
  have eligible := NativeDutyDrain.eligibleOfSource actual (congrArg EscalationKey.issue exactKey)
    (exactKey.symm ▸ current) (by rw [exactKey]; cases duty <;> exact opened)
  exact ⟨debt, eligible, keyEq.symm, since.symm, deadline.symm,
    existingSourceKeepsNudge r (duty := duty) stored actual later⟩

/-- The original source supplies a lawful carry for a frozen debt
that stays open throughout a continuing drain. -/
theorem exactFrozenOpenDutyGetsRecord (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {first n old : Nat} {key : EscalationKey} {duty : DutyId} {snapshot : NativeDutyDrain.Debt}
    (prior : first ≤ n)
    (stored : NativeDutyDrain.source (timed (r.state first)) duty.native = some snapshot)
    (sameKey : snapshot.key = key) (window : ∀ k ≥ n, DutyDrainAt (r.state k) key.issue old)
    (captured : ∀ k ≥ n, (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot)
    (stillOpen : ∀ k ≥ n, (timed (r.state k)).current key ∧ DutyOpen (r.state k) key duty) :
    ∃ m ≥ n, ∃ record, (r.state m).native.dutyDrain.dispositions (key.issue, old, duty.native) = some record ∨
      (r.state m).native.dutyDrain.proposals (key.issue, old, duty.native) = some record := by
  apply exactOpenTypedDutyGetsRecord r boot dispatch configured n key.issue old duty.native snapshot window
  · intro m later
    exact (NativeDutyDrain.State.frozenCut (R9BSilent.bootedTypedCutIsFrozen r boot m key.issue old)).trans
      (captured m later)
  · refine ⟨n, Nat.le_refl _, fun m later => ?_⟩
    obtain ⟨current, opened⟩ := stillOpen m later
    exact openDutyCanCarryOriginalSource r boot stored sameKey (Nat.le_trans prior later) current opened

#print axioms openDutyCanCarryOriginalSource
#print axioms exactFrozenOpenDutyGetsRecord

/-- The reverse compare-and-set cannot substitute a different source.
The abort branch certifies legacy ownership; the finish branch calls
native service for the exact returned duty. -/
theorem reverseCarryAtExactConclusion (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {carried n fence settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt} {abort : Bool}
    (afterCarry : carried < fence) (atDrain : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2)
    (before : CutoverRunAt (r.state fence) key old res)
    (during : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1)
    (stored : NativeDutyDrain.source (timed (r.state (carried + 1))) duty.native = some debt)
    (sameKey : debt.key = key)
    (stillOpen : ∀ k, n ≤ k → k ≤ settled + 1 → DutyOpen (r.state k) key duty)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 abort)
    (after : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (native : ∀ returned, abort = false →
      NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some returned →
      InstalledNativeDutySettlement r b (settled + 1) key duty (old + 1) res returned) :
    LegacyCarriedReverseDrain r b carried n key duty res debt := by
  obtain ⟨returned, installedSource, exactKey, sameSince, sameDeadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (carried + 1) (settled + 1) duty debt stored (by omega)
  have clock (k : Nat) (later : n ≤ k) :
      DutyClock (r.state k) duty = some (debt.since, debt.deadline) := by
    obtain ⟨actual, found, _, since, deadline⟩ :=
      dutySourceKeepsKeyAndClock r boot (carried + 1) k duty debt stored (by omega)
    have clock := dutyClockReadsSource (r.state k) duty
    rw [found, Option.map_some, since, deadline] at clock
    exact clock.symm
  refine ⟨fence, settled, old, abort, returned, afterCarry, atDrain, beforeInstall, fenced, before, during,
    (fun k later upper => ⟨stillOpen k later (Nat.le_succ_of_le upper), clock k later⟩),
    cutover, after, stillOpen (settled + 1) (Nat.le_succ_of_le beforeInstall) (Nat.le_refl _), installedSource,
    exactKey.trans sameKey, sameSince, sameDeadline,
    existingSourceKeepsNudge r (duty := duty) stored installedSource (by omega), ?_⟩
  cases abort with
  | false => exact native returned rfl installedSource
  | true => exact cutoverInstallsLegacyImmediately r ((r.configurationIsImmutable settled).trans configured)
      cutover rfl after

#print axioms reverseCarryAtExactConclusion

end Engine.V7.Contracts.Proofs.R9ADelivery
