import Engine.Proofs.R9BDrain.TerminalFleet

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

private def ClosedTimed (s t : TimedFleet.State) (event : TimedFleet.Event) (key : EscalationKey) : Prop :=
  ∃ id actor epoch authority, event = .base (.terminal (.answer id)) ∧
    s.fleet.finalRequests id = some (.close key actor epoch authority) ∧ s.fleet.finalReplies id = none ∧
    t.fleet.finalReplies id = some .committed ∧ ClosedWorld (NativeDrain.world s) (NativeDrain.world t) key epoch

private theorem timedTerminalOrCurrent {s t : TimedFleet.State} {p e key}
    (step : TimedFleet.Step s p e t) (live : s.current key) :
    t.current key ∨ (p = .dispatch ∧ e ≠ .tick ∧
      (StoppedWorld (NativeDrain.world s) (NativeDrain.world t) key ∨ ClosedTimed s t e key)) := by
  rcases fleetTerminalOrCurrent (TimedFleet.projectsFleet step) live with same | ⟨owner, terminal⟩
  · exact Or.inl same
  · have dispatch : p = .dispatch := by cases e <;> first | exact owner | cases owner
    have noTick : e ≠ .tick := by
      intro tick
      subst e
      cases step
      cases dispatch
    refine Or.inr ⟨dispatch, noTick, ?_⟩
    rcases terminal with stop | ⟨id, actor, epoch, authority, label, facts⟩
    · exact Or.inl stop
    · have actual : e = .base (.terminal (.answer id)) := by
        cases e <;> cases label <;> rfl
      exact Or.inr ⟨id, actor, epoch, authority, actual, facts⟩

def TerminalStepAt (s t : RuleRunner.State) (p : Part) (e : RuleRunner.Event) (key : EscalationKey) : Prop :=
  p = .dispatch ∧ t.keepsMode t.fleet ∧ timedEvent e ≠ none ∧
    (StoppedWorld (world s) (world t) key ∨
      ∃ id actor epoch authority, timedEvent e = some (.base (.terminal (.answer id))) ∧
        (fleet s).finalRequests id = some (.close key actor epoch authority) ∧ (fleet s).finalReplies id = none ∧
        (fleet t).finalReplies id = some .committed ∧ ClosedWorld (world s) (world t) key epoch)

private theorem liftTimed {s t : RuleRunner.State} {p label event key}
    (step : TimedFleet.Step s.fleet p event t.fleet)
    (seen : timedEvent label = some event)
    (mode : event ≠ .tick → t.keepsMode t.fleet)
    (live : s.fleet.current key) : t.fleet.current key ∨ TerminalStepAt s t p label key := by
  rcases timedTerminalOrCurrent step live with same | ⟨owner, noTick, terminal⟩
  · exact Or.inl same
  · refine Or.inr ⟨owner, mode noTick, ?_, ?_⟩
    · rw [seen]
      intro absent
      cases absent
    · rcases terminal with stop | ⟨id, actor, epoch, authority, label, facts⟩
      · exact Or.inl stop
      · exact Or.inr ⟨id, actor, epoch, authority, label ▸ seen, facts⟩

private theorem observedKeepsRun {s t : TimedFleet.State} {e key}
    (move : AdmissionControls.DispatchObservation s e t) (live : s.current key) : t.current key := by
  cases move <;> try exact currentFromSameRows rfl live
  expose_names
  exact currentFromEditedRow found rfl (fun _ => ⟨rfl, Or.inl rfl⟩) live

private theorem readyKeepsRun {s : TimedFleet.State} {id ticket w key}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) (live : s.current key) :
    (NativeTiming.acceptReady s id ticket w).current key := by
  cases move
  unfold NativeTiming.acceptReady
  split <;> exact currentFromSameRows rfl live

private theorem trainKeepsRun {flag state next f g p e key}
    (move : NativeFinalization.StepWith flag state f p e next g) (live : f.current key) : g.current key := by
  cases move <;> try exact currentFromSameRows rfl live
  case select =>
    expose_names
    exact currentFromSameRow found rfl rfl live
  case approve =>
    expose_names
    exact currentFromSameRow found rfl rfl live
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · expose_names
      exact currentFromSameRow found rfl rfl live
    · exact currentFromSameRows rfl live
  case record =>
    unfold NativeFinalization.recordFleet
    split
    · expose_names
      exact currentFromSameRow found rfl rfl live
    · exact currentFromSameRows rfl live

