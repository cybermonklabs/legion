import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem worldEndsRunning {s t : World} {p event} (move : Move s p event t)
    (id : SessionId) (key : EscalationKey)
    (running : s.daemon.attempts id = some ⟨key, .architect, .running⟩)
    (ended : t.daemon.attempts id = some ⟨key, .architect, .ended⟩) : event = .attemptEnded id := by
  cases move <;> try solve
    | have same : (some (⟨key, .architect, .running⟩ : Attempt)) =
          some ⟨key, .architect, .ended⟩ := running.symm.trans ended
      cases same
  all_goals
    change put _ _ _ id = _ at ended
    unfold put at ended
    split at ended <;> rename_i same
    · first
      | exact congrArg V6.Event.attemptEnded same.symm
      | have phase := congrArg Attempt.phase (Option.some.inj ended)
        cases phase
    · have clash := running.symm.trans ended
      cases clash

private theorem fleetEndsRunning {s t : Fleet.State} {p event} (step : Fleet.Step s p event t)
    (id : SessionId) (key : EscalationKey)
    (running : s.engine.world.daemon.attempts id = some ⟨key, .architect, .running⟩)
    (ended : t.engine.world.daemon.attempts id = some ⟨key, .architect, .ended⟩) :
    event = .engine (.engine (.attemptEnded id)) ∨ event = .engine (.failedAttempt id) := by
  by_cases touches : fleetTouch id event
  · cases event <;> try contradiction
    cases step with
    | engine _ _ _ _ move _ _ =>
      have ends := worldEndsRunning (Engine.V7.projectsWorldStep move) id key running ended
      cases move <;> try solve | cases ends
      · exact Or.inl (congrArg (fun e => Fleet.Action.engine (.engine e)) ends)
      · exact Or.inr (congrArg (fun i => Fleet.Action.engine (.failedAttempt i)) (V6.Event.attemptEnded.inj ends))
  · have same := TimedFleet.fleetFramesAttempt step touches
    rw [same, running] at ended
    cases ended

/-- A timed step can end an already running architect only through its
actual ordinary end label. A pending-ticket timeout is not such an edge. -/
theorem timedReaderEndHasOrdinaryLabel {s t : TimedFleet.State} {p event}
    (step : TimedFleet.Step s p event t) (id : SessionId) (key : EscalationKey)
    (running : (NativeDrain.world s).daemon.attempts id = some ⟨key, .architect, .running⟩)
    (ended : (NativeDrain.world t).daemon.attempts id = some ⟨key, .architect, .ended⟩) :
    event = .base (.engine (.engine (.attemptEnded id))) := by
  classical
  have move := TimedFleet.projectsFleet step
  rcases fleetEndsRunning move id key running ended with normal | failure
  · cases step <;> try solve | cases normal
    case base => exact congrArg TimedFleet.Event.base normal
    case retire =>
      expose_names
      have identity := V6.Event.attemptEnded.inj (V7.Action.engine.inj (Fleet.Action.engine.inj normal))
      subst id
      have impossible := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans running))
      cases impossible
  · cases step <;> try solve | cases failure
    case base =>
      expose_names
      change e = .engine (.failedAttempt id) at failure
      rw [failure] at allowed
      exact allowed.elim
    case timeout =>
      expose_names
      have identity := V7.Action.failedAttempt.inj (Fleet.Action.engine.inj failure)
      subst id
      have impossible := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans running))
      cases impossible
    case runtimeRefused =>
      expose_names
      have identity := V7.Action.failedAttempt.inj (Fleet.Action.engine.inj failure)
      subst id
      have impossible := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans running))
      cases impossible

#print axioms timedReaderEndHasOrdinaryLabel

end Engine.V7.Contracts.Proofs.R9BSilent
