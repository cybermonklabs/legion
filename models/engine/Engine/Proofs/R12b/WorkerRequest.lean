import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private theorem workWritePreserves {row authority writer id payload before after req work}
    (wrote : V3.writeWork row authority writer id payload before = some after)
    (present : before req = some work) : after req = some work := by
  by_cases allowed : row.basis.epoch = id.runEpoch ∧ authority = writer ∧ id.report = payload.report
  · cases recorded : before id with
    | none =>
      have update : put before id (some payload) = after := Option.some.inj (by
        simpa [V3.writeWork, allowed, recorded] using wrote)
      subst after
      by_cases same : req = id
      · subst req
        rw [recorded] at present
        cases present
      · simpa [put, same] using present
    | some prior =>
      by_cases same : payload = prior
      · have unchanged : before = after := Option.some.inj (by
          simpa [V3.writeWork, allowed, recorded, same] using wrote)
        subst after
        exact present
      · simp [V3.writeWork, allowed, recorded, same] at wrote
  · simp [V3.writeWork, allowed] at wrote

/-- Later Dispatch commits may add requests but cannot erase the request
that authorized a worker whose first turn is still in flight. -/
theorem originalWorldRetainsWorkerRequest {s t : World} {p action issue req work}
    (step : Move s p action t) (present : s.dispatch.work issue req = some work) :
    t.dispatch.work issue req = some work := by
  cases step <;> try exact present
  case commitWork =>
    expose_names
    by_cases same : issue = owed.key.issue
    · subst issue
      have saved := workWritePreserves check present
      simpa using saved
    · simpa [same] using present

#print axioms originalWorldRetainsWorkerRequest

private theorem grantAnswerRetainsWork (s : Admission.State) (r : Admission.Reservation) :
    (s.answer r).2.dispatch.work = s.world.dispatch.work := by
  unfold Admission.State.answer
  cases s.world.dispatch.issues r.key.issue with
  | none => rfl
  | some x =>
    split
    · split <;> rfl
    · rfl

theorem originalFleetRetainsWorkerRequest {s t : Fleet.State} {p action issue req work}
    (step : Fleet.Step s p action t) (present : s.engine.world.dispatch.work issue req = some work) :
    t.engine.world.dispatch.work issue req = some work := by
  cases step <;> try exact present
  case engine => exact originalWorldRetainsWorkerRequest (V7.projectsWorldStep ‹V7.Step _ _ _ _›) present
  case admission =>
    expose_names
    cases ‹Admission.Step _ _ _ _› <;> try solve
      | exact present
      | exact (show False from allowed).elim
    case answer =>
      expose_names
      change (s.admission.answer r).2.dispatch.work issue req = some work
      rw [grantAnswerRetainsWork]
      exact present
  case work =>
    expose_names
    cases ‹WorkStep _ _ _ _› <;> first
      | exact present
      | exact (show False from allowed).elim
      | exact originalWorldRetainsWorkerRequest ‹Move _ _ _ _› present
  case terminal =>
    expose_names
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact present
      | exact (show False from allowed).elim
      | cases ‹TerminalCommit _ _ _› <;> exact present

#print axioms originalFleetRetainsWorkerRequest

theorem originalTimedRetainsWorkerRequest {s t : TimedFleet.State} {p action issue req work}
    (step : TimedFleet.Step s p action t) (present : s.fleet.engine.world.dispatch.work issue req = some work) :
    t.fleet.engine.world.dispatch.work issue req = some work :=
  originalFleetRetainsWorkerRequest (TimedFleet.projectsFleet step) present

#print axioms originalTimedRetainsWorkerRequest

private def RequestedFor (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : Prop :=
  ∃ req work, (world s).dispatch.work key.issue req = some work ∧
    req.runEpoch = key.epoch ∧ work.worker = id

private theorem fromNative {s : RuleRunner.State} {t : TimedFleet.State} {p key id}
    (native : TimedFleet.Step s.fleet p (.worker key id) t) : RequestedFor s key id := by
  have owner : p = .daemon := by cases native; rfl
  subst p
  exact Audit.workerIntentUsesRequestedWork native

private theorem fromFleet {s t : RuleRunner.State} {p key id}
    (step : RuleRunner.Step Original s p (.fleet (.worker key id)) t) : RequestedFor s key id := by
  cases step with
  | fleet move _ _ _ _ _ _ => exact fromNative (Audit.originalStep move)
  | admission move _ _ _ _ _ _ =>
    cases move with
    | native native => exact fromNative native
    | observed observation => cases observation
  | parent move _ _ _ _ _ =>
    cases move with
    | native native _ => exact fromNative native
    | observed observation => cases observation

private theorem fromGap {s t : RuleRunner.State} {p key id}
    (step : RuleRunner.Step Original s p (.gap (.fleet (.worker key id))) t) : RequestedFor s key id := by
  cases step with
  | gap _ move _ _ _ _ =>
    cases move
    expose_names
    exact fromNative (s := s) actual

attribute [local simp] timedEvent RuleRunner.Event.capturedFleet RuleRunner.EligibilityVerdict.event NativeDuties.Event.timedEvent

/-- An ordinary worker intent carries a committed request for exactly that
issue epoch and attempt. A gap replay executes the same request guard. -/
theorem originalWorkerIntentRequested (r : Runner Original) (n : Nat) (key : EscalationKey) (id : SessionId)
    (seen : Seen r n (.worker key id)) :
    ∃ req work, (world (r.state n)).dispatch.work key.issue req = some work ∧
      req.runEpoch = key.epoch ∧ work.worker = id := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  have step := r.valid n
  change ComposedStep (r.policy n) _ _ _ _ _ _ _ at step
  rw [policy] at step
  cases mailbox : r.senderEvent n with
  | some action =>
    rw [mailbox] at step
    change timedEvent (r.event n) = some (.worker key id) at seen
    rw [step.1] at seen
    cases seen
  | none =>
    rw [mailbox] at step
    have edge := step.1
    change timedEvent (r.event n) = some (.worker key id) at seen
    generalize eq : r.event n = e at edge seen
    cases e <;> try simp at seen
    case fleet event =>
      cases seen
      exact fromFleet edge
    case gap event =>
      cases event <;> try simp at seen
      cases seen
      exact fromGap edge
    case duties event =>
      cases event <;> try simp at seen
      cases ‹NativeDuties.Duty› <;> simp at seen
    case dutyInput duty attempt => cases duty <;> simp at seen

#print axioms originalWorkerIntentRequested

end Engine.V7.Proofs.R12b
