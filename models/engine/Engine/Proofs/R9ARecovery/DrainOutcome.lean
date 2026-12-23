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

end Engine.V7.Contracts.Proofs.R9ARecovery
