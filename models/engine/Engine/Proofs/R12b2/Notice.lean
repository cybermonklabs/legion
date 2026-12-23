import Engine.Proofs.R12b2.Violations

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet

private theorem coreEnqueue {s t : V7.State} {p key} (step : V7.Step s p (.enqueue key) t) :
    key.current s.world ∧ t.world.daemon.exhausted = s.world.daemon.exhausted := by
  cases step <;> exact ⟨by assumption, rfl⟩

private theorem timedEnqueue {s t : TimedFleet.State} {p key}
    (step : TimedFleet.Step s p (.base (.engine (.enqueue key))) t) :
    key.current s.fleet.engine.world ∧
      t.fleet.engine.world.daemon.exhausted = s.fleet.engine.world.daemon.exhausted := by
  have base : Fleet.Step s.fleet _ (.engine (.enqueue key)) t.fleet := projectsFleet step
  generalize t.fleet = after at base ⊢
  cases base
  exact coreEnqueue (by assumption)

private theorem fleetEnqueue {s t : RuleRunner.State} {p key}
    (step : RuleRunner.Step Original s p (.fleet (.base (.engine (.enqueue key)))) t) :
    key.current (world s) ∧ (world t).daemon.exhausted = (world s).daemon.exhausted := by
  cases step with
  | fleet move _ _ _ _ _ _ => exact timedEnqueue (Audit.originalStep move)
  | admission move _ _ _ _ _ _ =>
    cases move with
    | native actual => exact timedEnqueue actual
    | observed observation => cases observation
  | parent move _ _ _ _ _ =>
    rcases ParentCapacityControls.originalMoves move with actual | ⟨_, observed⟩
    · exact timedEnqueue actual
    · cases observed

private theorem gapEnqueue {s t : RuleRunner.State} {p key}
    (step : RuleRunner.Step Original s p (.gap (.fleet (.base (.engine (.enqueue key))))) t) :
    key.current (world s) ∧ (world t).daemon.exhausted = (world s).daemon.exhausted := by
  cases step with
  | gap _ move _ _ _ _ =>
    cases move
    exact timedEnqueue (by assumption)

private theorem enqueueLabels {event : RuleRunner.Event} {key : ParentDutyKey}
    (seen : timedEvent event = some (.base (.engine (.enqueue key)))) :
    event = .fleet (.base (.engine (.enqueue key))) ∨ event = .gap (.fleet (.base (.engine (.enqueue key)))) := by
  cases event <;> simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen
  case fleet => exact Or.inl (congrArg RuleRunner.Event.fleet seen)
  case gap e =>
    cases e <;> simp [RuleRunner.Event.capturedFleet] at seen
    exact Or.inr (congrArg (RuleRunner.Event.gap ∘ GapControls.Event.fleet) seen)
  case duties e =>
    cases e <;> simp [NativeDuties.Event.timedEvent] at seen
    case delivery d => cases d <;> simp at seen
  case dutyInput d => cases d <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen

theorem originalRouteNotice (r : Runner Original) : RouteNotice r := by
  intro n key recipient target ⟨seen, writes⟩
  have effect : key.current (world (r.state n)) ∧
      (world (r.state (n + 1))).daemon.exhausted = (world (r.state n)).daemon.exhausted := by
    rcases enqueueLabels seen with label | label
    · have step := r.nativeStepAt n _ label (by intro action h; cases h)
      rw [show r.policy n = Original by simp [Runner.policy]] at step
      exact fleetEnqueue step
    · have step := r.nativeStepAt n _ label (by intro action h; cases h)
      rw [show r.policy n = Original by simp [Runner.policy]] at step
      exact gapEnqueue step
  rcases writes with ⟨agent, issue, _, _⟩ | ⟨_, _, exhausted⟩
  · exact ⟨agent, issue, effect.1⟩
  · have impossible := congrArg List.length (effect.2.symm.trans exhausted)
    simp at impossible

#print axioms originalRouteNotice

end Engine.V7.Proofs.R12b2
