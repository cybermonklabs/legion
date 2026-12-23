import Engine.Proofs.R9ADelivery.RunWindow
import Engine.Proofs.R9ADelivery.SourceBirth

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6

theorem dutyRecordEdge {rules : Rules} {s t : RuleRunner.State} {p issue old native record}
    (step : RuleRunner.Step rules s p (.dutyDrain issue old native record) t) :
    s.dutyDrainMayRecord issue old native record ∧
    t.native.dutyDrain = s.native.dutyDrain.record issue old native record := by
  cases step
  exact ⟨by assumption, rfl⟩

/-- A non-carry record is a final disposition on the exact admitted old epoch and address.
It is not inferred from a fence, a proposal, or the installation of another owner. -/
theorem directDutySwitchExit {rules : Rules} {r : Runner rules} {n m fence old : Nat}
    {key : EscalationKey} {duty : DutyId} {record : NativeDutyDrain.Disposition}
    (fenced : DutyFenceAt r key.issue old fence) (late : n ≤ m) (during : fence < m)
    (taken : r.event m = .dutyDrain key.issue old duty.native record)
    (same : record.debt.key = key)
    (clock : DutyClock (r.state n) duty = some (record.debt.since, record.debt.deadline))
    (final : record.conclusion ≠ .carry)
    (noSuccessor : (r.state m).native.dutyDrain.successors (key.issue, old, duty.native) = none) :
    DutyModeDispositionAt r n key duty old fence := by
  obtain ⟨canRecord, recorded⟩ := dutyRecordEdge (r.nativeStepAt m _ taken (by intro _ h; cases h))
  obtain ⟨_, _, epoch, clean, target, draining, _⟩ := canRecord
  refine ⟨fenced, m, during, ⟨epoch, target, draining⟩, record, taken, same, clock,
    Or.inl ⟨late, final, ⟨clean, ?_⟩, ?_⟩⟩
  · rw [recorded]
    cases shape : record.conclusion <;> simp_all [NativeDutyDrain.State.record, put]
  · rw [recorded]
    cases shape : record.conclusion <;> simp_all [NativeDutyDrain.State.record]

/-- Writing a carry only records its proposal. The final disposition and installed successor
are still absent when they were absent before that edge. -/
theorem carryProposalIsNotInstallation {rules : Rules} {s t : RuleRunner.State} {p issue old native record}
    (step : RuleRunner.Step rules s p (.dutyDrain issue old native record) t)
    (carry : record.conclusion = .carry) :
    t.native.dutyDrain.proposals (issue, old, native) = some record ∧
    t.native.dutyDrain.dispositions = s.native.dutyDrain.dispositions ∧
    t.native.dutyDrain.successors = s.native.dutyDrain.successors := by
  rw [(dutyRecordEdge step).2]
  simp [NativeDutyDrain.State.record, carry, put]

#print axioms dutyRecordEdge
#print axioms directDutySwitchExit
#print axioms carryProposalIsNotInstallation

/-- The recorded proposal's key, clock and existing nudge come from its
exact frozen source, not from a later generation of the same duty. -/
theorem selectedProposalUsesFrozenSource {rules : Rules} {s t : RuleRunner.State} {p issue old duty record}
    (step : RuleRunner.Step rules s p (.dutyDrain issue old duty record) t)
    (carry : record.conclusion = .carry)
    (frozen : s.native.dutyDrain.growingCuts (issue, old) = none) :
    ∃ debt, s.native.dutyDrain.snapshots (issue, old, duty) = some debt ∧
      NativeDutyDrain.eligible s.fleet issue duty = some record.debt ∧
      debt.key = record.debt.key ∧ debt.since = record.debt.since ∧ debt.deadline = record.debt.deadline ∧
      ∀ stamp, debt.nudged = some stamp → record.debt.nudged = some stamp := by
  obtain ⟨_, _, _, _, _, _, ⟨_, valid⟩ | ⟨_, _, _, contradicts, _⟩⟩ := (dutyRecordEdge step).1
  · obtain ⟨debt, snapshot, current, clock⟩ := NativeDutyDrain.State.carriedClock valid carry
    exact ⟨debt, (NativeDutyDrain.State.frozenCut frozen).symm.trans snapshot, current, clock⟩
  · exact (contradicts carry).elim

#print axioms selectedProposalUsesFrozenSource

