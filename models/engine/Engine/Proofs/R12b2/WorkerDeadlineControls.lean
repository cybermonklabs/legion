import Engine.Proofs.R12b2.WorkerDeadlineStatement
import Engine.Proofs.R12b2.DeadlineActivity
import Engine.Proofs.R12b2.SilenceInputs
import Engine.Proofs.R12b2.BudgetInputs

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

/-- Recheck the selected numeric fault on its existing fitted fair run. -/
theorem revisedActivityControl (merge : OpaqueMerge.State) :
    ∃ (bad : Runner { fleet := .restartsDeadlineOnActivity }) (input : InputTrace),
      Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧ bad.originalUntil = 0 ∧
      ¬ DeadlinesWithRetirement bad (project bad input) := by
  obtain ⟨_, bad, _, boot, _, fitted, _, fair, fixed, _, _, _, _, _, before, _, _, _, _, _, after, longer, _⟩ :=
    DeadlineActivity.matchedDeadlineActivity merge
  refine ⟨bad, _, boot, fitted, fair, fixed, ?_⟩
  intro revised
  have same := (revised.2.2.1 7 9 _ before).symm.trans after
  exact (Nat.ne_of_lt longer) (congrArg OwedRecord.deadline (Option.some.inj same))

theorem revisedHeartbeatControl (merge : OpaqueMerge.State) :
    ∃ pair : WorkTail.WorkPair .heartbeat merge,
      ¬ DeadlinesWithRetirement pair.bad (project pair.bad (WorkTail.workScript .heartbeat)) := by
  obtain ⟨pair, _, running, _, beat, _, prior, _, after, _⟩ := WorkTail.matchedHeartbeatClock merge
  refine ⟨pair, ?_⟩
  intro revised
  have clock := ((revised.2.2.2.2.2 17 7 _ running).2 (Or.inl beat)).2
  rw [after, prior] at clock
  cases clock

theorem revisedRetentionControl (merge : OpaqueMerge.State) :
    ∃ pair : WorkTail.WorkPair .retention merge,
      ¬ DeadlinesWithRetirement pair.bad (project pair.bad (WorkTail.workScript .retention)) := by
  obtain ⟨pair, _, _, _, again, late, _⟩ := WorkTail.matchedRetentionNudge merge
  have first : Nudged pair.bad 20 10 := by unfold Nudged Seen; rw [(pair.labels 20).2.1]; rfl
  have owed : (world (pair.bad.state 20)).dispatch.obligations 10 = some RetainedHistory.owed := by
    rw [(pair.states 20 (by decide)).2.1]; rfl
  exact ⟨pair, fun revised => repeatedNudgeRefutesWorkerRetention (by decide : 20 < 23)
    owed late first again revised.2.1.2.2.2.2.2⟩

theorem revisedSilenceControl (merge : OpaqueMerge.State) :
    ∃ pair : ArchitectSilence.SilencePair merge,
      ¬ DeadlinesWithRetirement pair.bad (project pair.bad (ArchitectSilence.silenceScript true)) := by
  obtain ⟨pair, _⟩ := ArchitectSilence.matchedSilentReplacement merge
  obtain ⟨found, _, due, _, notRetained⟩ := pair.badDeadlineTrigger
  exact ⟨pair, fun revised => unendingSilenceRefutesReplacement (attempt := 3) found due notRetained
    (fun m later => ArchitectSilence.noSilentDischarge pair m (Nat.le_trans (by decide : 9 ≤ 10) later))
    revised.2.1.2.2.2.2.1⟩

theorem revisedBudgetControl (merge : OpaqueMerge.State) :
    ∃ (bad : Runner { fleet := .ignoresSpentWorkerBudget }) (input : InputTrace),
      Boots bad ∧ CausalInputs bad input ∧ Temporal bad ∧ bad.originalUntil = 0 ∧
      ¬ DeadlinesWithRetirement bad (project bad input) := by
  obtain ⟨_, bad, _, boot, _, fitted, _, fair, fixed, _, _, _, _, spent, _, _, forever, _⟩ :=
    BudgetFair.matchedSpentBudget merge
  refine ⟨bad, _, boot, fitted, fair, fixed, ?_⟩
  intro revised
  obtain ⟨m, later, replaced | ⟨exhausted, _⟩ | retired⟩ :=
    revised.2.2.2.2.1 25 7 _ (forever 25 (by decide)).2.2 spent
  · exact (forever m later).1 replaced
  · exact (forever m later).2.1 exhausted
  · cases ((forever (m + 1) (by omega)).2.2).symm.trans retired.2.2

#print axioms revisedActivityControl
#print axioms revisedHeartbeatControl
#print axioms revisedRetentionControl
#print axioms revisedSilenceControl
#print axioms revisedBudgetControl

end Engine.V7.Proofs.R12b2
