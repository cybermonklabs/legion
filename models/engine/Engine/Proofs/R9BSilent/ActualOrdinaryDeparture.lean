import Engine.Proofs.R9BSilent.OrdinaryDeparture

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private abbrev endLabel (reader : SessionId) : TimedFleet.Event := .base (.engine (.engine (.attemptEnded reader)))

private theorem ordinaryEndRoute {event : RuleRunner.Event} {reader : SessionId}
    (seen : timedEvent event = some (endLabel reader)) :
    event = .fleet (endLabel reader) ∨ event = .gap (.fleet (endLabel reader)) := by
  cases event <;> try contradiction
  case fleet => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties d =>
    cases d with
    | delivery duty reader => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty reader => cases duty <;> cases seen
  all_goals cases seen

private theorem ordinaryEndTimed {s t : RuleRunner.State} {p event reader}
    (move : RuleRunner.Step Original s p event t) (seen : timedEvent event = some (endLabel reader)) :
    TimedFleet.Step s.fleet p (endLabel reader) t.fleet := by
  rcases ordinaryEndRoute seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
      · exact actual
      · cases obs
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact actual
      | observed obs => cases obs
      | _ => contradiction
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem ordinaryEndKeepsDispatch {s t : Fleet.State} {p reader}
    (move : Fleet.Step s p (.engine (.engine (.attemptEnded reader))) t)
    (key : EscalationKey) (running : s.engine.world.currentArchitect key reader) :
    t.engine.world.dispatch = s.engine.world.dispatch ∧
      t.engine.world.daemon.attempts reader = some ⟨key, .architect, .ended⟩ := by
  cases move
  cases ‹Engine.V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  expose_names
  have same := Option.some.inj (current_1.symm.trans running.2)
  subst a
  exact ⟨rfl, by simp [put]⟩

/-- The selected ordinary ending preserves the issue row and installed
native ownership, and exposes vacancy or the exact registered wait. -/
theorem actualOrdinaryEndKeepsSilentDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (limits : Limits)
    (n : Nat) (config : (r.state n).native.limits = some limits) (id : Nat) (owed : OwedRecord) (reader : SessionId)
    (selected : Seen r n (endLabel reader))
    (running : NativeSilentArchitect (r.state n) owed.key reader)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (pending : (world (r.state n)).dispatch.decided id = none) :
    ReaderDepartsAt (r.state n) (r.state (n+1)) owed.key reader ∧
    (world (r.state (n+1))).daemon.attempts reader = some ⟨owed.key, .architect, .ended⟩ ∧
    (world (r.state (n+1))).dispatch.obligations id = some owed ∧
    (world (r.state (n+1))).dispatch.decided id = none ∧
    (world (r.state (n+1))).daemon.nudged id = (world (r.state n)).daemon.nudged id ∧
    (ArchitectOwed (r.state (n+1)) owed.key ∨ PermittedSilentWait r (project r input) (n+1) owed.key id owed) := by
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro _ sender
    change timedEvent (r.event n) = some (endLabel reader) at selected
    rw [sender] at selected
    cases selected)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  have route := ordinaryEndRoute selected
  have captured : (r.event n).capturedFleet = some (endLabel reader) := by
    rcases route with label | label <;> rw [label] <;> rfl
  have step := ordinaryEndTimed actual selected
  obtain ⟨dispatch, ended⟩ := ordinaryEndKeepsDispatch (TimedFleet.projectsFleet step) owed.key running.1
  change (world (r.state (n+1))).dispatch = (world (r.state n)).dispatch at dispatch
  have writes := (actual.captureEdge (by rw [config]; rfl) captured).2.1
  have control : (r.state (n+1)).native.drain.control = (r.state n).native.drain.control := by
    rw [writes]
    rfl
  have ledger : ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) owed.key.issue).toControl =
      ((r.state n).native.drain.ledger (timed (r.state n)) owed.key.issue).toControl := by
    simp only [timed, NativeDrain.State.ledger]
    change ((r.state (n+1)).native.drain.control owed.key.issue).getD
        (((world (r.state (n+1))).dispatch.issues owed.key.issue).map _ |>.getD _) =
      ((r.state n).native.drain.control owed.key.issue).getD
        (((world (r.state n)).dispatch.issues owed.key.issue).map _ |>.getD _)
    rw [control, dispatch]
  have current := nativeSilentReaderHasCurrentRun r boot n reader owed.key running
  have currentNext : (timed (r.state (n+1))).current owed.key := by
    obtain ⟨row, found, names, active⟩ := current
    exact ⟨row, by rwa [dispatch], names, active⟩
  have nativeNext : RuleRunner.nativeDeciderOwns (r.state (n+1)).native.drain (timed (r.state (n+1))) owed.key := by
    obtain ⟨row, found, names, stepless, active, epoch⟩ := running.2.1
    exact ⟨row, by change (world (r.state (n+1))).dispatch.issues owed.key.issue = some row; rwa [dispatch],
      names, stepless, (congrArg NativeDrain.Control.phase ledger).trans active,
      (congrArg NativeDrain.Control.epoch ledger).trans epoch⟩
  have unhandled : (world (r.state (n+1))).dispatch.decided id = none := by rwa [dispatch]
  have lost : ¬ (world (r.state (n+1))).currentArchitect owed.key reader := by
    intro next
    cases ended.symm.trans next.2
  obtain ⟨sameDebt, nudge, owes⟩ := departureKeepsOriginalSilenceDebt r input boot causal daemon n id owed reader
    (Or.inl selected) running ended stored unhandled currentNext nativeNext
  exact ⟨⟨running.1, lost⟩, ended, sameDebt, unhandled, nudge, owes⟩

#print axioms actualOrdinaryEndKeepsSilentDebt

end Engine.V7.Contracts.Proofs.R9BSilent
