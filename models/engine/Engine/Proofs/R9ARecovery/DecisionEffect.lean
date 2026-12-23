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
    ∃ d row, t.engine.world.agents.decisions obligation = some d ∧
      t.engine.world.dispatch.workRejections obligation = some ⟨transport, d⟩ ∧
      t.workRequests transport = none ∧ t.workReplies transport = some .preconditionFailed ∧
      t.engine.world.dispatch.issues d.key.issue = some row ∧
      d.key = row.key d.key.issue ∧ row.active ∧ row.stepless = true := by
  cases move
  obtain ⟨d, row, _, rest⟩ := readRejection (‹WorkStep _ _ _ _›)
  exact ⟨d, row, rest⟩

theorem timedReject {s t : TimedFleet.State} {p : Part} {obligation transport : Nat}
    (move : TimedFleet.Step s p (.base (.work (.rejectDecision obligation transport))) t) :
    ∃ d, (NativeDuties.world t).agents.decisions obligation = some d ∧
      (NativeDuties.world t).dispatch.workRejections obligation = some ⟨transport, d⟩ ∧
      t.fleet.workRequests transport = none ∧ t.fleet.workReplies transport = some .preconditionFailed ∧
      t.refusalDuties (.work transport) = some ⟨d.key, s.now + s.startLimit⟩ := by
  cases move
  expose_names
  obtain ⟨d, row, authored, rejection, request, reply, snapshot, key, active, native⟩ :=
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
    simp [snapshot, key, active, native]
  refine ⟨d, ?_, ?_, ?_, ?_, ?_⟩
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
    simp [TimedFleet.State.afterBase, produced, put]

#print axioms timedReject

end Engine.V7.Contracts.Proofs.R9ARecovery