private theorem nativeDrainWritesDutyLedger {rules : Rules} {s t : RuleRunner.State} {p issue event}
    (step : RuleRunner.Step rules s p (.drain event) t) (boundAt : event.cutoverIssue = some issue) :
    t.native.dutyDrain = rules.afterNativeDutyDrain s issue t.fleet event := by
  cases step
  expose_names
  have eq := Option.some.inj (identified.symm.trans boundAt)
  subst_vars
  rfl

private theorem attachedDrainWritesDutyLedger {rules : Rules} {s t : RuleRunner.State} {p issue event}
    (step : RuleRunner.Step rules s p (.mode event) t) (boundAt : s.modeIssue = some issue) :
    t.native.dutyDrain = rules.afterAttachedDutyDrain s issue event := by
  cases step
  expose_names
  have same := Option.some.inj (bound.symm.trans boundAt)
  subst_vars
  rfl

/-- The native source is the same debt and clock as the open delivery duty. -/
theorem dutyOpenHasSource {before : RuleRunner.State} {key : EscalationKey} {duty : DutyId}
    (owed : DutyOpen before key duty) :
    ∃ debt, debt.key = key ∧ DutyClock before duty = some (debt.since, debt.deadline) ∧
      NativeDutyDrain.source (timed before) duty.native = some debt := by
  cases duty with
  | work id =>
    obtain ⟨d, found, exactKey, _⟩ := owed
    refine ⟨⟨key, d.since, d.deadline, (world before).daemon.nudged id⟩, rfl, ?_, ?_⟩
    · change ((world before).dispatch.obligations id).map _ = _
      rw [found]
      rfl
    · change ((world before).dispatch.obligations id).map _ = _
      rw [found]
      change some (⟨d.key, d.since, d.deadline, (world before).daemon.nudged id⟩ : NativeDutyDrain.Debt) = _
      rw [exactKey]
  | refusal id =>
    obtain ⟨d, found, exactKey, _⟩ := owed
    refine ⟨⟨key, 0, d.nextBy, none⟩, rfl, ?_, ?_⟩
    · change (before.fleet.refusalDuties id).map _ = _
      rw [found]
      rfl
    · change (before.fleet.refusalDuties id).map _ = _
      rw [found]
      change some (⟨d.key, 0, d.nextBy, none⟩ : NativeDutyDrain.Debt) = _
      rw [exactKey]
  | parent parent =>
    obtain ⟨exactKey, _, ⟨d, found⟩, _, _⟩ := owed
    refine ⟨⟨key, d.owedSince, d.deadline, none⟩, rfl, ?_, ?_⟩
    · change ((fleet before).engine.owed parent).map _ = _
      rw [found]
      rfl
    · change ((fleet before).engine.owed parent).map _ = _
      rw [found, exactKey]
      rfl

#print axioms dutyOpenHasSource

/-- The actual fence writes the old decider's typed cut on either route. -/
theorem fenceWritesTypedCut (r : Runner Original) {fence issue old : Nat}
    {owner target : OpaqueModeDrain.Mode} {limits : NativeTiming.Limits}
    (configured : (r.state fence).native.limits = some limits)
    (fenced : IssueFenceAt r issue old fence owner target) :
    (r.state (fence + 1)).native.dutyDrain =
      (r.state fence).native.dutyDrain.fence (timed (r.state fence)) issue owner old false := by
  let before := r.state fence
  obtain ⟨phase, modeEpoch, event⟩ := fenced
  rcases event with taken | ⟨attachment, taken⟩
  · have step := r.nativeStepAt fence _ taken (by intro _ h; cases h)
    have uniform : r.policy fence = Original := by simp [Runner.policy]
    rw [uniform] at step
    rw [nativeDrainWritesDutyLedger step rfl]
    change Original.afterDutyDrain before issue
      (before.native.drain.ledger before.fleet issue).phase
      (before.native.drain.ledger before.fleet issue).epoch (some none) = _
    rw [phase, modeEpoch]
    have beforeConfig : before.native.limits = some limits := configured
    simp [RuleRunner.Rules.afterDutyDrain, beforeConfig] <;> rfl
  · have step := r.nativeStepAt fence _ taken (by intro _ h; cases h)
    have uniform : r.policy fence = Original := by simp [Runner.policy]
    rw [uniform] at step
    have agree := step.attachedControlAgreesAtPhaseEdge configured attachment rfl
    rw [attachedDrainWritesDutyLedger step attachment]
    change Original.afterDutyDrain before issue before.mode.phase before.mode.epoch (some none) = _
    rw [← agree.1, ← agree.2.1, phase, modeEpoch]
    have beforeConfig : before.native.limits = some limits := configured
    simp [RuleRunner.Rules.afterDutyDrain, beforeConfig] <;> rfl

