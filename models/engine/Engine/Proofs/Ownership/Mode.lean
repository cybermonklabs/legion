import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem originalPolicy (r : Runner Original) (n : Nat) : r.policy n = Original := by
  simp [Runner.policy]

private theorem attachedMove {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.mode e) t) :
    OpaqueModeDrain.Step .original s.mode p e t.mode ∧
    ∃ issue, s.modeIssue = some issue ∧ RuleRunner.observeMode s.fleet issue s.mode := by
  cases step
  exact ⟨by assumption, _, by assumption, by assumption⟩

private theorem modeFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (notMode : ∀ event, e ≠ .mode event) :
    t.mode = s.mode := by
  cases step <;> first | rfl | exact (notMode _ rfl).elim

private theorem attachedAt (r : Runner Original) (n : Nat) (e : OpaqueModeDrain.Event)
    (taken : r.event n = .mode e) :
    OpaqueModeDrain.Step .original (r.state n).mode (r.owner n) e (r.state (n+1)).mode ∧
    ∃ issue, (r.state n).modeIssue = some issue ∧
      RuleRunner.observeMode (timed (r.state n)) issue (r.state n).mode := by
  have step := r.nativeStepAt n _ taken (by intro a impossible; cases impossible)
  rw [originalPolicy] at step
  exact attachedMove step

private theorem attachedPath (r : Runner Original) (initial : (r.state 0).mode = OpaqueModeDrain.initial mode)
    (n : Nat) : OpaqueModeDrain.Path .original (OpaqueModeDrain.initial mode) (r.state n).mode := by
  induction n with
  | zero => rw [initial]; exact .initial
  | succ n ih =>
    classical
    by_cases attached : ∃ e, r.event n = .mode e
    · obtain ⟨e, taken⟩ := attached
      exact .next ih (attachedAt r n e taken).1
    · cases tag : r.senderEvent n with
      | some action =>
        have same := ((r.senderMoveAt n action).mp tag).2.1
        rw [same]
        exact ih
      | none =>
        have move := r.valid n
        rw [tag] at move
        have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
          simpa [Runner.policy] using (move.1 : RuleRunner.Step (r.policy n) _ _ _ _)
        rw [modeFrame edge (fun e h => attached ⟨e, h⟩)]
        exact ih

theorem attachedCommitFence (r : Runner Original) (boots : Boots r) (n : Nat)
    (effect : OpaqueModeDrain.Effect) (taken : r.event n = .mode (.commit effect)) :
    ∃ issue x, (r.state n).modeIssue = some issue ∧ (world (r.state n)).dispatch.issues issue = some x ∧
      effect.epoch = x.modeEpoch ∧ (r.state n).mode.phase = .active effect.mode ∧
      (r.state (n+1)).mode.receipts effect.id = some effect.epoch := by
  obtain ⟨mode, initial⟩ := boots.2.1
  obtain ⟨step, issue, attached, x, found, epoch, _⟩ := attachedAt r n _ taken
  have ⟨stamp, phase, receipt⟩ := OpaqueModeDrain.original_step_safe (attachedPath r initial n) step
  exact ⟨issue, x, attached, found, stamp.trans epoch.symm, phase, stamp.symm ▸ receipt⟩

private theorem finishedMode {s t p e m} (step : OpaqueModeDrain.Step .original s p (.finishSwitch e m) t) :
    ∀ id effect, s.effects id = some effect → ∃ d, s.dispositions id = some d ∧ t.dispositions id = some d := by
  cases step with
  | finishSwitch _ _ _ _ _ _ coverage =>
    intro id effect found
    obtain ⟨d, disposed⟩ := (coverage.resolve_right (by intro impossible; cases impossible.1)) id effect found
    exact ⟨d, disposed, disposed⟩

theorem attachedFinishFence (r : Runner Original) (n epoch : Nat) (target : OpaqueModeDrain.Mode)
    (taken : r.event n = .mode (.finishSwitch epoch target)) :
    ∀ id effect, (r.state n).mode.effects id = some effect →
      ∃ d, (r.state n).mode.dispositions id = some d ∧ (r.state (n+1)).mode.dispositions id = some d :=
  finishedMode (attachedAt r n _ taken).1

