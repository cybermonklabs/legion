import Engine.Proofs.R9.QuietReplay

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private abbrev cancelParent (key : ParentDutyKey) : TimedFleet.Event :=
  .base (.engine (.cancelParentChoice key))

/-- A stale child choice offers the ordinary Dispatch cancellation even
while the parent's own issue is draining. This records the exact parent
key and does not author a new decision for the old mode. -/
theorem staleParentChoiceCancellationOffered (s : RuleRunner.State) (key : ParentDutyKey) (reason : ParentCancellation)
    (received : ((fleet s).engine.owed key).isSome) (stale : ¬ key.current (world s))
    (because : reason.matches key (world s))
    (notApplied : (fleet s).engine.parentEffects key = none)
    (notCancelled : (fleet s).engine.cancelledChoices key = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet) :
    ∃ event t, timedEvent event = some (cancelParent key) ∧ RuleRunner.Step Original s .dispatch event t ∧
      RuleRunner.NativeUrgency.permits Original s event ∧
      (fleet t).engine.cancelledChoices key = some reason := by
  let next := { fleet s with engine := { (fleet s).engine with
    cancelledChoices := put (fleet s).engine.cancelledChoices key (some reason) } }
  let event := cancelParent key
  let after := s.fleet.afterBase (.engine (.cancelParentChoice key)) next
  have actual : TimedFleet.Step s.fleet .dispatch event after :=
    .base _ _ _ _ (.engine _ _ _ _ (.cancelParentChoice _ key reason received stale because notApplied notCancelled)
      trivial trivial) trivial trivial
  have now : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have guard : Original.permitsNativeFleet s event after := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨now, trivial⟩
  have drain : Original.permitsDrainFleet s event after := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ row seen => ⟨row, seen, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro _ ⟨kind, _⟩ impossible
        cases kind <;> cases impossible
  have afterMode : s.keepsMode after := mode
  have recorded : after.fleet.engine.cancelledChoices key = some reason := by
    change put (fleet s).engine.cancelledChoices key (some reason) key = _
    simp [put]
  cases gap : s.gap with
  | none => exact ⟨.fleet event, _, rfl, .fleet s (.native actual) (RuleRunner.State.keepsModeAtOfKeepsMode afterMode)
      gap trivial (Or.inl rfl) guard drain, Or.inr (Or.inl now), recorded⟩
  | some cursor =>
    have route : GapControls.Step .original (cursor.withFleet s.fleet) .dispatch (.fleet event)
        ((cursor.withFleet s.fleet).afterFleet .dispatch after) := .native _ actual (Or.inl (by decide)) (Or.inl trivial)
    have permitted : Original.permitsNativeGap s (.fleet event) after := by
      unfold RuleRunner.Rules.permitsNativeGap
      split <;> first | trivial | exact guard
    have drains : Original.permitsDrainGap s (.fleet event) after := by
      unfold RuleRunner.Rules.permitsDrainGap
      split <;> first | trivial | exact drain
    exact ⟨.gap (.fleet event), _, rfl,
      .gap s gap route (RuleRunner.State.keepsModeAtOfKeepsMode afterMode) (Or.inl rfl) permitted drains,
      Or.inr (Or.inl now), recorded⟩

#print axioms staleParentChoiceCancellationOffered

/-- A recurring legal cancellation request is selected for this exact
parent/child obligation rather than for a different stale child. -/
theorem staleParentChoiceSelectsCancellation (r : Runner Original) (dispatch : DispatchService r)
    (n : Nat) (key : ParentDutyKey)
    (recurs : ∀ j ≥ n, ∃ m ≥ j, ∃ reason : ParentCancellation,
      let s := r.state m
      ((fleet s).engine.owed key).isSome ∧ ¬ key.current (world s) ∧ reason.matches key (world s) ∧
      (fleet s).engine.parentEffects key = none ∧ (fleet s).engine.cancelledChoices key = none ∧
      s.native.pendingInput = none ∧ s.keepsMode s.fleet) :
    ∃ m ≥ n, r.owner m = .dispatch ∧ Seen r m (cancelParent key) := by
  apply dispatch.1 (cancelParent key) trivial n
  intro j lower
  obtain ⟨m, later, reason, owed, stale, because, fresh, uncancelled, quiet, mode⟩ := recurs j lower
  obtain ⟨event, t, selected, edge, urgency, _⟩ := staleParentChoiceCancellationOffered
    (r.state m) key reason owed stale because fresh uncancelled quiet mode
  have pinned : r.policy m = Original := by simp [Runner.policy]
  exact ⟨m, later, event, t, selected, pinned.symm ▸ edge, pinned.symm ▸ urgency⟩

#print axioms staleParentChoiceSelectsCancellation

private theorem cancellationRouting {e : RuleRunner.Event} {key : ParentDutyKey}
    (seen : timedEvent e = some (cancelParent key)) :
    e = .fleet (cancelParent key) ∨ e = .gap (.fleet (cancelParent key)) := by
  cases e <;> try contradiction
  case fleet _ => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap event =>
    cases event <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties event =>
    cases event with
    | delivery duty id => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty attempt => cases duty <;> cases seen
  all_goals cases seen

private theorem cancellationTimedStep {s t : RuleRunner.State} {part event} {key : ParentDutyKey}
    (move : RuleRunner.Step Original s part event t) (seen : timedEvent event = some (cancelParent key)) :
    TimedFleet.Step s.fleet part (cancelParent key) t.fleet := by
  rcases cancellationRouting seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
        first | assumption | cases ‹AdmissionControls.DispatchObservation _ _ _› |
          (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with step | ⟨_, obs⟩
      · exact step
      · cases obs
  · cases move with
    | gap =>
      cases ‹GapControls.Step _ _ _ _ _›
      assumption

private theorem parentCancellationFleetWrite {s t : Fleet.State} {p} {key : ParentDutyKey}
    (move : Fleet.Step s p (.engine (.cancelParentChoice key)) t) :
    ∃ reason : ParentCancellation, reason.matches key s.engine.world ∧ t.engine.cancelledChoices key = some reason := by
  cases move with
  | engine =>
    cases ‹Engine.V7.Step _ _ _ _› with
    | cancelParentChoice _ _ reason _ _ why _ _ =>
      exact ⟨reason, why, by simp [put]⟩

/-- The selected Dispatch cancellation writes the reason for this exact
choice, including when the cancellation is routed through replay. -/
theorem selectedParentCancellationRecordsReason (r : Runner Original) (n : Nat) (key : ParentDutyKey)
    (selected : Seen r n (cancelParent key)) :
    ∃ reason : ParentCancellation, reason.matches key (world (r.state n)) ∧
      (fleet (r.state (n + 1))).engine.cancelledChoices key = some reason := by
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro action wrong
    change timedEvent (r.event n) = some (cancelParent key) at selected
    rw [wrong] at selected
    cases selected)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  exact parentCancellationFleetWrite (TimedFleet.projectsFleet (cancellationTimedStep actual selected))

#print axioms selectedParentCancellationRecordsReason

end Engine.V7.Contracts.Proofs.R9BSilent
