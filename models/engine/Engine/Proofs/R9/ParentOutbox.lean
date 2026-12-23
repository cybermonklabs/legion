import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev commitEvent (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.commit key))
private abbrev refuseEvent (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.refuseStaleDuty key))

private inductive ParentHandler : TimedFleet.Event → Prop where
  | commit (key) : ParentHandler (commitEvent key)
  | refuse (key) : ParentHandler (refuseEvent key)

private theorem liftParentAnswer (s : RuleRunner.State) (t : TimedFleet.State) (event : TimedFleet.Event)
    (kind : ParentHandler event) (move : TimedFleet.Step s.fleet .dispatch event t)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode t)
    (rows : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues) :
    ∃ routed after, timedEvent routed = some event ∧ RuleRunner.Step Original s .dispatch routed after ∧
      RuleRunner.NativeUrgency.permits Original s routed ∧ after.fleet = t := by
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have native : Original.permitsNativeFleet s event t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · cases kind <;> exact ⟨normal, trivial⟩
  have drain : Original.permitsDrainFleet s event t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i row found => ⟨row, (congrFun rows i).trans found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨addr, id⟩ effect queued
        cases kind <;> cases addr <;> cases queued
      · rintro i ⟨addr, id⟩ committed
        cases kind <;> cases addr <;> cases committed
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native move) mode.keepsModeAtOfKeepsMode gap
      (by cases kind <;> trivial) (Or.inl rfl) native drain, Or.inr (Or.inl normal), rfl⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .dispatch (.fleet event)
        ((cursor.withFleet s.fleet).afterFleet .dispatch t) :=
      .native _ move (Or.inl (by decide)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet event) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact native
    have drainGap : Original.permitsDrainGap s (.fleet event) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact drain
    exact ⟨.gap (.fleet _), _, rfl, .gap s gap routed mode.keepsModeAtOfKeepsMode (Or.inl rfl)
      nativeGap drainGap, Or.inr (Or.inl normal), rfl⟩

/-- A quiet sample can process the exact durable parent request even if the
owning drain has crashed or the Envoy replay cursor is disconnected. -/
theorem exactParentHandlerEnabled (s : RuleRunner.State) (key : ParentDutyKey) (duty : ParentDuty)
    (pending : (fleet s).engine.pending key = some duty) (fresh : (fleet s).engine.owed key = none)
    (unanswered : (fleet s).engine.refused key = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet) :
    ∃ e t, RuleRunner.Step Original s .dispatch e t ∧ RuleRunner.NativeUrgency.permits Original s e ∧
      ((timedEvent e = some (commitEvent key) ∧ (fleet t).engine.owed key = some duty) ∨
       (timedEvent e = some (refuseEvent key) ∧ (fleet t).engine.refused key = some () ∧
         ¬ key.current (world s))) := by
  by_cases current : key.current (world s)
  · let next := { (fleet s).engine with owed := put (fleet s).engine.owed key (some duty) }
    let t := s.fleet.afterBase (.engine (.commit key)) { (fleet s) with engine := next }
    have move : TimedFleet.Step s.fleet .dispatch (commitEvent key) t :=
      .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ key duty pending current fresh unanswered) trivial trivial)
        trivial trivial
    have keeps : s.keepsMode t := by simpa only [t, TimedFleet.afterBaseFleet] using mode
    obtain ⟨routed, after, event, actual, urgency, frame⟩ := liftParentAnswer s t _ (.commit key) move quiet keeps rfl
    refine ⟨routed, after, actual, urgency, Or.inl ⟨event, ?_⟩⟩
    change after.fleet.fleet.engine.owed key = some duty
    rw [frame, TimedFleet.afterBaseFleet]
    simp [put, next]
  · let next := { (fleet s).engine with refused := put (fleet s).engine.refused key (some ()) }
    let t := s.fleet.afterBase (.engine (.refuseStaleDuty key)) { (fleet s) with engine := next }
    have move : TimedFleet.Step s.fleet .dispatch (refuseEvent key) t :=
      .base _ _ _ _ (.engine _ _ _ _ (.refuseStaleDuty _ key duty pending current fresh unanswered) trivial trivial)
        trivial trivial
    have keeps : s.keepsMode t := by simpa only [t, TimedFleet.afterBaseFleet] using mode
    obtain ⟨routed, after, event, actual, urgency, frame⟩ := liftParentAnswer s t _ (.refuse key) move quiet keeps rfl
    refine ⟨routed, after, actual, urgency, Or.inr ⟨event, ?_, current⟩⟩
    change after.fleet.fleet.engine.refused key = some ()
    rw [frame, TimedFleet.afterBaseFleet]
    simp [put, next]

#print axioms exactParentHandlerEnabled

end Engine.V7.Contracts.Proofs.R9
