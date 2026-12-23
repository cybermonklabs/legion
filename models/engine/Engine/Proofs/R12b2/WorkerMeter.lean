import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet

private theorem afterFleetSpent (s : RuleRunner.NativeState) (before after : TimedFleet.State) (id : SessionId) :
    s.spent id ≤ (s.afterFleet before after).spent id := by
  change s.spent id ≤ (if s.limits.isSome then NativeTiming.meters before s.spent after.now else s.spent) id
  split
  · unfold NativeTiming.meters
    exact Nat.le_add_right ..
  · exact Nat.le_refl _

private theorem captureFleetSpent (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : TimedFleet.Event) (id : SessionId) : s.spent id ≤ (s.captureFleet before e after).spent id :=
  afterFleetSpent s before after id

private theorem captureGapSpent (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : GapControls.Event) (id : SessionId) : s.spent id ≤ (s.captureGap before e after).spent id := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact Nat.le_refl _
  · split
    · exact captureFleetSpent s before after _ id
    all_goals exact afterFleetSpent s before after id

private theorem stepSpent {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (id : SessionId) : s.native.spent id ≤ t.native.spent id := by
  cases step <;> try (first | exact Nat.le_refl _ | exact captureFleetSpent _ _ _ _ id |
    exact captureGapSpent _ _ _ _ id | exact afterFleetSpent _ _ _ id)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Nat.le_refl _
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact Nat.le_refl _

/-- The meter changes only by adding elapsed worker time. Sender steps also
leave the meter unchanged. The guarantee includes the worker clock faults. -/
theorem workerSpentNondecreasing {rules : Rules} (r : Runner rules) (n : Nat) (id : SessionId) :
    (r.state n).native.spent id ≤ (r.state (n + 1)).native.spent id := by
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact stepSpent valid.1 id
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact Nat.le_refl _

private theorem heartbeatOrRetainDoesNotWriteClocks {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.workerClock e) t)
    (kind : (∃ attempt, e = .heartbeat attempt) ∨ ∃ oid record, e = .retain oid record) :
    (world t).daemon.clocks = (world s).daemon.clocks := by
  cases step
  rcases kind with ⟨_, rfl⟩ | ⟨_, _, rfl⟩
  all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> rfl

/-- Both observations come from exact runner labels. A native original
heartbeat or retention proves no progress and does not reset the clock. -/
theorem originalWorkerStillWorkingNoActivity (r : Runner Original) (input : InputTrace) (n id : Nat)
    (observed : (project r input).stillWorking n id ∨ (project r input).keepRunning n id) :
    ¬ (project r input).workerActivity n id ∧
      (world (r.state (n + 1))).daemon.clocks id = (world (r.state n)).daemon.clocks id := by
  have edge : ∃ e, r.event n = .workerClock e ∧ ((∃ attempt, e = .heartbeat attempt) ∨ ∃ oid record, e = .retain oid record) := by
    rcases observed with still | kept
    · exact ⟨.heartbeat id, still, Or.inl ⟨id, rfl⟩⟩
    · obtain ⟨oid, record, event, _⟩ := kept
      exact ⟨.retain oid record, event, Or.inr ⟨oid, record, rfl⟩⟩
  obtain ⟨e, label, kind⟩ := edge
  have step := r.nativeStepAt n _ label (by intro a selected; cases selected)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at step
  have frame := congrFun (heartbeatOrRetainDoesNotWriteClocks step kind) id
  exact ⟨fun activity => activity frame.symm, frame⟩

#print axioms workerSpentNondecreasing
#print axioms originalWorkerStillWorkingNoActivity

end Engine.V7.Proofs.R12b2