#print axioms fenceWritesTypedCut

/-- An A2 fence takes its exact open debt from the old source table. -/
theorem nativeFenceSnapshotsExactDuty (r : Runner Original) {fence old : Nat}
    {key : EscalationKey} {duty : DutyId} {limits : NativeTiming.Limits}
    (configured : (r.state fence).native.limits = some limits)
    (fenced : DutyFenceAt r key.issue old fence)
    (current : (timed (r.state fence)).current key)
    (owed : DutyOpen (r.state fence) key duty) :
    ∃ debt, debt.key = key ∧ DutyClock (r.state fence) duty = some (debt.since, debt.deadline) ∧
      (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, old, duty.native) = some debt := by
  obtain ⟨debt, keyEq, clock, stored⟩ := dutyOpenHasSource owed
  have nativeOwed : NativeDuties.Open (timed (r.state fence)) debt.key duty.native := by
    rw [keyEq]
    cases duty <;> exact owed
  have eligible := NativeDutyDrain.eligibleOfSource stored (congrArg EscalationKey.issue keyEq)
    (keyEq.symm ▸ current) nativeOwed
  obtain ⟨phase, modeEpoch, target, event⟩ := fenced
  have frame := fenceWritesTypedCut r configured
    (show IssueFenceAt r key.issue old fence .a2 target from ⟨phase, modeEpoch, event⟩)
  refine ⟨debt, keyEq, clock, ?_⟩
  rw [frame]
  simp [NativeDutyDrain.State.fence, eligible]

#print axioms nativeFenceSnapshotsExactDuty

private theorem conclusionWritesExactDuties (r : Runner Original) {whereAt issue old : Nat}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    (configured : (r.state whereAt).native.limits = some limits)
    (cutover : CutoverConclusion r whereAt issue (old + 1) owner target abort) :
    (r.state (whereAt + 1)).native.dutyDrain =
      let pre := (r.state whereAt).native.dutyDrain
      let generation := if abort then old + 2 else old + 1
      let concluded := pre.conclude (timed (r.state whereAt)) issue owner old
        (if abort then owner else target) generation
      pre.installWorkerNudges concluded (timed (r.state whereAt)) issue (old + 1) generation := by
  obtain ⟨_, label, phase, stamp, _⟩ := cutover
  unfold IssueDrainPhase at phase
  have uniform : r.policy whereAt = Original := by simp [Runner.policy]
  cases abort <;> rcases label with taken | ⟨attached, taken⟩
  · have step := r.nativeStepAt whereAt _ taken (by intro _ h; cases h)
    rw [uniform] at step
    rw [nativeDrainWritesDutyLedger step rfl]
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, phase, stamp, configured]
  · have step := r.nativeStepAt whereAt _ taken (by intro _ h; cases h)
    rw [uniform] at step
    have agree := step.attachedControlAgreesAtPhaseEdge configured attached rfl
    rw [attachedDrainWritesDutyLedger step attached]
    simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
      ← agree.1, ← agree.2.1, phase, stamp, configured]
  · have step := r.nativeStepAt whereAt _ taken (by intro _ h; cases h)
    rw [uniform] at step
    rw [nativeDrainWritesDutyLedger step rfl]
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, phase, stamp, configured]
  · have step := r.nativeStepAt whereAt _ taken (by intro _ h; cases h)
    rw [uniform] at step
    have agree := step.attachedControlAgreesAtPhaseEdge configured attached rfl
    rw [attachedDrainWritesDutyLedger step attached]
    simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain,
      ← agree.1, ← agree.2.1, phase, stamp, configured]

private theorem nativeControlKeepsSource {d d' : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (step : NativeDrain.Step d f p e d' g)
    (control : match e with | .fence .. | .finishSwitch .. | .abortSwitch .. => True | _ => False)
    (duty : NativeDuties.Duty) : NativeDutyDrain.source g duty = NativeDutyDrain.source f duty := by
  cases step <;> try contradiction
  all_goals cases duty <;> rfl

private theorem attachedInstallKeepsSource {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p (.mode e) t) (duty : NativeDuties.Duty) :
    NativeDutyDrain.source (timed t) duty = NativeDutyDrain.source (timed s) duty := by
  cases step
  cases duty <;> rfl

