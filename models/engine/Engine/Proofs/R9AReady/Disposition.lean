import Engine.Proofs.R9.GrantHandoverFrames

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

private abbrev disposition (s : NativeDrain.State) (issue id : Nat) :=
  (s.rows issue).dispositions (.executionGrant, id)

private theorem captureKeepsDisposition (s : RuleRunner.State) (after : TimedFleet.State)
    (event : TimedFleet.Event) (issue id : Nat) :
    disposition (s.native.captureFleet s.fleet event after).drain issue id = disposition s.native.drain issue id := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapKeepsDisposition (s : RuleRunner.State) (after : TimedFleet.State)
    (event : GapControls.Event) (issue id : Nat) :
    disposition (s.native.captureGap s.fleet event after).drain issue id = disposition s.native.drain issue id := by
  unfold RuleRunner.NativeState.captureGap
  split
  · cases event <;> first | rfl | exact captureKeepsDisposition _ _ _ _ _
  · rfl

private theorem attachedKeepsDisposition (s : RuleRunner.NativeState) (before : TimedFleet.State)
    (owner issue id : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    disposition (s.afterAttachedMode before owner mode event).drain issue id = disposition s.drain issue id := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact R9.switchAttachedKeepsOtherDisposition _ _ _ _ _ _ _ (by intro _ wrong; cases wrong)
  · rfl

private theorem updateRowKeepsDisposition (s : NativeDrain.State) (owner issue id : Nat) (row : NativeDrain.Rows)
    (same : row.dispositions (.executionGrant, id) = disposition s owner id) :
    disposition (s.setRows owner row) issue id = disposition s issue id := by
  by_cases selected : issue = owner
  · subst issue; simpa [disposition, NativeDrain.State.setRows] using same
  · simp [disposition, NativeDrain.State.setRows, selected]

private theorem activeDrainKeepsDisposition {s t : NativeDrain.State} {before after : TimedFleet.State} {p event}
    (step : NativeDrain.Step s before p event t after) (issue id : Nat) (mode : OpaqueModeDrain.Mode)
    (active : (s.ledger before issue).phase = .active mode) : disposition t issue id = disposition s issue id := by
  have unaffected (owner : Nat) (address : NativeDrain.Addr) (new : OpaqueModeDrain.Disposition)
      (inDrain : NativeDrain.InDrain s before owner) :
      disposition (s.setRows owner ((s.rows owner).dispose address new)) issue id = disposition s issue id := by
    by_cases same : issue = owner
    · subst owner
      obtain ⟨_, old, target, draining⟩ := inDrain
      cases active.symm.trans draining
    · simp [disposition, NativeDrain.State.setRows, same]
  cases step <;> try rfl
  case authorizeStartCancellation => exact updateRowKeepsDisposition _ _ _ _ _ rfl
  case cancelStart =>
    apply updateRowKeepsDisposition
    simp [disposition, NativeDrain.Rows.dispose, put]
  case cancel => exact unaffected _ _ _ (by assumption)
  case complete => exact unaffected _ _ _ (by assumption)
  case transfer =>
    expose_names
    by_cases same : issue = i
    · subst i
      obtain ⟨_, old, target, drainingPhase⟩ := draining
      cases active.symm.trans drainingPhase
    · simp [disposition, NativeDrain.State.setRows, same]
  case finishSwitch => exact R9.handoverKeepsOtherDisposition _ _ _ _ _ _ _ (by intro _ wrong; cases wrong)
  case abortSwitch => exact R9.handoverKeepsOtherDisposition _ _ _ _ _ _ _ (by intro _ wrong; cases wrong)

private theorem activeStepKeepsDisposition {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (issue id : Nat) (mode : OpaqueModeDrain.Mode)
    (active : (s.native.drain.ledger s.fleet issue).phase = .active mode) :
    disposition t.native.drain issue id = disposition s.native.drain issue id := by
  cases step <;> first
  | rfl
  | exact captureKeepsDisposition _ _ _ _ _
  | exact gapKeepsDisposition _ _ _ _ _
  | exact activeDrainKeepsDisposition (by assumption) _ _ _ active
  | exact attachedKeepsDisposition _ _ _ _ _ _ _
  | expose_names; cases event <;> rfl
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- Only the draining decider can write an execution-grant disposition;
transport, reboot, and admission grant handover do not write this address. -/
theorem activeExecutionDispositionUnchanged {rules : Rules} (r : Runner rules) (n issue id : Nat)
    (mode : OpaqueModeDrain.Mode) (active : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active mode) :
    disposition (r.state (n + 1)).native.drain issue id = disposition (r.state n).native.drain issue id := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none => rw [tag] at valid; exact activeStepKeepsDisposition valid.1 issue id mode active
  | some action => exact congrArg (fun s => disposition s.native.drain issue id) ((r.senderMoveAt n action).mp tag).2.1

#print axioms activeExecutionDispositionUnchanged

end Engine.V7.Contracts.Proofs.R9AReady
