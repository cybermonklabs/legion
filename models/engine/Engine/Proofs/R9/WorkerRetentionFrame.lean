import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem capturedFleetKeepsRetained (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : TimedFleet.Event) : (s.captureFleet before e after).workers.retained = s.workers.retained := by
  change (s.captureWorkerEnd before after e).retained = s.workers.retained
  unfold RuleRunner.NativeState.captureWorkerEnd
  split <;> try rfl
  split <;> try rfl
  unfold RuleRunner.NativeState.captureWorkerEnd.classify
  split <;> try rfl
  split <;> try rfl
  split <;> rfl

private theorem capturedGapKeepsRetained (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : GapControls.Event) : (s.captureGap before e after).workers.retained = s.workers.retained := by
  unfold RuleRunner.NativeState.captureGap
  split <;> try rfl
  split <;> first | rfl | exact capturedFleetKeepsRetained ..

private theorem retainedStepFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (id deadline : Nat) (record : NativeTiming.RetentionRecord)
    (found : s.native.workers.retained (id, deadline) = some record) :
    t.native.workers.retained (id, deadline) = some record := by
  cases step <;> try exact found
  all_goals first
    | (rw [capturedFleetKeepsRetained]; exact found)
    | (rw [capturedGapKeepsRetained]; exact found)
    | skip
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact found
    case retain other next owed stamp seq exactOwed debtOpen architect clock reason nudged running source budget fresh =>
      by_cases same : (id, deadline) = (other, owed.deadline)
      · rw [same, fresh] at found
        cases found
      · simpa only [put, ite_eq_right same] using found

private theorem retainedForever (r : Runner Original) (n id deadline : Nat) (record : NativeTiming.RetentionRecord)
    (seen : (r.state n).native.workers.retained (id, deadline) = some record) :
    ∀ m ≥ n, (r.state m).native.workers.retained (id, deadline) = some record := by
  intro m later
  induction m, later using Nat.le_induction with
  | base => exact seen
  | succ index _ ih =>
    cases sender : r.senderEvent index with
    | none =>
      have actual := r.valid index
      rw [sender] at actual
      have original : r.policy index = Original := by simp [Runner.policy]
      exact retainedStepFrame (original ▸ actual.1) id deadline record ih
    | some action =>
      rw [((r.senderMoveAt index action).mp sender).2.1]
      exact ih

/-- Reflection of a real retain transition: the output record was stored in
its previously empty (obligation, deadline) row, without a fleet write. -/
theorem retentionAt {r : Runner Original} {input : InputTrace} {n id : Nat} {record : NativeTiming.RetentionRecord}
    (logged : (project r input).retained n id = some record) :
    ∃ limits owed nudge seq,
      (r.state n).native.limits = some limits ∧
      (world (r.state n)).dispatch.obligations id = some owed ∧
      (world (r.state n)).dispatch.decided id = none ∧
      (world (r.state n)).currentArchitect owed.key record.architect ∧
      record.deadline = owed.deadline ∧ record.reason ≠ "" ∧
      (world (r.state n)).daemon.nudged id = some nudge ∧
      (world (r.state n)).daemon.attempts record.worker = some ⟨owed.key, .worker, .running⟩ ∧
      (r.state n).native.sessionProvenance id = some (record.worker, seq) ∧
      (r.state n).native.spent record.worker < limits.workerBudget owed.key.issue ∧
      (r.state n).native.workers.retained (id, record.deadline) = none ∧
      (r.state (n + 1)).native.workers.retained (id, record.deadline) = some record ∧
      (r.state (n + 1)).fleet = (r.state n).fleet := by
  change (match r.event n with
    | .workerClock (.retain owed kept) => if id = owed then some kept else none
    | _ => none) = some record at logged
  split at logged
  next owed kept label =>
    split at logged
    next same =>
      subst owed
      have sameRecord := Option.some.inj logged
      subst kept
      have actual := r.nativeStepAt n _ label (by intro a h; cases h)
      cases actual with
      | workerClock limits configured move keeps enabled =>
        obtain ⟨_, rfl, owed, nudge, seq, found, debtOpen, architect, deadline, reason, nudged, live, source,
          budget, fresh, rfl, stored⟩ := move.retainExactly
        exact ⟨limits, owed, nudge, seq, configured, found, debtOpen, architect, deadline, reason,
          nudged, live, source, budget, deadline ▸ fresh, stored, rfl⟩
    next => cases logged
  next => cases logged

/-- Even across mode switches and replay, the exact obligation/deadline
pair cannot be retained twice. This is the recorded transition, not a
uniqueness assumption on the projected journal. -/
theorem sameDeadlineRetainedOnce (r : Runner Original) (input : InputTrace) {n m id : Nat}
    {record other : NativeTiming.RetentionRecord}
    (first : (project r input).retained n id = some record) (second : (project r input).retained m id = some other)
    (deadline : record.deadline = other.deadline) : n = m := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, emptyFirst, writtenFirst, _⟩ := retentionAt first
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, emptySecond, writtenSecond, _⟩ := retentionAt second
  rcases Nat.lt_trichotomy n m with before | same | after
  · have stored := retainedForever r (n + 1) id record.deadline record writtenFirst m (by omega)
    rw [deadline, emptySecond] at stored
    cases stored
  · exact same
  · have stored := retainedForever r (m + 1) id other.deadline other writtenSecond n (by omega)
    rw [← deadline, emptyFirst] at stored
    cases stored

#print axioms retentionAt
#print axioms sameDeadlineRetainedOnce

end Engine.V7.Contracts.Proofs.R9
