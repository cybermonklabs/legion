import Engine.Proofs.R9ADelivery.InstalledGeneration
import Engine.Proofs.R9.CutoverAttachedFrame

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem finishNativePrestate {d next : NativeDrain.State} {f g : TimedFleet.State} {p issue stamp target}
    (step : NativeDrain.Step d f p (.finishSwitch issue stamp target) next g) :
    ∃ owner, (d.ledger f issue).phase = .draining owner target := by
  cases step
  exact ⟨_, by assumption⟩

private theorem abortNativePrestate {d next : NativeDrain.State} {f g : TimedFleet.State} {p issue stamp}
    (step : NativeDrain.Step d f p (.abortSwitch issue stamp) next g) :
    ∃ owner target, (d.ledger f issue).phase = .draining owner target := by
  cases step
  exact ⟨_, _, by assumption⟩

private theorem finishAttachedPrestate {rules : Rules} {s t : RuleRunner.State} {p issue stamp target limits}
    (step : RuleRunner.Step rules s p (.mode (.finishSwitch stamp target)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue) :
    ∃ owner, (s.native.drain.ledger s.fleet issue).phase = .draining owner target := by
  have agrees := (step.attachedControlAgreesAtPhaseEdge configured attached rfl).1
  cases step
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  exact ⟨_, agrees.trans (by assumption)⟩

private theorem abortAttachedPrestate {rules : Rules} {s t : RuleRunner.State} {p issue stamp limits}
    (step : RuleRunner.Step rules s p (.mode (.abortSwitch stamp)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue) :
    ∃ owner target, (s.native.drain.ledger s.fleet issue).phase = .draining owner target := by
  have agrees := (step.attachedControlAgreesAtPhaseEdge configured attached rfl).1
  cases step
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  exact ⟨_, _, agrees.trans (by assumption)⟩

/-- Read the old drain and its full compare-and-set from the exact earlier
conclusion that certified the observed installed generation. -/
theorem certifiedInstalledControlHasCutover (r : Runner Original) (boot : Boots r)
    {m issue installed : Nat} {mode : Mode} {limits : Limits}
    (configured : (r.state m).native.limits = some limits)
    (actual : Ownership.Conclusion (r.state m) (r.state (m + 1)) (r.owner m) (r.event m) issue installed mode) :
    ∃ epoch owner target abort, CutoverConclusion r m issue epoch owner target abort ∧
      (if abort then epoch + 1 else epoch) = installed ∧ (if abort then owner else target) = mode := by
  have modeOf {epoch : Nat} {owner target : Mode} {abort : Bool}
      (selected : CutoverConclusion r m issue epoch owner target abort) :
      (if abort then owner else target) = mode :=
    OpaqueModeDrain.Phase.active.inj (selected.2.2.2.2.2.1.symm.trans actual.installed.1)
  rcases actual.label with ⟨epoch, target, ran, installedEq⟩ | ⟨epoch, ran, installedEq⟩ |
      ⟨bound, ⟨epoch, target, ran, installedEq⟩ | ⟨epoch, ran, installedEq⟩⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, phase⟩ := finishNativePrestate step.drainEffect
    have selected := R9.nativeSelectedCutoverRecords r boot m issue epoch owner target false actual.owner ran phase
    exact ⟨epoch, owner, target, false, selected, installedEq.symm, modeOf selected⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, target, phase⟩ := abortNativePrestate step.drainEffect
    have selected := R9.nativeSelectedCutoverRecords r boot m issue epoch owner target true actual.owner ran phase
    exact ⟨epoch, owner, target, true, selected, installedEq.symm, modeOf selected⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, phase⟩ := finishAttachedPrestate step configured bound
    have selected := R9.attachedSelectedCutoverRecords r boot m issue epoch owner target false actual.owner
      bound limits configured ran phase
    exact ⟨epoch, owner, target, false, selected, installedEq.symm, modeOf selected⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, target, phase⟩ := abortAttachedPrestate step configured bound
    have selected := R9.attachedSelectedCutoverRecords r boot m issue epoch owner target true actual.owner
      bound limits configured ran phase
    exact ⟨epoch, owner, target, true, selected, installedEq.symm, modeOf selected⟩

/-- A legacy reader is outside native responsibility only after the
covered compare-and-set that actually owns its current run and slot. -/
theorem runningArchitectHasLegacyDecider (r : Runner Original) (b : Boundary) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (id : SessionId)
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (legacyMode : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1) :
    LegacyDeciderOwns r n key ∧ ∃ m < n, ∀ source, m < source → source ≤ n → LegacyDeciderOwns r n key (some source) := by
  obtain ⟨m, earlier, installed, res, actual, era⟩ :=
    runningLegacyArchitectHasInstallingSwitch r b boot configured n key id running current legacyMode
  obtain ⟨stamp, old, target, abort, cutover, exactEpoch, exactOwner⟩ :=
    certifiedInstalledControlHasCutover r boot ((r.configurationIsImmutable m).trans configured) actual
  obtain ⟨⟨⟨row, seen, epoch, mode⟩, _, aligned⟩, ⟨⟨keyRow, visible, sameRun, _⟩, held, belongs⟩⟩ :=
    era n earlier (Nat.le_refl _)
  have same := Option.some.inj (visible.symm.trans seen)
  subst keyRow
  have stepless : row.stepless = false := by
    cases h : row.stepless
    · rfl
    · simp [NativeDrain.issueMode, h] at mode
  refine ⟨⟨row, res, seen, sameRun, stepless, held, belongs, legacyMode, aligned.trans epoch.symm,
    m, earlier, stamp, old, target, abort, cutover, exactOwner, exactEpoch.trans epoch.symm⟩, m, earlier, ?_⟩
  intro source after before
  refine ⟨row, res, seen, sameRun, stepless, held, belongs, legacyMode, aligned.trans epoch.symm,
    m, earlier, stamp, old, target, abort, ⟨cutover, exactOwner, exactEpoch.trans epoch.symm⟩, after, before, ?_⟩
  intro k lower upper
  obtain ⟨⟨_, phase, currentEpoch⟩, same⟩ := era k lower upper
  exact ⟨epoch.symm ▸ same, phase, currentEpoch.trans epoch.symm⟩

#print axioms certifiedInstalledControlHasCutover
#print axioms runningArchitectHasLegacyDecider

end Engine.V7.Contracts.Proofs.R9ADelivery