private theorem disposedMode {s t p id d} (step : OpaqueModeDrain.Step .original s p (.dispose id d) t) :
    ∃ effect, s.effects id = some effect ∧ s.dispositions id = none ∧
      s.mayDispose effect d ∧ t.dispositions id = some d := by
  cases step
  exact ⟨_, by assumption, by assumption, by assumption, by simp [OpaqueModeDrain.State.recordDisposition, put]⟩

theorem attachedDisposition (r : Runner Original) (n id : Nat) (d : OpaqueModeDrain.Disposition)
    (taken : r.event n = .mode (.dispose id d)) :
    ∃ effect, (r.state n).mode.effects id = some effect ∧ (r.state n).mode.dispositions id = none ∧
      (r.state n).mode.mayDispose effect d ∧ (r.state (n+1)).mode.dispositions id = some d :=
  disposedMode (attachedAt r n _ taken).1

theorem capturedModeFence (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (effect : OpaqueModeDrain.Effect) (configured : (r.state n).native.limits.isSome = true)
    (receipt : (project r input).effectAt n issue effect) :
    ∃ x, (world (r.state n)).dispatch.issues issue = some x ∧
      ((project r input).modeLedger n issue).effects (effect.kind, effect.id) = some effect ∧
      effect.epoch = x.modeEpoch ∧ ((project r input).modeLedger n issue).phase = .active effect.mode ∧
      ((project r input).modeLedger (n+1) issue).receipts (effect.kind, effect.id) = some effect.epoch := by
  have exactReceipt : CapturedModeCommit r n issue effect := by simpa [project, configured] using receipt
  obtain ⟨⟨event, edge, captured⟩, queued, _, written⟩ := exactReceipt
  have valid := r.nativeStepAt n _ rfl (by intro a label; rw [label] at edge; cases edge)
  rw [originalPolicy] at valid
  have permits := (valid.captureEdge configured edge).1
  obtain ⟨x, found, active, _, _, _⟩ := (permits.2.2 issue (NativeDrain.address effect) captured).1 effect queued
  have read := active.resolve_right (by intro impossible; cases impossible)
  have still : (r.state (n+1)).native.limits.isSome = true := by rw [valid.keepsLimits]; exact configured
  refine ⟨x, found, ?_, read.2.2.2.1.symm, ?_, ?_⟩
  · simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger, NativeDrain.address] using queued
  · simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using read.2.1
  · simpa [project, ProjectedModeLedger, still, NativeDrain.State.ledger, NativeDrain.address] using written

theorem nativeFinishFence (r : Runner Original) (input : InputTrace) (n issue epoch : Nat)
    (mode : OpaqueModeDrain.Mode) (configured : (r.state n).native.limits.isSome = true)
    (taken : r.event n = .drain (.finishSwitch issue epoch mode)) :
    ∀ addr effect, ((project r input).modeLedger n issue).effects addr = some effect →
      ∃ d, ((project r input).modeLedger n issue).nativeDispositions addr = some d ∧
        ((project r input).modeLedger (n+1) issue).nativeDispositions addr = some d := by
  have native := r.nativeStepAt n _ taken (by intro a bad; cases bad)
  obtain ⟨_, covered, unchanged, _, _⟩ := native.drainEffect.finishCovered
  have remains : (r.state (n+1)).native.limits.isSome = true := by rw [native.keepsLimits]; exact configured
  intro addr effect found
  have queued : ((r.state n).native.drain.rows issue).effects addr = some effect := by
    simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using found
  obtain ⟨d, disposed⟩ := covered addr effect queued
  change ((r.state n).native.drain.rows issue).dispositions addr = some d at disposed
  exact ⟨d, by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using disposed,
    by simpa [project, ProjectedModeLedger, remains, NativeDrain.State.ledger, unchanged] using disposed⟩

#print axioms attachedCommitFence
#print axioms attachedFinishFence
#print axioms attachedDisposition
#print axioms capturedModeFence
#print axioms nativeFinishFence

end Engine.V7.Contracts.Ownership
