import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def ReleaseEvent : TimedFleet.Event → Prop
  | .finishRelease _ | .send _ | .start .. | .worker .. | .base (.engine (.enqueue _)) => True
  | _ => False

private theorem releaseRoute {s t : RuleRunner.State} {p event e}
    (move : RuleRunner.Step Original s p event t) (seen : timedEvent event = some e)
    (release : ReleaseEvent e) : TimedFleet.Step s.fleet p e t.fleet := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case fleet =>
    subst e
    exact Audit.originalStep (by assumption)
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · assumption
    · cases ‹AdmissionControls.DispatchObservation _ _ _› <;> contradiction
    all_goals contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    subst e
    assumption
  case parent =>
    subst e
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact actual
    · cases observed <;> contradiction
  case acceptReady => subst e; contradiction
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at seen
    subst e
    contradiction
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.timedEvent] at seen
    · cases ‹NativeDuties.Duty› <;> simp at seen
      subst e
      contradiction
    all_goals subst e; contradiction
  case eligibility =>
    simp [RuleRunner.EligibilityVerdict.event] at seen
    subst e
    contradiction
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case dropFinalization => simp [NativeDuties.Event.timedEvent] at seen

private theorem releaseAt (r : Runner Original) (n : Nat) (e : TimedFleet.Event) (seen : Seen r n e)
    (release : ReleaseEvent e) : TimedFleet.Step (timed (r.state n)) (r.owner n) e (timed (r.state (n+1))) := by
  have step := r.nativeStepAt n _ rfl (by
    intro a bad
    unfold Seen at seen
    rw [bad] at seen
    cases seen)
  have plain : r.policy n = Original := by simp [Runner.policy]
  rw [plain] at step
  exact releaseRoute step seen release

private theorem releaseFinishes {s t : TimedFleet.State} {p episode}
    (step : TimedFleet.Step s p (.finishRelease episode) t) :
    s.fleet.release = .active episode ∧ (∃ actor, s.releaseActor = some actor) ∧ t.fleet.release = .ready episode := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  exact ⟨by assumption, ⟨_, by assumption⟩, rfl⟩

private theorem cannotStartDuringRelease {s t : TimedFleet.State} {p e episode}
    (step : TimedFleet.Step s p e t) (paused : s.fleet.release = .active episode)
    (starts : match e with | .send _ | .start .. | .worker .. => True | _ => False) : False := by
  cases step <;> try contradiction
  all_goals
    cases ‹Fleet.Step _ _ _ _›
    have openGate : s.fleet.startsOpen := by
      first | exact (by assumption : s.fleet.startsOpen ∧ _).1 | assumption
    obtain ⟨last, running⟩ := openGate
    cases paused.symm.trans running

theorem releaseSafe (r : Runner Original) : ReleaseSafe r := by
  refine ⟨fun n e seen => releaseFinishes (releaseAt r n _ seen trivial), ?_⟩
  intro n episode paused
  constructor
  · rintro ⟨id, seen⟩
    exact cannotStartDuringRelease (releaseAt r n _ seen trivial) paused trivial
  · rintro ⟨key, id, seen | seen⟩
    all_goals exact cannotStartDuringRelease (releaseAt r n _ seen trivial) paused trivial

private theorem enqueueFrame {s t : TimedFleet.State} {p k}
    (step : TimedFleet.Step s p (.base (.engine (.enqueue k))) t) :
    k.current s.fleet.engine.world ∧
      t.fleet.engine.world.daemon.exhausted = s.fleet.engine.world.daemon.exhausted := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _› <;> exact ⟨by assumption, rfl⟩

theorem routeNotice (r : Runner Original) : RouteNotice r := by
  intro n key owner target notice
  have ⟨current, stable⟩ := enqueueFrame (releaseAt r n _ notice.1 trivial)
  rcases notice.2 with ⟨actor, issue, _, _⟩ | ⟨_, _, fabricated⟩
  · exact ⟨actor, issue, current⟩
  · have sizes := congrArg List.length (stable.symm.trans fabricated)
    simp at sizes

#print axioms routeNotice
#print axioms releaseSafe

end Engine.V7.Contracts.Ownership
