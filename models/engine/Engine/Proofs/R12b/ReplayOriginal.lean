import Engine.Contracts
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R12a.StopArrival
import Engine.Proofs.R12b.ReplayPair
import Engine.Proofs.R12b.WorkerInvariant

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private theorem originalReconnectRead {s t : RuleRunner.State} {p : Part} {mark : Nat}
    (edge : RuleRunner.Step Original s p (.gap (.reconnect mark)) t) :
    ∃ before after, s.gap = some before ∧ t.gap = some after ∧ mark = before.published ∧
      after.acknowledged = mark ∧ after.observed = GapControls.Snapshot.read (timed s) := by
  cases edge with
  | gap tracked move _ _ _ _ =>
    cases move <;> first
      | exact ⟨_, _, tracked, rfl, rfl, rfl, rfl⟩
      | contradiction

/-- A reconnect on an original run installs Dispatch's current snapshot at
its exact publication mark. A sender action cannot stand in for this edge. -/
theorem originalReplaySnapshot (r : Runner Original) : ReplaySnapshot r := by
  intro n mark reconnect
  have edge := r.nativeStepAt n _ reconnect (by intro _ impossible; cases impossible)
  have rule : r.policy n = Original := by simp [Runner.policy]
  rw [rule] at edge
  exact originalReconnectRead edge

#print axioms originalReplaySnapshot

/-- The three replay invariants that do not depend on the R9B progress
certificate. Configuration comes from the fitted environmental inputs. -/
theorem originalReplayFrames (r : Runner Original) (input : InputTrace)
    (causal : CausalInputs r input) :
    ReplaySnapshot r ∧ EpochSafe r ∧ Retirement r (project r input) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact ⟨originalReplaySnapshot r,
    Ownership.epochSafe r input.limits (fun n => (r.configurationIsImmutable n).trans configured),
    Contracts.Proofs.R12a.originalRetirement r configured _⟩

theorem originalWorkerRequestedWitness (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ WorkerRequested r := by
  obtain ⟨original, _, boot, _⟩ := ReplayTrace.stopResumeMatchedRuns merge
  exact ⟨original, boot, originalWorkerRequested original boot⟩

#print axioms originalWorkerRequestedWitness

theorem originalReplayFramesWitness (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ReplaySnapshot r ∧ EpochSafe r ∧ Retirement r (project r input) := by
  obtain ⟨r, _, boot, _, causal, _, _, _, _, _, _, temporal, _⟩ :=
    ReplayTrace.stopResumeMatchedRuns merge
  exact ⟨r, _, boot, causal, temporal, originalReplayFrames r _ causal⟩

#print axioms originalReplayFrames
#print axioms originalReplayFramesWitness

end Engine.V7.Proofs.R12b
