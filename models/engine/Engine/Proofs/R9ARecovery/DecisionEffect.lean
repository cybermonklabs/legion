import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem readRejection {s t : WorkState} {p : Part} {obligation transport : Nat}
    (move : WorkStep s p (.rejectDecision obligation transport) t) :
    ∃ d row, s.engine.world.agents.decisions obligation = some d ∧
      t.engine.world.agents.decisions obligation = some d ∧
      t.engine.world.dispatch.workRejections obligation = some ⟨transport, d⟩ ∧
      t.requests transport = none ∧ t.replies transport = some .preconditionFailed ∧
      t.engine.world.dispatch.issues d.key.issue = some row ∧
      d.key = row.key d.key.issue ∧ row.active ∧ row.stepless = true := by
  cases move
  rename_i d allowed fresh _
  obtain ⟨⟨_, row, _, _, found, key, active, native, _⟩, authored, _⟩ := allowed
  exact ⟨d, row, authored, authored, by simp [WorkState.rejectDecision, put], fresh,
    by simp [WorkState.rejectDecision, put], found, key, active, native⟩

private theorem fleetReject {s t : Fleet.State} {p : Part} {obligation transport : Nat}
    (move : Fleet.Step s p (.work (.rejectDecision obligation transport)) t) :
    ∃ d row, s.engine.world.agents.decisions obligation = some d ∧ t.engine.world.agents.decisions obligation = some d ∧
      t.engine.world.dispatch.workRejections obligation = some ⟨transport, d⟩ ∧
      t.workRequests transport = none ∧ t.workReplies transport = some .preconditionFailed ∧
      t.engine.world.dispatch.issues d.key.issue = some row ∧
      d.key = row.key d.key.issue ∧ row.active ∧ row.stepless = true := by
  cases move
  obtain ⟨d, row, rest⟩ := readRejection (‹WorkStep _ _ _ _›)
  exact ⟨d, row, rest⟩

theorem timedReject {s t : TimedFleet.State} {p : Part} {obligation transport : Nat}
    (move : TimedFleet.Step s p (.base (.work (.rejectDecision obligation transport))) t) :
    ∃ d, (NativeDuties.world s).agents.decisions obligation = some d ∧
      (NativeDuties.world t).agents.decisions obligation = some d ∧
      (NativeDuties.world t).dispatch.workRejections obligation = some ⟨transport, d⟩ ∧
      t.fleet.workRequests transport = none ∧ t.fleet.workReplies transport = some .preconditionFailed ∧
      t.refusalDuties (.work transport) = some ⟨d.key, s.now + s.startLimit⟩ := by
  cases move
  expose_names
  obtain ⟨d, row, before, authored, rejection, request, reply, snapshot, key, active, native⟩ :=
    fleetReject (‹Fleet.Step _ _ _ _›)
  let event : Fleet.Action := .work (.rejectDecision obligation transport)
  let nextFleet := next
  have exactRejection : nextFleet.engine.world.dispatch.workRejections obligation = some ⟨transport, d⟩ := rejection
  have produced : newRefusal event nextFleet = some (.work transport, d.key) := by
    simp only [event, newRefusal, exactRejection]
    change (match nextFleet.engine.world.dispatch.issues d.key.issue with
      | none => none
      | some x =>
        letI : Decidable x.active := by unfold Issue.active; infer_instance
        if x.key d.key.issue = d.key ∧ x.active ∧ x.stepless = true then some d.key else none
      ).map (fun key => (RefusalAddress.work transport, key)) = some (.work transport, d.key)
    rw [snapshot]
    exact congrArg (Option.map (fun key => (RefusalAddress.work transport, key)))
      (ite_eq_left ⟨key.symm, active, native⟩)
  refine ⟨d, before, ?_, ?_, ?_, ?_, ?_⟩
  · change (s.afterBase event nextFleet).fleet.engine.world.agents.decisions obligation = some d
    rw [afterBaseFleet]
    exact authored
  · change (s.afterBase event nextFleet).fleet.engine.world.dispatch.workRejections obligation = _
    rw [afterBaseFleet]
    exact rejection
  · change (s.afterBase event nextFleet).fleet.workRequests transport = none
    rw [afterBaseFleet]
    exact request
  · change (s.afterBase event nextFleet).fleet.workReplies transport = _
    rw [afterBaseFleet]
    exact reply
  · change (s.afterBase event nextFleet).refusalDuties (.work transport) = _
    rw [TimedFleet.State.afterBase, produced]
    simp [put]

#print axioms timedReject

/-- An exact pending terminal request receives a committed effect or a refusal
with its next duty when its run remains current. No other terminal request
or sender reply serves this action. -/
theorem pendingTerminalIntentHasDisposition {rules : Rules} (r : Runner rules)
    (input : InputTrace) (terminal : r9C r) (n id : Nat) (issue : IssueId)
    (req : TerminalRequest) (authored : (fleet (r.state n)).finalRequests id = some req)
    (pending : (fleet (r.state n)).finalReplies id = none) (scope : req.key.issue = issue) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) n m issue (.terminal id) result := by
  obtain ⟨m, later, seen, saved, waiting, yes, no⟩ := terminal.2 n id req authored pending
  by_cases ready : req.ready (world (r.state m))
  · obtain ⟨reply, committed⟩ := yes ready
    exact ⟨m, later, .committed, req, saved, scope, seen, waiting, reply, committed⟩
  · obtain ⟨reply, _, nextDuty⟩ := no ready
    exact ⟨m, later, .refused, id, req, rfl, authored, scope, saved, waiting, seen, ready, reply, nextDuty⟩

#print axioms pendingTerminalIntentHasDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