/-- Neither installing compare-and-set rewrites the original source or
its clock. The worker nudge ledger is separate from the fleet source. -/
theorem conclusionKeepsDutySource {rules : Rules} (r : Runner rules) {m issue generation : Nat}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (cutover : CutoverConclusion r m issue generation owner target abort) (duty : NativeDuties.Duty) :
    NativeDutyDrain.source (timed (r.state (m + 1))) duty =
      NativeDutyDrain.source (timed (r.state m)) duty := by
  have label := cutover.2.1
  cases abort <;> rcases label with taken | ⟨_, taken⟩
  · exact nativeControlKeepsSource (r.nativeStepAt m _ taken (by intro _ h; cases h)).drainEffect trivial duty
  · exact attachedInstallKeepsSource (r.nativeStepAt m _ taken (by intro _ h; cases h)) duty
  · exact nativeControlKeepsSource (r.nativeStepAt m _ taken (by intro _ h; cases h)).drainEffect trivial duty
  · exact attachedInstallKeepsSource (r.nativeStepAt m _ taken (by intro _ h; cases h)) duty

#print axioms conclusionKeepsDutySource

/-- Closing the old generation's gate cannot itself author a new
duty source. -/
theorem fenceKeepsDutySource {rules : Rules} (r : Runner rules) {m issue epoch : Nat}
    {owner target : OpaqueModeDrain.Mode}
    (fence : IssueFenceAt r issue epoch m owner target) (duty : NativeDuties.Duty) :
    NativeDutyDrain.source (timed (r.state (m + 1))) duty =
      NativeDutyDrain.source (timed (r.state m)) duty := by
  rcases fence.2.2 with taken | ⟨_, taken⟩
  · exact nativeControlKeepsSource (r.nativeStepAt m _ taken (by intro _ h; cases h)).drainEffect trivial duty
  · exact attachedInstallKeepsSource (r.nativeStepAt m _ taken (by intro _ h; cases h)) duty

#print axioms fenceKeepsDutySource

/-- Birth and either switch-control edge cannot share a cut. -/
theorem dutyBirthIsNotControlEdge {rules : Rules} (r : Runner rules) {m : Nat} {duty : NativeDuties.Duty}
    {debt : NativeDutyDrain.Debt}
    (missing : NativeDutyDrain.source (timed (r.state m)) duty = none)
    (born : NativeDutyDrain.source (timed (r.state (m + 1))) duty = some debt) :
    (∀ issue epoch owner target, ¬ IssueFenceAt r issue epoch m owner target) ∧
    (∀ issue epoch owner target abort, ¬ CutoverConclusion r m issue epoch owner target abort) := by
  constructor
  · intro _ _ _ _ fenced
    have stable := fenceKeepsDutySource r fenced duty
    rw [born, missing] at stable
    cases stable
  · intro _ _ _ _ _ installed
    have stable := conclusionKeepsDutySource r installed duty
    rw [born, missing] at stable
    cases stable

#print axioms dutyBirthIsNotControlEdge

/-- The actual covered legacy conclusion certifies ownership at its
immediate poststate, including when it is an abort to A1. -/
theorem cutoverInstallsLegacyImmediately (r : Runner Original) {m epoch : Nat}
    {key : EscalationKey} {res : Admission.Reservation} {limits : Limits}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (configured : (r.state m).native.limits = some limits)
    (cutover : CutoverConclusion r m key.issue epoch owner target abort)
    (legacy : (if abort then owner else target) = .a1)
    (run : CutoverRunAt (r.state (m + 1)) key (if abort then epoch + 1 else epoch) res) :
    LegacyDeciderOwns r (m + 1) key := by
  obtain ⟨row, found, exactKey, stamp, mode⟩ := conclusionReflectsExactRun r configured cutover run
  have a1 := mode.trans legacy
  have notNative : row.stepless = false := by
    cases h : row.stepless with
    | false => rfl
    | true => simp [NativeDrain.issueMode, h] at a1
  exact ⟨row, res, found, exactKey, notNative, run.2.1, run.2.2,
    cutover.2.2.2.2.2.1.trans (congrArg OpaqueModeDrain.Phase.active legacy),
    cutover.2.2.2.2.2.2.1.trans stamp.symm, m, Nat.lt_succ_self _, epoch, owner, target, abort,
    cutover, legacy, stamp.symm⟩

#print axioms cutoverInstallsLegacyImmediately

