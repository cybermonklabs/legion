import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem readCancellation {s t : NativeDrain.State} {f g : TimedFleet.State}
    {p issue address} (step : NativeDrain.Step s f p (.cancel issue address) t g) :
    p = .dispatch ∧ g = f ∧ NativeDrain.InDrain s f issue ∧
      ∃ effect, NativeDrain.Uncommitted s issue address effect ∧
        t = s.setRows issue ((s.rows issue).dispose address .cancelled) := by
  cases step
  exact ⟨rfl, rfl, by assumption, _, by assumption, rfl⟩

private theorem effectOfDispatchCancellation {s t : RuleRunner.State} {rules : Rules} {p : Part}
    (k : EscalationKey) (stamp : OpaqueModeDrain.Effect) (row : Issue)
    (move : RuleRunner.Step rules s p (.drain (.cancel k.issue (NativeDrain.address stamp))) t)
    (known : (world s).dispatch.issues k.issue = some row) (key : row.key k.issue = k)
    (sameEpoch : row.modeEpoch = (s.native.drain.ledger s.fleet k.issue).epoch)
    (effect : (s.native.drain.rows k.issue).effects (NativeDrain.address stamp) = some stamp)
    (old : stamp.epoch < (s.native.drain.ledger s.fleet k.issue).epoch) :
    p = .dispatch ∧ NativeRecoveryDrainRecord s t k stamp .cancelled := by
  obtain ⟨owner, sameFleet, ⟨_, fromMode, targetMode, phase⟩, actual, pending, drain⟩ :=
    readCancellation move.drainEffect
  have exactEffect : stamp = actual := Option.some.inj (effect.symm.trans pending.1.1)
  subst actual
  have afterEpoch : (t.native.drain.ledger t.fleet k.issue).epoch =
      (s.native.drain.ledger s.fleet k.issue).epoch := by rw [sameFleet, drain]; rfl
  have afterPhase : (t.native.drain.ledger t.fleet k.issue).phase =
      (s.native.drain.ledger s.fleet k.issue).phase := by rw [sameFleet, drain]; rfl
  have saved : (t.native.drain.rows k.issue).effects (NativeDrain.address stamp) = some stamp := by
    rw [drain]
    simpa [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put] using effect
  have result : (t.native.drain.rows k.issue).dispositions (NativeDrain.address stamp) = some .cancelled := by
    rw [drain]
    simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]
  exact ⟨owner, row, fromMode, targetMode, known, key, sameEpoch, phase, old, effect, pending.1.2.2.1,
    afterEpoch, afterPhase, saved, result, pending.2⟩
/-- The exact selected Dispatch cancellation creates the authoritative typed
record, with no change to the issue run or the drain generation. -/
theorem cancellationWritesExactDrainRecord {rules : Rules} (r : Runner rules) (n : Nat)
    (k : EscalationKey) (stamp : OpaqueModeDrain.Effect) (row : Issue)
    (selected : r.event n = .drain (.cancel k.issue (NativeDrain.address stamp)))
    (known : (world (r.state n)).dispatch.issues k.issue = some row) (key : row.key k.issue = k)
    (sameEpoch : row.modeEpoch = ((r.state n).native.drain.ledger (timed (r.state n)) k.issue).epoch)
    (effect : ((r.state n).native.drain.rows k.issue).effects (NativeDrain.address stamp) = some stamp)
    (old : stamp.epoch < ((r.state n).native.drain.ledger (timed (r.state n)) k.issue).epoch) :
    NativeRecoveryDrainAt r n k stamp .cancelled := by
  have move := r.nativeStepAt n _ selected (by intro action impossible; cases impossible)
  obtain ⟨owner, recorded⟩ := effectOfDispatchCancellation k stamp row move known key sameEpoch effect old
  exact ⟨Or.inl ⟨owner, selected⟩, recorded⟩

#print axioms cancellationWritesExactDrainRecord