private theorem attachedKeepsRun (f : TimedFleet.State) (issue : IssueId) (next : OpaqueModeDrain.State)
    (old : OpaqueModeDrain.State) (observes : RuleRunner.observeMode f issue old)
    {key} (live : f.current key) : (RuleRunner.reflectMode f issue next).current key := by
  obtain ⟨row, found, _, _⟩ := observes
  change (NativeDrain.world f).dispatch.issues issue = some row at found
  refine currentFromSameRow (row := { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next })
    found ?_ rfl live
  change put (NativeDrain.world f).dispatch.issues issue ((NativeDrain.world f).dispatch.issues issue |>.map _) = _
  rw [found]
  rfl

private theorem drainKeepsRun {s t : NativeDrain.State} {f g p e issue key}
    (move : NativeDrain.Step s f p e t g) (scope : e.cutoverIssue = some issue) (live : f.current key) : g.current key := by
  cases move <;> try exact currentFromSameRows rfl live
  case fleet => cases scope
  case cancelWorkerReservation =>
    expose_names
    cases successor <;> exact currentFromSameRows rfl live
  all_goals
    expose_names
    exact currentFromSameRow found rfl rfl live

private theorem originalStepClassifies {s t : RuleRunner.State} {p e key}
    (move : RuleRunner.Step Original s p e t) (live : s.fleet.current key) :
    t.fleet.current key ∨ TerminalStepAt s t p e key := by
  cases move <;> try exact Or.inl (currentFromSameRows rfl live)
  case fleet =>
    expose_names
    apply liftTimed (Audit.originalStep move) rfl _ live
    intro noTick issue attached
    have mode := keepsMode issue attached
    simpa [RuleRunner.Event.isFleetTick, noTick] using mode
  case mode => exact Or.inl (attachedKeepsRun _ _ _ _ (by assumption) live)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact liftTimed (by assumption) rfl (fun _ => by assumption) live
    | exact Or.inl (observedKeepsRun (by assumption) live)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact Or.inl (currentFromSameRows rfl live) <;> try contradiction
    case endObsolete =>
      have actual := ‹TimedFleet.Step _ _ _ _›
      cases actual
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      exact Or.inl (currentFromSameRows rfl live)
    all_goals
      expose_names
      apply liftTimed (by assumption) rfl _ live
      intro noTick issue attached
      have mode := keepsMode issue attached
      simpa [RuleRunner.Event.isFleetTick, noTick] using mode
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with raw | ⟨_, observation⟩
    · exact liftTimed raw rfl (fun _ => by assumption) live
    · exact Or.inl (observedKeepsRun observation live)
  case acceptReady => exact Or.inl (readyKeepsRun (by assumption) live)
  case recoverReady => exact Or.inl (readyKeepsRun (by assumption) live)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact Or.inl (currentFromSameRows rfl live)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact Or.inl (currentFromSameRows rfl live)
  case drain => exact Or.inl (drainKeepsRun (by assumption) (by assumption) live)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact Or.inl (currentFromSameRows rfl live)
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact Or.inl (currentFromSameRows rfl live)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact Or.inl (trainKeepsRun actual live)
    · exact Or.inl (currentFromSameRows rfl live)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl (currentFromSameRows rfl live)
    case delivery => contradiction
    case check =>
      expose_names
      exact Or.inl (currentFromSameRow found rfl rfl live)
    case finalized =>
      expose_names
      apply Or.inl
      change t.current key
      exact trainKeepsRun recorded live
  case finalization => exact Or.inl (trainKeepsRun (by assumption) live)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · have step := Audit.originalStep publish
      cases step
      cases ‹Fleet.Step _ _ _ _›
      cases ‹Admission.Step _ _ _ _›
      exact Or.inl live
    · exact Or.inl (currentFromSameRows rfl live)

/-- Losing an active run is an actual Dispatch stop (including a cascade) or
an accepted exact close. A sender edge or an observed mode change is neither. -/
theorem terminalOfCurrentLoss (r : Runner Original) (n : Nat) (key : EscalationKey)
    (live : (timed (r.state n)).current key) (lost : ¬ (timed (r.state (n+1))).current key) :
    TerminalStepAt (r.state n) (r.state (n+1)) (r.owner n) (r.event n) key := by
  cases sender : r.senderEvent n with
  | some action =>
    exact (lost (((r.senderMoveAt n action).mp sender).2.1.symm ▸ live)).elim
  | none =>
    have move := r.valid n
    rw [sender] at move
    have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
      by simpa only [Runner.policy, ite_self] using move.1
    exact (originalStepClassifies actual live).resolve_left lost

#print axioms terminalOfCurrentLoss

end Engine.V7.Contracts.Proofs.R9BDrain