private theorem checkedNativeDutyDrain {s t : RuleRunner.State} {p i e}
    (step : RuleRunner.Step Original s p (.drain e) t) (boundAt : e.cutoverIssue = some i) :
    Original.permitsNativeDutyDrain s i e := by
  cases step
  expose_names
  have same := Option.some.inj (identified.symm.trans boundAt)
  subst i
  exact duties

private theorem checkedAttachedDutyDrain {s t : RuleRunner.State} {p i e}
    (step : RuleRunner.Step Original s p (.mode e) t) (boundAt : s.modeIssue = some i) :
    Original.permitsAttachedDutyDrain s i e := by
  cases step
  expose_names
  have same := Option.some.inj (bound.symm.trans boundAt)
  subst i
  exact duties

/-- Either route to the actual switch checks the old typed cut, not
the new decider's debt table. -/
theorem conclusionChecksTypedCoverage (r : Runner Original) {m issue old : Nat}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    (configured : (r.state m).native.limits = some limits)
    (cutover : CutoverConclusion r m issue (old + 1) owner target abort) :
    (r.state m).native.dutyDrain.covered (timed (r.state m)) issue owner old := by
  obtain ⟨_, label, phase, stamp, _⟩ := cutover
  unfold IssueDrainPhase at phase
  have uniform : r.policy m = Original := by simp [Runner.policy]
  cases abort <;> rcases label with taken | ⟨attach, taken⟩
  · have edge := r.nativeStepAt m _ taken (by intro _ h; cases h)
    rw [uniform] at edge
    simpa [RuleRunner.Rules.permitsNativeDutyDrain, RuleRunner.Rules.permitsDutyConclusion, configured, phase, stamp]
      using checkedNativeDutyDrain edge rfl
  · have edge := r.nativeStepAt m _ taken (by intro _ h; cases h)
    rw [uniform] at edge
    have agrees := edge.attachedControlAgreesAtPhaseEdge configured attach rfl
    simpa [RuleRunner.Rules.permitsAttachedDutyDrain, RuleRunner.Rules.permitsDutyConclusion,
      configured, ← agrees.1, ← agrees.2.1, phase, stamp] using checkedAttachedDutyDrain edge attach
  · have edge := r.nativeStepAt m _ taken (by intro _ h; cases h)
    rw [uniform] at edge
    simpa [RuleRunner.Rules.permitsNativeDutyDrain, RuleRunner.Rules.permitsDutyConclusion, configured, phase, stamp]
      using checkedNativeDutyDrain edge rfl
  · have edge := r.nativeStepAt m _ taken (by intro _ h; cases h)
    rw [uniform] at edge
    have agrees := edge.attachedControlAgreesAtPhaseEdge configured attach rfl
    simpa [RuleRunner.Rules.permitsAttachedDutyDrain, RuleRunner.Rules.permitsDutyConclusion,
      configured, ← agrees.1, ← agrees.2.1, phase, stamp] using checkedAttachedDutyDrain edge attach

