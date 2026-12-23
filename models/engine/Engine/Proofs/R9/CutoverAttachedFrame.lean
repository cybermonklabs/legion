import Engine.Proofs.R9.DrainConclusionFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem finishMode {s t : OpaqueModeDrain.State} {p epoch target}
    (step : OpaqueModeDrain.Step Original.mode s p (.finishSwitch epoch target) t) :
    s.epoch = epoch ∧ t.phase = .active target ∧ t.epoch = epoch := by
  cases step
  exact ⟨(by assumption : epoch = s.epoch).symm, rfl, (by assumption : epoch = s.epoch).symm⟩

private theorem abortMode {s t : OpaqueModeDrain.State} {p epoch old target}
    (step : OpaqueModeDrain.Step Original.mode s p (.abortSwitch epoch) t)
    (phase : s.phase = .draining old target) :
    s.epoch = epoch ∧ t.phase = .active old ∧ t.epoch = epoch + 1 := by
  cases step
  expose_names
  have same := (OpaqueModeDrain.Phase.draining.inj (phase.symm.trans draining)).1
  subst old
  exact ⟨current.symm, rfl, congrArg (· + 1) current.symm⟩

private theorem finishAttached {s t : RuleRunner.State} {issue epoch target limits}
    (step : RuleRunner.Step Original s .dispatch (.mode (.finishSwitch epoch target)) t)
    (attached : s.modeIssue = some issue) (configured : s.native.limits = some limits) :
    (s.native.drain.ledger s.fleet issue).epoch = epoch ∧
    s.native.drain.coveredAtSwitch s.fleet issue epoch ∧
    (t.native.drain.ledger t.fleet issue).phase = .active target ∧
    (t.native.drain.ledger t.fleet issue).epoch = epoch ∧
    (fleet t).occupied = (fleet s).occupied ∧ (fleet t).grants = (fleet s).grants ∧
    (fleet t).grantReplies = (fleet s).grantReplies ∧
    t.native.drain.rows = (s.native.drain.handoverGrants s.fleet issue target epoch).rows := by
  have before := step.attachedControlAgreesAtPhaseEdge configured attached rfl
  have after := step.attachedControlAgreesAfterPhaseEdge configured attached rfl
  cases step
  expose_names
  have same := Option.some.inj (attached.symm.trans bound)
  subst issue
  obtain ⟨current, active, installed⟩ := finishMode move
  unfold RuleRunner.Rules.permitsAttachedMode at drain
  rw [configured] at drain
  have covered : s.native.drain.coveredAtSwitch s.fleet issue_1 epoch := by
    rcases drain.1 with yes | ⟨fault, _⟩
    · exact yes
    · cases fault
  refine ⟨before.2.1.trans current, covered, after.1.trans active, after.2.1.trans installed,
    rfl, rfl, rfl, ?_⟩
  simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.switchAttachedGrants,
    NativeDrain.State.followAttached, NativeDrain.mirrorsControl, NativeDrain.State.setControl, installed]

private theorem abortAttached {s t : RuleRunner.State} {issue epoch old target limits}
    (step : RuleRunner.Step Original s .dispatch (.mode (.abortSwitch epoch)) t)
    (attached : s.modeIssue = some issue) (configured : s.native.limits = some limits)
    (phase : (s.native.drain.ledger s.fleet issue).phase = .draining old target) :
    (s.native.drain.ledger s.fleet issue).epoch = epoch ∧
    s.native.drain.coveredAtSwitch s.fleet issue (epoch + 1) ∧
    (t.native.drain.ledger t.fleet issue).phase = .active old ∧
    (t.native.drain.ledger t.fleet issue).epoch = epoch + 1 ∧
    (fleet t).occupied = (fleet s).occupied ∧ (fleet t).grants = (fleet s).grants ∧
    (fleet t).grantReplies = (fleet s).grantReplies ∧
    t.native.drain.rows = (s.native.drain.handoverGrants s.fleet issue old (epoch + 1)).rows := by
  have before := step.attachedControlAgreesAtPhaseEdge configured attached rfl
  have after := step.attachedControlAgreesAfterPhaseEdge configured attached rfl
  cases step
  expose_names
  have same := Option.some.inj (attached.symm.trans bound)
  subst issue
  obtain ⟨current, active, installed⟩ := abortMode move (before.1.symm.trans phase)
  unfold RuleRunner.Rules.permitsAttachedMode at drain
  rw [configured] at drain
  refine ⟨before.2.1.trans current, drain.1, after.1.trans active, after.2.1.trans installed,
    rfl, rfl, rfl, ?_⟩
  simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.switchAttachedGrants,
    NativeDrain.State.followAttached, NativeDrain.mirrorsControl, NativeDrain.State.setControl, active, installed]

/-- The attached mirror writes the same fresh typed stamp and keeps the
same slot as the native path. The actual Dispatch label selects which CAS
occurred; the proof reads the result from that real composed move. -/
theorem attachedSelectedCutoverRecords (r : Runner Original) (boot : Boots r) (m issue epoch : Nat)
    (old target : Mode) (abort : Bool) (owner : r.owner m = .dispatch)
    (bound : (r.state m).modeIssue = some issue)
    (limits : Limits) (configured : (r.state m).native.limits = some limits)
    (selected : r.event m = .mode (if abort then .abortSwitch epoch else .finishSwitch epoch target))
    (phase : ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target) :
    CutoverConclusion r m issue epoch old target abort := by
  have actual := r.nativeStepAt m _ selected (by intro a impossible; cases impossible)
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rw [owner, pinned] at actual
  cases abort
  · obtain ⟨epochEq, covered, active, installed, held, asks, replies, rows⟩ := finishAttached actual bound configured
    exact ⟨owner, Or.inr ⟨bound, selected⟩, phase, epochEq, covered, active, installed, held, asks, replies,
      grantAtConclusion r boot m issue epoch target covered rows⟩
  · obtain ⟨epochEq, covered, active, installed, held, asks, replies, rows⟩ := abortAttached actual bound configured phase
    exact ⟨owner, Or.inr ⟨bound, selected⟩, phase, epochEq, covered, active, installed, held, asks, replies,
      grantAtConclusion r boot m issue (epoch + 1) old covered rows⟩

#print axioms attachedSelectedCutoverRecords

end Engine.V7.Contracts.Proofs.R9
