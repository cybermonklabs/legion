import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private inductive ReleaseChecked : TimedFleet.Event → Prop where
  | finish (episode) : ReleaseChecked (.finishRelease episode)
  | send (attempt) : ReleaseChecked (.send attempt)
  | start (key) (attempt) : ReleaseChecked (.start key attempt)
  | worker (key) (attempt) : ReleaseChecked (.worker key attempt)

private theorem checkedLabel {e : RuleRunner.Event} {label : TimedFleet.Event} (kind : ReleaseChecked label)
    (seen : timedEvent e = some label) : e = .fleet label ∨ e = .gap (.fleet label) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun event => RuleRunner.Event.gap (.fleet event)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases kind <;> cases seen
    | _ => cases kind <;> cases seen
  case dutyInput duty attempt => cases duty <;> cases kind <;> cases seen
  all_goals cases kind <;> cases seen

private theorem checkedTimedStep {s t : RuleRunner.State} {p e label}
    (move : RuleRunner.Step Original s p e t) (checked : ReleaseChecked label)
    (seen : timedEvent e = some label) : TimedFleet.Step s.fleet p label t.fleet := by
  rcases checkedLabel checked seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native next => exact next
      | observed => cases checked <;> cases ‹AdmissionControls.DispatchObservation _ _ _›
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with next | ⟨_, next⟩
      · exact next
      · cases checked <;> cases next
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    exact ‹TimedFleet.Step _ _ _ _›

private theorem checkedEdge (r : Runner Original) (n : Nat) {label : TimedFleet.Event}
    (checked : ReleaseChecked label) (seen : Seen r n label) :
    TimedFleet.Step (timed (r.state n)) (r.owner n) label (timed (r.state (n + 1))) := by
  change timedEvent (r.event n) = some label at seen
  have move := r.nativeStepAt n (r.event n) rfl (by
    intro a bad
    rw [bad] at seen
    cases seen)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  exact checkedTimedStep move checked seen

private theorem activeNotOpen {s : Fleet.State} {episode : Nat} (active : s.release = .active episode) :
    ¬ s.startsOpen := by
  unfold Fleet.State.startsOpen
  rw [active]
  rintro ⟨_, impossible⟩
  cases impossible

private theorem finishUsesEpisode {s t : TimedFleet.State} {p episode}
    (step : TimedFleet.Step s p (.finishRelease episode) t) :
    s.fleet.release = .active episode ∧ (∃ actor, s.releaseActor = some actor) ∧
      t.fleet.release = .ready episode := by
  cases step
  expose_names
  cases move
  exact ⟨by assumption, ⟨_, by assumption⟩, rfl⟩

private theorem checkedWhileOpen {s t : TimedFleet.State} {p : Part} {label : TimedFleet.Event}
    (step : TimedFleet.Step s p label t) (opens : (∃ id, label = .send id) ∨
      (∃ key id, label = .start key id ∨ label = .worker key id)) : s.fleet.startsOpen := by
  rcases opens with ⟨id, rfl⟩ | ⟨key, id, rfl | rfl⟩
  · cases step
    cases ‹Fleet.Step _ _ (.engine (.engine (.sendStart id))) _›
    assumption
  · cases step
    cases ‹Fleet.Step _ _ (.engine (.retryArchitect key id)) _›
    obtain ⟨openGate, _⟩ : s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key := by assumption
    exact openGate
  · cases step
    cases ‹Fleet.Step _ _ (.engine (.workerIntent key id)) _›
    obtain ⟨openGate, _⟩ : s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key := by assumption
    exact openGate

/-- Only the held episode can reopen start service, and a release never
creates, queues, or sends a competing launch. -/
theorem releaseSafe (r : Runner Original) : ReleaseSafe r := by
  refine ⟨?_, ?_⟩
  · intro n episode seen
    exact finishUsesEpisode (checkedEdge r n (.finish episode) seen)
  · intro n episode active
    have blocked := activeNotOpen active
    refine ⟨?_, ?_⟩
    · rintro ⟨id, seen⟩
      exact blocked (checkedWhileOpen (checkedEdge r n (.send id) seen) (Or.inl ⟨id, rfl⟩))
    · rintro ⟨key, id, seen | seen⟩
      · exact blocked (checkedWhileOpen (checkedEdge r n (.start key id) seen) (Or.inr ⟨key, id, Or.inl rfl⟩))
      · exact blocked (checkedWhileOpen (checkedEdge r n (.worker key id) seen) (Or.inr ⟨key, id, Or.inr rfl⟩))

#print axioms releaseSafe

end Engine.V7.Contracts.Proofs.R9A