/-- If an A2 cut has no earlier final row, its covered switch cannot
settle the frozen debt without a proposal of the exact addressed duty. -/
theorem coveredSnapshotNeedsProposal (r : Runner Original) {m issue old : Nat}
    {target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    {duty : NativeDuties.Duty} {debt : NativeDutyDrain.Debt}
    (configured : (r.state m).native.limits = some limits)
    (cutover : CutoverConclusion r m issue (old + 1) .a2 target abort)
    (frozen : (r.state m).native.dutyDrain.growingCuts (issue, old) = none)
    (snapshot : (r.state m).native.dutyDrain.snapshots (issue, old, duty) = some debt)
    (fresh : (r.state m).native.dutyDrain.dispositions (issue, old, duty) = none) :
    ∃ proposal, (r.state m).native.dutyDrain.proposals (issue, old, duty) = some proposal := by
  have checked := conclusionChecksTypedCoverage r configured cutover
  have resolves := checked.1 duty debt ((NativeDutyDrain.State.frozenCut frozen).trans snapshot)
  cases h : (r.state m).native.dutyDrain.proposals (issue, old, duty)
  · rw [NativeDutyDrain.State.resolveWithoutProposal fresh h] at resolves
    cases resolves
  · exact ⟨_, rfl⟩

#print axioms conclusionChecksTypedCoverage
#print axioms coveredSnapshotNeedsProposal

/-- The installing compare-and-set writes the first final row and, only
for carry, the actual same-address successor. -/
theorem checkedResolutionWritesExactRows (r : Runner Original) {m issue old : Nat}
    {target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    {duty : NativeDuties.Duty} {record : NativeDutyDrain.Disposition}
    (configured : (r.state m).native.limits = some limits)
    (cutover : CutoverConclusion r m issue (old + 1) .a2 target abort)
    (unwritten : (r.state m).native.dutyDrain.dispositions (issue, old, duty) = none)
    (uninstalled : (r.state m).native.dutyDrain.successors (issue, old, duty) = none)
    (resolved : (r.state m).native.dutyDrain.resolve (timed (r.state m)) issue old duty = some record) :
    DutyFinalAt r m (issue, old, duty) record ∧
      (r.state (m + 1)).native.dutyDrain.successors (issue, old, duty) =
        match record.conclusion with
        | .carry => some ⟨record.debt, if abort then .a2 else target, if abort then old + 2 else old + 1⟩
        | _ => none := by
  have written := conclusionWritesExactDuties r configured cutover
  obtain ⟨final, successor⟩ := NativeDutyDrain.State.concludesTypedDuty
    (owner := if abort then .a2 else target) (installed := if abort then old + 2 else old + 1)
    unwritten uninstalled resolved
  refine ⟨⟨unwritten, ?_⟩, ?_⟩
  · rw [written]
    exact final
  · rw [written]
    exact successor

#print axioms checkedResolutionWritesExactRows

/-- A carry proposal is credited only when a covered switch from the
same drain records the final disposition and installs the same debt. -/
theorem nativeCarrySettlesAtExactConclusion (r : Runner Original) {n fence proposed settled old : Nat}
    {key : EscalationKey} {duty : DutyId} {debt installedDebt : NativeDutyDrain.Debt}
    {target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits} {res : Admission.Reservation}
    (configured : (r.state settled).native.limits = some limits)
    (fenced : DutyFenceAt r key.issue old fence) (later : n ≤ settled) (during : fence < proposed)
    (draining : DutyDrainAt (r.state proposed) key.issue old)
    (selected : r.event proposed = .dutyDrain key.issue old duty.native ⟨debt, .carry⟩)
    (fresh : (r.state proposed).native.dutyDrain.proposals (key.issue, old, duty.native) = none)
    (clock : DutyClock (r.state n) duty = some (debt.since, debt.deadline)) (same : debt.key = key)
    (concludesLater : proposed < settled)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 target abort)
    (unwritten : (r.state settled).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (uninstalled : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (resolution : (r.state settled).native.dutyDrain.resolve (timed (r.state settled)) key.issue old duty.native =
      some ⟨installedDebt, .carry⟩)
    (source : NativeDutyDrain.source (timed (r.state settled)) duty.native = some installedDebt)
    (sameInstalledKey : installedDebt.key = debt.key)
    (sameSince : installedDebt.since = debt.since) (sameDeadline : installedDebt.deadline = debt.deadline)
    (sameNudge : ∀ stamp, debt.nudged = some stamp → installedDebt.nudged = some stamp)
    (installedRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res) :
    DutyModeDispositionAt r n key duty old fence := by
  have edge := r.nativeStepAt proposed _ selected (by intro _ h; cases h)
  obtain ⟨written, _⟩ := carryProposalIsNotInstallation edge rfl
  have installed : DutyInstallAt r key.issue old settled (if abort then .a2 else target)
      (if abort then old + 2 else old + 1) := by
    obtain ⟨_, label, phase, stamp, _⟩ := cutover
    cases abort
    · exact ⟨⟨stamp, target, phase⟩, Or.inl ⟨rfl, label⟩⟩
    · exact ⟨⟨stamp, target, phase⟩, Or.inr ⟨rfl, rfl, label⟩⟩
  obtain ⟨final, successor⟩ := checkedResolutionWritesExactRows r configured cutover unwritten uninstalled resolution
  have installedRow := conclusionReflectsExactRun r configured cutover installedRun
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans source
  exact ⟨fenced, proposed, during, draining, ⟨debt, .carry⟩, selected, same, clock,
    Or.inr ⟨rfl, fresh, written, settled, concludesLater, later, ⟨installedDebt, .carry⟩, final,
      sameInstalledKey.trans same, sameSince, sameDeadline, sameNudge,
      Or.inr ⟨rfl, _, _, installed, successor, sourceAtInstall, installedRow⟩⟩⟩

#print axioms nativeCarrySettlesAtExactConclusion

/-- A historical carry can supply the legacy exit only while the exact
run, reservation and source have not returned to native ownership. -/
theorem historicalLegacyCarryAtExactConclusion (r : Runner Original) (b : Boundary) (boot : Boots r)
    {n fence settled old : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    {snapshot debt : NativeDutyDrain.Debt} {limits : NativeTiming.Limits}
    (configured : (r.state settled).native.limits = some limits)
    (fencedBefore : fence < settled) (settledBefore : settled < n)
    (fenced : IssueFenceAt r key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) key old res)
    (captured : (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot)
    (snapshotKey : snapshot.key = key) (debtKey : debt.key = key)
    (sameSince : debt.since = snapshot.since) (sameDeadline : debt.deadline = snapshot.deadline)
    (keepsNudge : ∀ stamp, snapshot.nudged = some stamp → debt.nudged = some stamp)
    (scope : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false)
    (unwritten : (r.state settled).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (uninstalled : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (resolution : (r.state settled).native.dutyDrain.resolve (timed (r.state settled)) key.issue old duty.native =
      some ⟨debt, .carry⟩)
    (source : NativeDutyDrain.source (timed (r.state settled)) duty.native = some debt)
    (sameLegacyEra : ∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (legacy : LegacyDeciderOwns r n key ∨ LegacyCarriedReverseDrain r b settled n key duty res debt) :
    LegacyCarriedDuty r b n key duty := by
  obtain ⟨final, successor⟩ := checkedResolutionWritesExactRows r configured cutover unwritten uninstalled resolution
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans source
  obtain ⟨preserved, stored, _, since, deadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (settled + 1) n duty debt sourceAtInstall (by omega)
  have clock := dutyClockReadsSource (r.state n) duty
  rw [stored, Option.map_some, since, deadline] at clock
  exact ⟨fence, settled, old, res, snapshot, debt, fencedBefore, settledBefore, fenced, before, captured,
    snapshotKey, debtKey, sameSince, sameDeadline, keepsNudge, scope, cutover, final, successor, sourceAtInstall,
    sameLegacyEra, clock.symm, legacy⟩

#print axioms historicalLegacyCarryAtExactConclusion

/-- A post-fence source without an old proposal or inherited legacy cut
gets no final row or successor under the old fence at installation. -/
theorem conclusionLeavesLateDutyUnrecorded (r : Runner Original) {m issue old : Nat}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    (duty : NativeDuties.Duty) (configured : (r.state m).native.limits = some limits)
    (cutover : CutoverConclusion r m issue (old + 1) owner target abort)
    (noProposal : (r.state m).native.dutyDrain.proposals (issue, old, duty) = none)
    (unwritten : (r.state m).native.dutyDrain.dispositions (issue, old, duty) = none)
    (uninstalled : (r.state m).native.dutyDrain.successors (issue, old, duty) = none)
    (noLegacyCut : (r.state m).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none) :
    (r.state (m + 1)).native.dutyDrain.dispositions (issue, old, duty) = none ∧
    (r.state (m + 1)).native.dutyDrain.successors (issue, old, duty) = none := by
  rw [conclusionWritesExactDuties r configured cutover]
  simp only [NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude,
    true_and, ↓reduceIte, unwritten, uninstalled, Option.orElse]
  cases owner with
  | a2 => simp [NativeDutyDrain.State.resolveWithoutProposal unwritten noProposal]
  | a1 =>
    cases duty with
    | parent id => exact ⟨rfl, rfl⟩
    | refusal id => exact ⟨rfl, rfl⟩
    | work id =>
      constructor
      · change ((r.state m).native.dutyDrain.legacyWorkerCuts (issue, old, .work id)).bind _ = none
        rw [noLegacyCut] <;> rfl
      · change (((r.state m).native.dutyDrain.legacyWorkerCuts (issue, old, .work id)).bind _).bind _ = none
        rw [noLegacyCut] <;> rfl

#print axioms conclusionLeavesLateDutyUnrecorded

/-- The actual quiet A2 drain can propose a still-open frozen debt
without advancing its original clock. The proposal is not discharging
delivery; only the separate covered conclusion can install it. -/
theorem frozenDutyCarryOffered (s : RuleRunner.State) (i old : Nat) (duty : NativeDuties.Duty)
    (before current : NativeDutyDrain.Debt)
    (config : s.native.limits.isSome)
    (live : (s.native.drain.ledger s.fleet i).process ≠ .crashed)
    (quiet : s.native.pendingInput = none)
    (drain : DutyDrainAt s i old)
    (frozen : s.native.dutyDrain.cut s.fleet i .a2 old duty = some before)
    (opened : NativeDutyDrain.eligible s.fleet i duty = some current)
    (sameKey : before.key = current.key) (since : before.since = current.since)
    (deadline : before.deadline = current.deadline)
    (nudge : ∀ stamp, before.nudged = some stamp → current.nudged = some stamp)
    (noProposal : s.native.dutyDrain.proposals (i, old, duty) = none)
    (noDisposition : s.native.dutyDrain.dispositions (i, old, duty) = none) :
    ∃ t, let action := RuleRunner.Event.dutyDrain i old duty ⟨current, .carry⟩
      DutyDispositionSelects i old duty s action ∧ RuleRunner.Step Original s .dispatch action t ∧
        RuleRunner.NativeUrgency.permits Original s action := by
  obtain ⟨epoch, target, phase⟩ := drain
  have allowed : s.dutyDrainMayRecord i old duty ⟨current, .carry⟩ :=
    ⟨config, live, epoch, noDisposition, target, phase,
      Or.inl ⟨noProposal, .carry before current frozen opened ⟨sameKey, since, deadline, nudge⟩⟩⟩
  exact ⟨_, ⟨_, rfl, allowed⟩, .dutyDrain s i old duty _ allowed,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

#print axioms frozenDutyCarryOffered

private theorem transferWritesClock {s t : NativeDrain.State} {f g : TimedFleet.State} {p issue address id}
    (step : NativeDrain.Step s f p (.transfer issue address id) t g) :
    ∃ effect owed, (s.rows issue).effects address = some effect ∧
      (NativeDrain.world f).dispatch.obligations id = none ∧
      (NativeDrain.world g).dispatch.obligations id = some owed ∧
      owed.since = (s.transferTime f owed.key effect).since f.now ∧
      (s.transferTime f owed.key effect).permits owed.deadline := by
  cases step
  expose_names
  let owed : OwedRecord := ⟨x.key issue, (s.transferTime f (x.key issue) effect).since f.now, due⟩
  exact ⟨effect, owed, openRow.1.1, fresh, by simp [NativeDrain.writeObligation, NativeDrain.world, put, owed],
    rfl, clock⟩

/-- Transfer creates the exact inherited source under the old fence
address and preserves the time prescribed by that source's writer. -/
theorem selectedTransferRecordsInheritedClock (r : Runner Original) {limits : NativeTiming.Limits}
    (m issue old id : Nat) (address : NativeDrain.Addr)
    (configured : (r.state m).native.limits = some limits)
    (epoch : ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = old + 1)
    (selected : r.event m = .drain (.transfer issue address id)) :
    ∃ effect owed debt,
      ((r.state m).native.drain.rows issue).effects address = some effect ∧
      (world (r.state m)).dispatch.obligations id = none ∧
      (world (r.state (m + 1))).dispatch.obligations id = some owed ∧
      owed.since = ((r.state m).native.drain.transferTime (timed (r.state m)) owed.key effect).since
        (timed (r.state m)).now ∧
      ((r.state m).native.drain.transferTime (timed (r.state m)) owed.key effect).permits owed.deadline ∧
      NativeDutyDrain.source (timed (r.state (m + 1))) (.work id) = some debt ∧
      (r.state (m + 1)).native.dutyDrain.inherited (issue, old, .work id) = some (address, debt) := by
  have edge := r.nativeStepAt m _ selected (by intro _ h; cases h)
  have uniform : r.policy m = Original := by simp [Runner.policy]
  rw [uniform] at edge
  obtain ⟨effect, owed, stamp, empty, record, since, due⟩ := transferWritesClock edge.drainEffect
  let debt : NativeDutyDrain.Debt :=
    ⟨owed.key, owed.since, owed.deadline, (world (r.state (m + 1))).daemon.nudged id⟩
  have source : NativeDutyDrain.source (timed (r.state (m + 1))) (.work id) = some debt := by
    change ((NativeDrain.world (r.state (m + 1)).fleet).dispatch.obligations id).map _ = _
    rw [record]
    rfl
  have inherited : (r.state (m + 1)).native.dutyDrain.inherited (issue, old, .work id) = some (address, debt) := by
    rw [nativeDrainWritesDutyLedger edge rfl]
    simp [RuleRunner.Rules.afterNativeDutyDrain, configured, epoch, NativeDutyDrain.State.inherit, source, put]
  exact ⟨effect, owed, debt, stamp, empty, record, since, due, source, inherited⟩

#print axioms selectedTransferRecordsInheritedClock

end Engine.V7.Contracts.Proofs.R9ADelivery
