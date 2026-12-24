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
  dsimp only
  split <;> try rfl
  split <;> try rfl
  split <;> rfl

private theorem capturedGapKeepsRetained (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : GapControls.Event) : (s.captureGap before e after).workers.retained = s.workers.retained := by
  unfold RuleRunner.NativeState.captureGap
  split <;> try rfl
  split <;> first | rfl | exact capturedFleetKeepsRetained ..

private theorem retainedStepFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (query deadline : Nat) (prior : NativeTiming.RetentionRecord)
    (found : s.native.workers.retained (query, deadline) = some prior) :
    t.native.workers.retained (query, deadline) = some prior := by
  cases step <;> try exact found
  all_goals first
    | (rw [capturedFleetKeepsRetained]; exact found)
    | (rw [capturedGapKeepsRetained]; exact found)
    | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> exact found
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact found
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact found
    case retain =>
      expose_names
      by_cases same : (query, deadline) = (id, owed.deadline)
      · rw [same, fresh] at found
        cases found
      · simpa only [put, ite_eq_right same] using found

private theorem retainedForever (r : Runner Original) (n id deadline : Nat) (record : NativeTiming.RetentionRecord)
    (seen : (r.state n).native.workers.retained (id, deadline) = some record) :
    ∀ m ≥ n, (r.state m).native.workers.retained (id, deadline) = some record := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact seen
  | succ k ih =>
    cases sender : r.senderEvent (n + k) with
    | none =>
      have actual := r.valid (n + k)
      rw [sender] at actual
      have step : RuleRunner.Step Original (r.state (n + k)) (r.owner (n + k)) (r.event (n + k))
          (r.state (n + k + 1)) := by
        simpa only [Runner.policy, ite_self] using (actual.1 : RuleRunner.Step (r.policy (n + k)) _ _ _ _)
      exact retainedStepFrame step id deadline record ih
    | some action =>
      change (r.state (n + k + 1)).native.workers.retained (id, deadline) = some record
      rw [((r.senderMoveAt (n + k) action).mp sender).2.1]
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
      generalize next : r.state (n + 1) = t at actual ⊢
      have policy : r.policy n = Original := by simp [Runner.policy]
      rw [policy] at actual
      generalize owner : r.owner n = p at actual
      cases actual with
      | workerClock limits configured move keeps enabled =>
        obtain ⟨_, rfl, owed, nudge, seq, found, debtOpen, architect, deadline, reason, nudged, live, source,
          budget, fresh, rfl, stored⟩ := move.retainExactly
        exact ⟨limits, owed, nudge, seq, configured, found, debtOpen, architect, deadline, reason,
          nudged, live, source, budget, by rw [deadline]; exact fresh, stored, rfl⟩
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

private theorem retentionEntryOrigin {s t : RuleRunner.State} {p event}
    (edge : RuleRunner.Step Original s p event t) (query deadline : Nat) (prior : NativeTiming.RetentionRecord)
    (known : t.native.workers.retained (query, deadline) = some prior) :
    s.native.workers.retained (query, deadline) = some prior ∨
      (event = .workerClock (.retain query prior) ∧ prior.deadline = deadline) := by
  cases edge <;> try exact Or.inl known
  all_goals first
    | (apply Or.inl; simpa only [capturedFleetKeepsRetained] using known)
    | (apply Or.inl; simpa only [capturedGapKeepsRetained] using known)
    | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl known
  case releaseEndInput =>
    apply Or.inl
    unfold RuleRunner.NativeState.recordReleaseEnd at known
    split at known <;> exact known
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact Or.inl known
    case retain =>
      expose_names
      by_cases same : (query, deadline) = (id, owed.deadline)
      · have sameId : query = id := congrArg Prod.fst same
        have sameClock : deadline = owed.deadline := congrArg Prod.snd same
        subst query
        have exactRecord : record = prior := by
          have changed : (some record : Option NativeTiming.RetentionRecord) = some prior := by
            change put s.native.workers.retained (id, owed.deadline) (some record) (id, deadline) = _ at known
            rw [sameClock] at known
            simpa [put] using known
          exact Option.some.inj changed
        subst prior
        exact Or.inr ⟨rfl, (by assumption : record.deadline = owed.deadline).trans sameClock.symm⟩
      · exact Or.inl (by simpa only [put, ite_eq_right same] using known)

/-- The retained row must come from an earlier retain transition. Empty
boot excludes an unrecorded predecessor, and a newer deadline cannot
serve as the history of this row. -/
theorem retainedRowHasWriter (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n id deadline : Nat) (record : NativeTiming.RetentionRecord)
    (retained : (r.state n).native.workers.retained (id, deadline) = some record) :
    ∃ m < n, (project r input).retained m id = some record ∧ record.deadline = deadline := by
  induction n with
  | zero =>
    have empty := boot.2.2.2.2.2
    rw [empty] at retained
    cases retained
  | succ n ih =>
    cases tag : r.senderEvent n with
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
        simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
      rcases retentionEntryOrigin edge id deadline record retained with prior | ⟨wrote, clock⟩
      · obtain ⟨m, earlier, atM, same⟩ := ih prior
        exact ⟨m, by omega, atM, same⟩
      · exact ⟨n, Nat.lt_succ_self _, by simp [project, wrote], clock⟩
    | some action =>
      change (r.state (n + 1)).native.workers.retained (id, deadline) = some record at retained
      rw [((r.senderMoveAt n action).mp tag).2.1] at retained
      obtain ⟨m, earlier, atM, same⟩ := ih retained
      exact ⟨m, by omega, atM, same⟩

#print axioms retainedRowHasWriter
#print axioms retentionAt
#print axioms sameDeadlineRetainedOnce

end Engine.V7.Contracts.Proofs.R9