/-- A first native cancellation of this exact authored decision discharges
it without inventing a transport reply or a successful decision. -/
theorem cancelledDecisionHasDurableOutcome {rules : Rules} (r : Runner rules) (origin n id : Nat)
    (d : AuthoredDecision) (stamp : OpaqueModeDrain.Effect) (afterOrigin : origin ≤ n)
    (atOrigin : (world (r.state origin)).agents.decisions id = some d)
    (authored : (world (r.state n)).agents.decisions id = some d)
    (address : NativeDrain.address stamp = (.workDecision, id)) (mode : stamp.epoch = d.modeEpoch)
    (source : ((r.state origin).native.drain.rows d.key.issue).effects (.workDecision, id) = some stamp)
    (selected : r.event n = .drain (.cancel d.key.issue (NativeDrain.address stamp)))
    (settled : NativeRecoveryDrainAt r n d.key stamp .cancelled) :
    WorkDecisionDrainedBy r (n+1) id d := by
  have move := r.nativeStepAt n _ selected (by intro action impossible; cases impossible)
  obtain ⟨_, fleetEq, _⟩ := readCancellation move.drainEffect
  have persisted : (world (r.state (n+1))).agents.decisions id = some d :=
    (congrArg (fun (f : TimedFleet.State) => (NativeDrain.world f).agents.decisions id) fleetEq).trans authored
  have nextEffect : ((r.state (n+1)).native.drain.rows d.key.issue).effects (.workDecision, id) = some stamp := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, effect, _⟩ := settled.2
    simpa only [NativeDrain.State.ledger, address] using effect
  have nextResult : ((r.state (n+1)).native.drain.rows d.key.issue).dispositions (.workDecision, id) = some .cancelled := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, result, _⟩ := settled.2
    simpa only [NativeDrain.State.ledger, address] using result
  exact ⟨origin, n, stamp, .cancelled, Nat.lt_succ_self _,
    ⟨afterOrigin, atOrigin, authored, address, mode, source, settled, by intro impossible; cases impossible⟩,
    Nat.lt_succ_self _, persisted, nextEffect, nextResult, rfl⟩

#print axioms cancelledDecisionHasDurableOutcome

private theorem readTransfer {s next : NativeDrain.State} {f g : TimedFleet.State}
    {p issue address owed}
    (step : NativeDrain.Step s f p (.transfer issue address owed) next g) :
    p = .dispatch ∧ NativeDrain.InDrain s f issue ∧
    ∃ stamp row due, NativeDrain.Uncommitted s issue address stamp ∧
      (NativeDrain.world f).dispatch.issues issue = some row ∧ owed ≠ stamp.id ∧
      (NativeDrain.world f).dispatch.obligations owed = none ∧
      (s.transferTime f (row.key issue) stamp).permits due ∧
      let clock := s.transferTime f (row.key issue) stamp
      next = s.setRows issue { (s.rows issue).dispose address (.transferred clock.clock) with
        transfers := put (s.rows issue).transfers address (some owed) } ∧
      g = NativeDrain.writeObligation f owed ⟨row.key issue, clock.since f.now, due⟩ := by
  cases step
  exact ⟨rfl, by assumption, _, _, _, by assumption, by assumption, by assumption, by assumption,
    by assumption, rfl, rfl⟩

