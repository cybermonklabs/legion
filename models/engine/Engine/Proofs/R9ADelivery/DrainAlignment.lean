import Engine.Proofs.R9ADelivery.DrainOrigin
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem nativeFenceRow {s t : NativeDrain.State} {f g : TimedFleet.State} {p issue target}
    (step : NativeDrain.Step s f p (.fence issue target) t g) :
    ∃ row, (NativeDrain.world g).dispatch.issues issue = some row ∧ row.modeEpoch = (t.ledger g issue).epoch := by
  cases step
  expose_names
  refine ⟨{x with modeEpoch := x.modeEpoch + 1, stepless := decide (old = .a2)}, ?_, ?_⟩
  · simp [NativeDrain.reflect, NativeDrain.world, put]
  · simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]

private theorem attachedFenceRow {rules : Rules} {s t : RuleRunner.State} {p issue target limits}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (attach : s.modeIssue = some issue) (cfg : s.native.limits = some limits) :
    ∃ row, (world t).dispatch.issues issue = some row ∧
      row.modeEpoch = (t.native.drain.ledger t.fleet issue).epoch := by
  cases step
  expose_names
  have exactIssue := Option.some.inj (bound.symm.trans attach)
  subst issue
  obtain ⟨row, known, _, _⟩ := observes
  refine ⟨{row with modeEpoch := t.epoch, stepless := RuleRunner.modeIsA2 t}, ?_, ?_⟩
  · change put (world s).dispatch.issues issue_1 ((world s).dispatch.issues issue_1 |>.map _) issue_1 = _
    simp [known, put]
  · simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
      NativeDrain.State.ledger, NativeDrain.State.setControl, cfg, put]

private theorem fenceWritesAlignedRow (r : Runner Original) {n i old : Nat} {owner target : OpaqueModeDrain.Mode}
    {limits : Limits} (cfg : (r.state n).native.limits = some limits) (fence : IssueFenceAt r i old n owner target) :
    ∃ row, (world (r.state (n + 1))).dispatch.issues i = some row ∧
      row.modeEpoch = ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) i).epoch := by
  rcases fence.2.2 with native | ⟨attach, selected⟩
  · exact nativeFenceRow (r.nativeStepAt n _ native (by intro _ h; cases h)).drainEffect
  · exact attachedFenceRow (r.nativeStepAt n _ selected (by intro _ h; cases h)) attach cfg

private theorem nativeConclusionMovesToActive {s t : NativeDrain.State} {f g : TimedFleet.State} {p event i}
    (step : NativeDrain.Step s f p event t g)
    (selected : (∃ generation target, event = .finishSwitch i generation target) ∨
      ∃ generation, event = .abortSwitch i generation) :
    ∃ owner, (t.ledger g i).phase = .active owner := by
  rcases selected with ⟨_, target, rfl⟩ | ⟨_, rfl⟩
  · cases step
    exact ⟨target, by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]⟩
  · cases step
    expose_names
    exact ⟨old, by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]⟩

private theorem attachedConclusionMovesToActive {rules : Rules} {s t : RuleRunner.State} {p event i limits}
    (step : RuleRunner.Step rules s p (.mode event) t) (attach : s.modeIssue = some i)
    (cfg : s.native.limits = some limits)
    (selected : (∃ generation target, event = .finishSwitch generation target) ∨
      ∃ generation, event = .abortSwitch generation) :
    ∃ owner, (t.native.drain.ledger t.fleet i).phase = .active owner := by
  cases step
  expose_names
  have exactIssue := Option.some.inj (bound.symm.trans attach)
  subst i
  rcases selected with ⟨_, target, rfl⟩ | ⟨_, rfl⟩
  · cases move
    exact ⟨target, by simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
      NativeDrain.State.switchAttachedGrantsKeepsControl, NativeDrain.mirrorsControl, NativeDrain.State.ledger,
      NativeDrain.State.setControl, cfg, put]⟩
  · cases move
    expose_names
    exact ⟨old, by simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
      NativeDrain.State.switchAttachedGrantsKeepsControl, NativeDrain.mirrorsControl, NativeDrain.State.ledger,
      NativeDrain.State.setControl, cfg, put]⟩

theorem conclusionMovesToActive (r : Runner Original) {n i generation : Nat} {limits : Limits}
    (cfg : (r.state n).native.limits = some limits)
    (picked : Ownership.Concludes (r.state n) (r.event n) i generation) :
    ∃ owner, ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) i).phase = .active owner := by
  rcases picked with ⟨_, _, e, _⟩ | ⟨_, e, _⟩ | ⟨attach, ⟨_, _, e, _⟩ | ⟨_, e, _⟩⟩
  · exact nativeConclusionMovesToActive (r.nativeStepAt n _ e (by intro _ h; cases h)).drainEffect
      (Or.inl ⟨_, _, rfl⟩)
  · exact nativeConclusionMovesToActive (r.nativeStepAt n _ e (by intro _ h; cases h)).drainEffect
      (Or.inr ⟨_, rfl⟩)
  · exact attachedConclusionMovesToActive (r.nativeStepAt n _ e (by intro _ h; cases h)) attach cfg
      (Or.inl ⟨_, _, rfl⟩)
  · exact attachedConclusionMovesToActive (r.nativeStepAt n _ e (by intro _ h; cases h)) attach cfg
      (Or.inr ⟨_, rfl⟩)

/-- The draining ledger does not borrow its epoch from a different run
or mode while the actual Dispatch issue row remains in this drain. -/
theorem drainingUsesIssueEpoch (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i : Nat) :
    ∀ old target, IssueDrainPhase (r.state n) i old target →
    ∃ row, (world (r.state n)).dispatch.issues i = some row ∧
      row.modeEpoch = ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch := by
  induction n with
  | zero =>
    intro old target phase
    obtain ⟨_, _, _, empty⟩ := boot.1
    unfold IssueDrainPhase at phase
    rw [boot.2.2.2.2.2, empty] at phase
    cases phase
  | succ n ih =>
    intro old target post
    have cfg := (r.configurationIsImmutable n).trans config
    cases prior : ((r.state n).native.drain.ledger (timed (r.state n)) i).phase with
    | active owner =>
      obtain ⟨selected, _⟩ := activeEntersDrainAt r config n i owner old target prior post
      exact fenceWritesAlignedRow r cfg selected
    | draining former aim =>
      obtain ⟨row, found, aligned⟩ := ih former aim prior
      have noActive (owner : OpaqueModeDrain.Mode) :
          ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) i).phase ≠ .active owner := by
        intro active
        exact OpaqueModeDrain.Phase.noConfusion (post.symm.trans active)
      have epoch := (nonactiveEdgeKeepsDraining r config n i prior noActive).2
      rcases Ownership.runPhaseMove r n i cfg with stable | ⟨_, _, _, _, matched⟩ | ⟨generation, picked⟩
      · obtain ⟨next, nextAt, _⟩ := R9.issueModeEpochNeverBackwards r limits config n i row found (n + 1) (Nat.le_succ _)
        exact ⟨next, nextAt, (stable.1 row next found nextAt).1.symm.trans (aligned.trans epoch.symm)⟩
      · exact matched
      · obtain ⟨owner, active⟩ := conclusionMovesToActive r cfg picked
        exact (noActive owner active).elim

#print axioms conclusionMovesToActive
#print axioms drainingUsesIssueEpoch

end Engine.V7.Contracts.Proofs.R9ADelivery
