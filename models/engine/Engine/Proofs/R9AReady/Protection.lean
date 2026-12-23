import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

private theorem timedFailureRoute {e : RuleRunner.Event} {id : SessionId} {label : TimedFleet.Event}
    (failure : label = .timeout id ∨ label = .runtimeRefused id)
    (seen : timedEvent e = some label) : e = .fleet label ∨ e = .gap (.fleet label) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj seen))
  case acceptReady => rcases failure with rfl | rfl <;> cases seen
  case recoverReady => rcases failure with rfl | rfl <;> cases seen
  case dutyInput duty attempt => cases duty <;> rcases failure with rfl | rfl <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> rcases failure with rfl | rfl <;> cases seen
    | _ => rcases failure with rfl | rfl <;> cases seen
  case eligibility =>
    rcases failure with rfl | rfl <;> simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem guardedFailure {s t : RuleRunner.State} {p e id limits label}
    (cfg : s.native.limits = some limits) (step : RuleRunner.Step Original s p e t)
    (failure : label = .timeout id ∨ label = .runtimeRefused id)
    (seen : timedEvent e = some label) : ¬ s.protectedReady id := by
  have guard : Original.permitsNativeFleet s label t.fleet := by
    rcases timedFailureRoute failure seen with rfl | rfl
    · rcases failure with rfl | rfl <;> cases step <;> assumption
    · rcases failure with rfl | rfl <;> cases step <;> expose_names <;>
        simpa only [RuleRunner.Rules.permitsNativeGap, cfg] using native
  rcases failure with rfl | rfl
  · exact (show Original.allowsNormal s.native ∧ s.fleet.sent id = some () ∧ ¬ s.protectedReady id by
      simpa only [RuleRunner.Rules.permitsNativeFleet, cfg] using guard).2.2
  · exact (show Original.allowsNormal s.native ∧ ¬ s.protectedReady id by
      simpa only [RuleRunner.Rules.permitsNativeFleet, cfg] using guard).2

/-- An exact saved frame rules out both first-turn failure paths, and a
sent ticket cannot be expired from the pending-send queue. -/
theorem protectedFrameExcludesFailures (r : Runner Original) (input : InputTrace) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (hasReady : (r.state n).protectedReady id) :
    ¬ Seen r n (.timeout id) ∧ ¬ Seen r n (.runtimeRefused id) ∧ ¬ (project r input).queueExpired n id := by
  have configured := (r.configurationIsImmutable n).trans cfg
  have exclude (label : TimedFleet.Event) (failure : label = .timeout id ∨ label = .runtimeRefused id)
      (seen : Seen r n label) : False := by
    have routed := timedFailureRoute failure seen
    have move := r.nativeStepAt n (r.event n) rfl (by
      intro _ sender
      rw [sender] at routed
      rcases routed with impossible | impossible <;> cases impossible)
    have original : r.policy n = Original := by simp [Runner.policy]
    rw [original] at move
    exact guardedFailure configured move failure seen hasReady
  refine ⟨exclude _ (Or.inl rfl), exclude _ (Or.inr rfl), ?_⟩
  intro expired
  obtain ⟨_, move⟩ := (projectedQueueExpiry r input n id).mp expired
  obtain ⟨_, _, _, unsent, _, _⟩ := move.queueExpiry
  obtain ⟨_, _, valid⟩ := hasReady
  cases unsent.symm.trans valid.2.1

private theorem plainFailureResult {s t : RuleRunner.State} {p id label}
    (step : RuleRunner.Step Original s p (.fleet label) t) (failure : label = .timeout id ∨ label = .runtimeRefused id) :
    t.fleet.results id ≠ none := by
  have recorded {f g : TimedFleet.State} {part action} (actual : TimedFleet.Step f part action g)
      (tag : action = .timeout id ∨ action = .runtimeRefused id) : g.results id ≠ none := by
    rcases tag with rfl | rfl <;> cases actual <;> simp [put]
  cases step with
  | fleet => exact recorded (Audit.originalStep (by assumption)) failure
  | admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact recorded actual failure
    | observed actual => rcases failure with rfl | rfl <;> cases actual
    | _ => contradiction
  | parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact recorded actual failure
    · rcases failure with rfl | rfl <;> cases observed
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

theorem failureRecordsResult (r : Runner Original) (n id : Nat) (label : TimedFleet.Event)
    (failure : label = .timeout id ∨ label = .runtimeRefused id) (seen : Seen r n label) :
    (timed (r.state (n + 1))).results id ≠ none := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  rcases timedFailureRoute failure seen with plain | tracked
  · have step := r.nativeStepAt n _ plain (by intro _ no; cases no)
    rw [policy] at step
    exact plainFailureResult step failure
  · have step := r.nativeStepAt n _ tracked (by intro _ no; cases no)
    rw [policy] at step
    generalize r.state n = before, r.state (n + 1) = after, r.owner n = part at step ⊢
    rcases failure with rfl | rfl <;> cases step <;>
      cases ‹GapControls.Step _ _ _ _ _› <;> cases ‹TimedFleet.Step _ _ _ _› <;> simp [timed, GapControls.State.afterFleet, put]

#print axioms protectedFrameExcludesFailures
#print axioms failureRecordsResult

end Engine.V7.Contracts.Proofs.R9AReady
