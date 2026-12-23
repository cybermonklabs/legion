import Engine.Proofs.R9.TerminalEnable
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def request : TerminalRequest := .stop key (.person 0) 0 0
private abbrev submitted : TimedFleet.Event := .base (.terminal (.submit 2))
private abbrev answered : TimedFleet.Event := .base (.terminal (.answer 2))

private theorem finishedStop {a b : TerminalState} {p : Part}
    (move : TerminalStep a p (.answer 2) b) (saved : a.outbox 2 = some request)
    (ready : request.ready a.engine.world) :
    b.replies 2 = some .committed ∧ TerminalEffect request b.engine.world := by
  cases move with
  | accept =>
    expose_names
    have same := Option.some.inj (saved.symm.trans sent)
    subst req
    exact ⟨by simp [put], terminalEffectOfCommit commit⟩
  | refuse =>
    expose_names
    have same := Option.some.inj (saved.symm.trans sent)
    subst req
    contradiction

/-- From the configured launch boot, create an issue, submit a person's stop,
record its owned stamp, and consume that stamp in the successful answer. -/
theorem bootToRecordedStop (merge : OpaqueMerge.State) :
    ∃ s before after, ∃ edge,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      RuleRunner.Step Original s .agent (.fleet submitted) before ∧
      ((before.native.drain.rows 0).effects (.terminalRequest, 2)).isSome = true ∧
      RuleRunner.Step Original before .dispatch edge after ∧ timedEvent edge = some answered ∧
      (fleet after).finalReplies 2 = some .committed ∧ TerminalEffect request (world after) := by
  let s := RuleRunner.grantLaunchState merge 4
  let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  let nextTerminal : TerminalState := { s.fleet.fleet.terminal with
    outbox := put s.fleet.fleet.finalRequests 2 (some request) }
  let next := s.fleet.afterBase (.terminal (.submit 2)) (s.fleet.fleet.applyTerminal nextTerminal)
  let before := { s with fleet := next, native := s.native.captureFleet s.fleet submitted next }
  have found : (world s).dispatch.issues 0 = some row := rfl
  have origin : request.submittable (world s) :=
    ⟨row, found, rfl, rfl, rfl, by intro _ h; cases h⟩
  have submitStep : TimedFleet.Step s.fleet .agent submitted next :=
    .base s.fleet .agent (.terminal (.submit 2)) (s.fleet.fleet.applyTerminal nextTerminal)
      (.terminal s.fleet.fleet .agent (.submit 2) nextTerminal
        (.submit s.fleet.fleet.terminal 2 request rfl origin) trivial) trivial trivial
  have permit : Original.permitsDrainFleet s submitted next := by
    refine ⟨fun _ x saved => ⟨x, saved, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      change (if decide (2 = id ∧ (fleet s).finalRequests id = none) &&
          (next.fleet.finalRequests id).any (fun q => decide (q.key.issue = i)) then
        ((world s).dispatch.issues i).map (fun x =>
          (⟨id, .terminalRequest, NativeDrain.issueMode x,
            ((next.fleet.finalRequests id).map fun q => match q with
              | .close _ _ epoch _ | .stop _ _ epoch _ => epoch).getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
        else none) = some effect at captured
      by_cases exactId : id = 2
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          have exactEffect : (⟨2, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
            Option.some.inj captured
          subst effect
          exact ⟨rfl, rfl, row, found, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · change (if decide (0 = i) then _ else none) = some effect at captured
          simp [Ne.symm exactIssue] at captured
      · simp [Ne.symm exactId] at captured
    · rintro _ ⟨kind, _⟩ fired
      cases kind <;> cases fired
  have queued : RuleRunner.Step Original s .agent (.fleet submitted) before :=
    .fleet s (.native submitStep) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ permit
  have stamp : ReadyTerminalStamp before 2 request :=
    ⟨⟨2, .terminalRequest, .a2, 0⟩, row, rfl, found, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
      rfl, rfl⟩
  obtain ⟨edge, after, label, finish, _⟩ := terminalHandlerEnabled before 2 request rfl rfl
    (by intro _ h; cases h) rfl (fun _ => stamp)
  have canStop : request.ready (world before) :=
    ⟨row, found, rfl, Or.inl rfl, rfl, rfl, by intro _ h; cases h⟩
  obtain ⟨nextControls, handle, frame⟩ := dispatchTerminalStep finish label
  obtain ⟨receipt, done⟩ := finishedStop handle rfl canStop
  have path : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s :=
    .next (.next (.next (.next .initial (RuleRunner.grantLaunchStep merge 0 (by decide)))
      (RuleRunner.grantLaunchStep merge 1 (by decide))) (RuleRunner.grantLaunchStep merge 2 (by decide)))
      (RuleRunner.grantLaunchStep merge 3 (by decide))
  refine ⟨s, before, after, edge, path, queued, rfl, finish, label, ?_, ?_⟩
  · change after.fleet.fleet.finalReplies 2 = _
    rw [frame, TimedFleet.afterBaseFleet]
    exact receipt
  · change TerminalEffect request after.fleet.fleet.engine.world
    rw [frame, TimedFleet.afterBaseFleet]
    exact done

#print axioms bootToRecordedStop

end Engine.V7.Contracts.Proofs.R9
