import Engine.Proofs.R9A.SendOrigin

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev outbox (s : TimedFleet.State) := s.fleet.engine.world.daemon.runtimeOutbox

private def RuntimeFrame (s t : TimedFleet.State) : Prop :=
  ∀ id ticket, s.starts id = some ticket → outbox s id = some ticket.key → outbox t id = some ticket.key

private theorem sameRuntime {s t : TimedFleet.State} (equal : outbox t = outbox s) : RuntimeFrame s t :=
  fun id _ _ found => (congrFun equal id).trans found

private theorem coreRuntimeFrame {s t : World} {p e id} (move : Move s p e t)
    (unrelated : e ≠ .sendStart id) : t.daemon.runtimeOutbox id = s.daemon.runtimeOutbox id := by
  cases move <;> try rfl
  case sendStart =>
    expose_names
    have other : id ≠ id_1 := fun same => unrelated (congrArg Engine.V6.Event.sendStart same.symm)
    simp [put, other]

private theorem engineRuntimeFrame {s t : Engine.V7.State} {p e id} (step : Engine.V7.Step s p e t)
    (unrelated : e ≠ .engine (.sendStart id)) : t.world.daemon.runtimeOutbox id = s.world.daemon.runtimeOutbox id := by
  cases step <;> try rfl
  case engine => exact coreRuntimeFrame (by assumption) (fun same => unrelated (congrArg Engine.V7.Action.engine same))

private theorem fleetRuntimeFrame {s t : Fleet.State} {p e id} (step : Fleet.Step s p e t)
    (unrelated : e ≠ .engine (.engine (.sendStart id))) : t.engine.world.daemon.runtimeOutbox id = s.engine.world.daemon.runtimeOutbox id := by
  cases step <;> try rfl
  case engine => exact engineRuntimeFrame (by assumption) (fun same => unrelated (congrArg Fleet.Action.engine same))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try rfl
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try rfl
      split <;> try rfl
      split <;> rfl
    case worldEvent => contradiction
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | rfl
    | contradiction
    | exact congrFun (everyWriteUsesFactOwner (by assumption) .runtimeOutbox (by decide : Part.dispatch ≠ .daemon)) id
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | rfl
    | contradiction
    | exact congrFun (everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) .runtimeOutbox
        (by decide : Part.dispatch ≠ .daemon)) id

private theorem coreExactSend {s t : World} {id : SessionId} {ticket : StartClock}
    (move : Move s .daemon (.sendStart id) t) (pending : s.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    t.daemon.runtimeOutbox id = some ticket.key := by
  cases move
  expose_names
  have key := congrArg Attempt.key (Option.some.inj (intent.symm.trans pending))
  simp [put, key]

private theorem timedRuntimeFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) : RuntimeFrame s t := by
  cases step <;> try exact sameRuntime rfl
  case base =>
    expose_names
    intro j issued _ known
    change (s.afterBase e next).fleet.engine.world.daemon.runtimeOutbox j = _
    rw [TimedFleet.afterBaseFleet]
    exact (fleetRuntimeFrame move (fun same => by rw [same] at allowed; cases allowed)).trans known
  case send =>
    expose_names
    intro j issued stored known
    by_cases selected : j = id
    · subst j
      have exactTicket : ticket = issued := Option.some.inj (pending.1.symm.trans stored)
      subst issued
      cases move
      cases ‹Engine.V7.Step _ _ (.engine (.sendStart id)) _›
      exact coreExactSend (by assumption) pending.2.2
    · exact (fleetRuntimeFrame move (fun same => by cases same; exact selected rfl)).trans known
  all_goals
    intro j issued stored known
    exact (fleetRuntimeFrame (by assumption) (by intro impossible; cases impossible)).trans known

private theorem observedRuntimeFrame {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) : RuntimeFrame s t := by
  cases step <;> exact sameRuntime rfl

private theorem finalizationRuntime {flag s t f next p e}
    (step : NativeFinalization.StepWith flag s f p e t next) : outbox next = outbox f := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet; split <;> rfl
  · unfold NativeFinalization.recordFleet; split <;> rfl

private theorem nativeRuntimeFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    RuntimeFrame s.fleet t.fleet := by
  cases move <;> try exact sameRuntime rfl
  case fleet => exact timedRuntimeFrame (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedRuntimeFrame (by assumption)
    | exact observedRuntimeFrame (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact sameRuntime rfl
    | exact timedRuntimeFrame (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedRuntimeFrame actual
    · exact observedRuntimeFrame observed
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact sameRuntime rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact sameRuntime rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact sameRuntime rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact sameRuntime rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact sameRuntime rfl
    | exact timedRuntimeFrame (by assumption)
    | contradiction
    | (expose_names; cases successor <;> exact sameRuntime rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameRuntime rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact sameRuntime rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact sameRuntime (finalizationRuntime actual)
    · exact sameRuntime rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameRuntime rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have frame := finalizationRuntime recorded
      exact sameRuntime frame
  case finalization => exact sameRuntime (finalizationRuntime (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRuntimeFrame (Audit.originalStep (by assumption))
    · exact sameRuntime rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem runtimeAt (r : Runner Original) (n : Nat) : RuntimeFrame (timed (r.state n)) (timed (r.state (n+1))) := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact sameRuntime rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeRuntimeFrame (by simpa only [Runner.policy, ite_self] using valid.1)

/-- The exact sent ticket has its own durable outbox row in every later
sample. Other IDs may send, but cannot overwrite this row. -/
theorem sentTicketHasRuntimeOutbox (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (stored : (timed (r.state n)).starts id = some ticket) (sent : (timed (r.state n)).sent id = some ()) :
    (world (r.state n)).daemon.runtimeOutbox id = some ticket.key := by
  obtain ⟨j, before, known, recorded⟩ := startSendOrigin r boot n id ticket sent stored
  have persists (d : Nat) : (world (r.state (j + 1 + d))).daemon.runtimeOutbox id = some ticket.key := by
    induction d with
    | zero => exact recorded.2.2
    | succ d old =>
      exact runtimeAt r (j + 1 + d) id ticket
        (startTicketPersists r j id ticket known _ (by omega)) old
  obtain ⟨d, eq⟩ := Nat.exists_eq_add_of_le (show j + 1 ≤ n by omega)
  exact eq.symm ▸ persists d

#print axioms sentTicketHasRuntimeOutbox

end Engine.V7.Contracts.Proofs.R9A
