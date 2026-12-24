import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

private theorem originalPrefix (r : Runner Original) (n : Nat) :
    RuleRunner.Path Original (r.state 0) (r.state n) := by
  induction n with
  | zero => exact .initial
  | succ n ih =>
    have step := r.valid n
    change ComposedStep (r.policy n) _ _ _ _ _ _ _ at step
    have policy : r.policy n = Original := by simp [Runner.policy]
    rw [policy] at step
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at step
      exact .next ih step.1
    | some action =>
      rw [tag] at step
      rw [step.2.1.1]
      exact ih

private theorem originalOpaqueStep {r : Runner Original} {n e}
    (label : r.event n = .mode e) :
    RuleRunner.Step Original (r.state n) (r.owner n) (.mode e) (r.state (n + 1)) := by
  have move := r.nativeStepAt n _ label (by intro _ h; cases h)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  exact move

/-- The attached ledger's actual commit uses the Dispatch issue's current
mode epoch, not the epoch that a rejected stale intent carries. -/
theorem originalAttachedCommitUsesEpoch (r : Runner Original) (boot : Boots r) :
    ∀ n effect, r.event n = .mode (.commit effect) → effect.kind ≠ .mergeAuthorization →
    ∃ issue x, (r.state n).modeIssue = some issue ∧ (world (r.state n)).dispatch.issues issue = some x ∧
      effect.epoch = x.modeEpoch ∧ (r.state n).mode.phase = .active effect.mode ∧
      (r.state (n + 1)).mode.receipts effect.id = some effect.epoch := by
  intro n effect seen _
  obtain ⟨mode, initial⟩ := boot.2.1
  have step := originalOpaqueStep seen
  have trace := originalPrefix r n
  have safe := RuleRunner.modeStepSafe initial trace step
  obtain ⟨issue, x, attached, found, epoch, receipt⟩ := RuleRunner.modeCommitUsesIssueEpoch initial trace step
  exact ⟨issue, x, attached, found, epoch, safe.2.1, receipt.trans (congrArg some epoch.symm)⟩

/-- Restart does not let the attached mode complete with an outstanding effect. -/
theorem originalAttachedDrainCovered (r : Runner Original) (boot : Boots r) :
    ∀ n epoch target, r.event n = .mode (.finishSwitch epoch target) →
    ∀ id effect, (r.state n).mode.effects id = some effect → effect.kind ≠ .mergeAuthorization →
    ∃ d, (r.state n).mode.dispositions id = some d ∧ (r.state (n + 1)).mode.dispositions id = some d := by
  intro n epoch target seen id effect queued _
  obtain ⟨mode, initial⟩ := boot.2.1
  exact RuleRunner.modeStepSafe initial (originalPrefix r n) (originalOpaqueStep seen) id effect queued

private theorem attachedDisposeStep {s t : RuleRunner.State} {p id disposition}
    (step : RuleRunner.Step Original s p (.mode (.dispose id disposition)) t) :
    ∃ effect, s.mode.effects id = some effect ∧
      (effect.kind ≠ .mergeAuthorization → s.mode.dispositions id = none ∧
        s.mode.mayDispose effect disposition ∧ t.mode.dispositions id = some disposition) := by
  cases step with
  | mode move _ _ _ =>
    cases move
    exact ⟨_, by assumption, fun _ => ⟨by assumption, by assumption,
      by simp [OpaqueModeDrain.State.recordDisposition, put]⟩⟩

/-- Disposition reads the exact outstanding attachment and writes it once. -/
theorem originalAttachedDisposition (r : Runner Original) :
    ∀ n id disposition, r.event n = .mode (.dispose id disposition) →
      ∃ effect, (r.state n).mode.effects id = some effect ∧
        (effect.kind ≠ .mergeAuthorization → (r.state n).mode.dispositions id = none ∧
          (r.state n).mode.mayDispose effect disposition ∧
          (r.state (n + 1)).mode.dispositions id = some disposition) := by
  exact fun _ _ _ seen => attachedDisposeStep (originalOpaqueStep seen)

#print axioms originalAttachedDisposition
#print axioms originalAttachedCommitUsesEpoch
#print axioms originalAttachedDrainCovered

end Engine.V7.Proofs.R12b
