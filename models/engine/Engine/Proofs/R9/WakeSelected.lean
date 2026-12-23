import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeLabel (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait issue)))

private theorem wakeRouting {e : RuleRunner.Event} {issue : IssueId}
    (seen : timedEvent e = some (wakeLabel issue)) :
    e = .fleet (wakeLabel issue) ∨ e = .gap (.fleet (wakeLabel issue)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  all_goals cases seen

private theorem wakeTimed {s t : RuleRunner.State} {p e issue}
    (step : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (wakeLabel issue)) :
    TimedFleet.Step s.fleet p (wakeLabel issue) t.fleet := by
  rcases wakeRouting seen with rfl | rfl
  · cases step with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
        (cases ‹AdmissionControls.DispatchObservation _ _ _›) | (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
      · exact actual
      · cases obs
  · cases step
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem wakeFleet {s t : Fleet.State} {p issue}
    (step : Fleet.Step s p (.engine (.engine (.wakePersonWait issue))) t) :
    p = .daemon ∧
    (∃ ask, s.engine.world.daemon.personWaits issue = some ask ∧
      s.engine.world.dispatch.personAnswers ask = some ()) ∧
    t.engine.world.daemon.personWaits issue = none ∧ t.occupied = s.occupied ∧ t.grantReplies = s.grantReplies := by
  cases step
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  exact ⟨rfl, ⟨_, by assumption, by assumption⟩, by simp [put], rfl, rfl⟩

/-- The selected real wake clears the actual same-ask registration and does
not change either the admitted slot table or the canonical grant replies. -/
theorem selectedWakeFrame (r : Runner Original) (n : Nat) (issue : IssueId) (ask : Nat)
    (seen : Seen r n (wakeLabel issue)) (registered : (world (r.state n)).daemon.personWaits issue = some ask) :
    r.owner n = .daemon ∧ (world (r.state n)).dispatch.personAnswers ask = some () ∧
    (world (r.state (n + 1))).daemon.personWaits issue = none ∧
    (fleet (r.state (n + 1))).occupied = (fleet (r.state n)).occupied ∧
    (fleet (r.state (n + 1))).grantReplies = (fleet (r.state n)).grantReplies := by
  change timedEvent (r.event n) = some (wakeLabel issue) at seen
  have actual := r.nativeStepAt n (r.event n) rfl (by intro a bad; rw [bad] at seen; cases seen)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  obtain ⟨owner, ⟨sameAsk, waiting, answered⟩, cleared, held, replies⟩ :=
    wakeFleet (TimedFleet.projectsFleet (wakeTimed actual seen))
  have same := Option.some.inj (waiting.symm.trans registered)
  subst sameAsk
  exact ⟨owner, answered, cleared, held, replies⟩

#print axioms selectedWakeFrame

end Engine.V7.Contracts.Proofs.R9