/-- An actual transfer writes the promised typed successor and preserves both
clock fields. Installation is separate: this does not classify a proposal
as a completed action or guess the later compare-and-set. -/
theorem transferWritesExactDrainRecord {rules : Rules} (r : Runner rules) (n owed : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (row : Issue)
    (label : r.event n = .drain (.transfer key.issue (NativeDrain.address stamp) owed))
    (known : (world (r.state n)).dispatch.issues key.issue = some row)
    (sameKey : row.key key.issue = key)
    (sameEpoch : row.modeEpoch = ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch)
    (source : ((r.state n).native.drain.rows key.issue).effects (NativeDrain.address stamp) = some stamp)
    (old : stamp.epoch < ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch)
    (untransferred : ((r.state n).native.drain.rows key.issue).transfers (NativeDrain.address stamp) = none) :
    NativeRecoveryDrainAt r n key stamp
      (.transferred (((r.state n).native.drain.transferTime (timed (r.state n)) key stamp).clock)) := by
  let s := r.state n
  let t := r.state (n+1)
  let address := NativeDrain.address stamp
  let clock := s.native.drain.transferTime s.fleet key stamp
  have step := r.nativeStepAt n _ label (by intro action impossible; cases impossible)
  obtain ⟨owner, ⟨_, oldMode, target, phase⟩, effect, issueRow, due, pending, found, distinct, fresh,
    permitted, native, payload⟩ := readTransfer step.drainEffect
  have exactEffect : stamp = effect := Option.some.inj (source.symm.trans pending.1.1)
  have exactRow : row = issueRow := Option.some.inj (known.symm.trans found)
  subst effect
  subst issueRow
  rw [sameKey] at permitted native payload
  have pointer : (t.native.drain.rows key.issue).transfers address = some owed := by
    rw [native]
    simp [address, NativeDrain.State.setRows, put]
  have afterEpoch : (t.native.drain.ledger t.fleet key.issue).epoch =
      (s.native.drain.ledger s.fleet key.issue).epoch := by
    rw [native, payload]
    rfl
  have afterPhase : (t.native.drain.ledger t.fleet key.issue).phase =
      (s.native.drain.ledger s.fleet key.issue).phase := by
    rw [native, payload]
    rfl
  have saved : (t.native.drain.rows key.issue).effects address = some stamp := by
    rw [native]
    simpa [address, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put] using source
  have result : (t.native.drain.rows key.issue).dispositions address = some (.transferred clock.clock) := by
    rw [native]
    simp [address, clock, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put] <;> rfl
  refine ⟨⟨owner, owed, label, pointer⟩, row, oldMode, target, known, sameKey, sameEpoch, phase, old,
    source, pending.1.2.2.1, afterEpoch, afterPhase, saved, result, pending.2, rfl,
    owed, ⟨key, clock.since s.fleet.now, due⟩, distinct, untransferred, pointer, fresh, ?_, rfl, rfl, permitted⟩
  change (NativeDrain.world t.fleet).dispatch.obligations owed = _
  rw [payload]
  simp [NativeDrain.writeObligation, NativeDrain.world, clock, put] <;> rfl

#print axioms transferWritesExactDrainRecord

private theorem readCompletion {s next : NativeDrain.State} {f g : TimedFleet.State}
    {p issue address} (step : NativeDrain.Step s f p (.complete issue address) next g) :
    p = .dispatch ∧ g = f ∧ NativeDrain.InDrain s f issue ∧
      ∃ effect receipt, NativeDrain.Open s issue address effect ∧
        (s.rows issue).receipts address = some receipt ∧ receipt < (s.ledger f issue).epoch ∧
        s.mayCompleteStart f issue effect receipt ∧
        next = s.setRows issue ((s.rows issue).dispose address .completed) := by
  cases step
  exact ⟨rfl, rfl, by assumption, _, _, by assumption, by assumption, by assumption, by assumption, rfl⟩

/-- The first actual completion writes the same source's disposition and
retains its earlier native receipt. This does not equate a start send with
the user-visible worker turn. -/
theorem completionWritesExactDrainRecord {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (row : Issue)
    (label : r.event n = .drain (.complete key.issue (NativeDrain.address stamp)))
    (known : (world (r.state n)).dispatch.issues key.issue = some row)
    (sameKey : row.key key.issue = key)
    (sameEpoch : row.modeEpoch = ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch)
    (source : ((r.state n).native.drain.rows key.issue).effects (NativeDrain.address stamp) = some stamp)
    (old : stamp.epoch < ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch) :
    NativeRecoveryDrainAt r n key stamp .completed := by
  let s := r.state n
  let t := r.state (n+1)
  let address := NativeDrain.address stamp
  have step := r.nativeStepAt n _ label (by intro action impossible; cases impossible)
  obtain ⟨owner, fleetEq, ⟨_, oldMode, target, phase⟩, effect, receipt, pending, actual, beforeFence, _, changed⟩ :=
    readCompletion step.drainEffect
  have exactEffect : stamp = effect := Option.some.inj (source.symm.trans pending.1)
  subst effect
  have afterEpoch : (t.native.drain.ledger t.fleet key.issue).epoch =
      (s.native.drain.ledger s.fleet key.issue).epoch := by rw [fleetEq, changed]; rfl
  have afterPhase : (t.native.drain.ledger t.fleet key.issue).phase =
      (s.native.drain.ledger s.fleet key.issue).phase := by rw [fleetEq, changed]; rfl
  have saved : (t.native.drain.rows key.issue).effects address = some stamp := by
    rw [changed]
    simpa [address, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put] using source
  have written : (t.native.drain.rows key.issue).dispositions address = some .completed := by
    rw [changed]
    simp [address, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]
  exact ⟨⟨owner, label⟩, row, oldMode, target, known, sameKey, sameEpoch, phase, old, source,
    pending.2.2.1, afterEpoch, afterPhase, saved, written, receipt, actual, beforeFence⟩

#print axioms completionWritesExactDrainRecord

/-- At the actual completion of a native start, Dispatch read the result
of that exact ticket. A running result also has its own grant receipt. -/
theorem completingStartReadsDurableResult {rules : Rules} (r : Runner rules) (n issue : Nat)
    (stamp : OpaqueModeDrain.Effect) (isStart : stamp.kind = .start)
    (label : r.event n = .drain (.complete issue (NativeDrain.address stamp)))
    (saved : ((r.state n).native.drain.rows issue).effects (NativeDrain.address stamp) = some stamp) :
    (r.state n).native.drain.mayCompleteStart (timed (r.state n)) issue stamp stamp.epoch := by
  have move := r.nativeStepAt n _ label (by intro action impossible; cases impossible)
  obtain ⟨_, _, _, effect, _, pending, _, _, settled, _⟩ := readCompletion move.drainEffect
  have exactEffect := Option.some.inj (saved.symm.trans pending.1)
  subst effect
  obtain ⟨epoch, result⟩ := settled isStart
  exact fun _ => ⟨rfl, result⟩

#print axioms completingStartReadsDurableResult

private theorem inheritAtActualTransfer {s t : RuleRunner.State} {p issue address id limits}
    (move : RuleRunner.Step Original s p (.drain (.transfer issue address id)) t)
    (configured : s.native.limits = some limits) (debt : OwedRecord)
    (recorded : (world t).dispatch.obligations id = some debt) :
    t.native.dutyDrain.inherited (issue, (s.native.drain.ledger s.fleet issue).epoch - 1, .work id) =
      some (address, ⟨debt.key, debt.since, debt.deadline, (world t).daemon.nudged id⟩) := by
  cases move
  expose_names
  have sameIssue : issue = issue_1 := Option.some.inj identified
  subst issue_1
  change (NativeDuties.world fleet).dispatch.obligations id = some debt at recorded
  simp [RuleRunner.Rules.afterNativeDutyDrain, configured, NativeDutyDrain.State.inherit,
    NativeDutyDrain.source, put, recorded]

/-- The transfer's own Dispatch edge installs the source pointer and clock
in its inherited lineage. This alone does not install the target decider. -/
theorem actualTransferRecordsInheritedClock {r : Runner Original} (n issue id : Nat) (address : NativeDrain.Addr)
    (label : r.event n = .drain (.transfer issue address id)) {limits : Limits}
    (configured : (r.state n).native.limits = some limits) (debt : OwedRecord)
    (recorded : (world (r.state (n+1))).dispatch.obligations id = some debt) :
    ((r.state (n+1)).native.dutyDrain).inherited
      (issue, ((r.state n).native.drain.ledger (timed (r.state n)) issue).epoch - 1, .work id) =
      some (address, ⟨debt.key, debt.since, debt.deadline, (world (r.state (n+1))).daemon.nudged id⟩) := by
  have move := r.nativeStepAt n _ label (by intro action impossible; cases impossible)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  exact inheritAtActualTransfer move configured debt recorded

#print axioms actualTransferRecordsInheritedClock

end Engine.V7.Contracts.Proofs.R9ARecovery
