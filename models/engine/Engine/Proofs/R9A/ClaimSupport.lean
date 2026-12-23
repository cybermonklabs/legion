import Engine.Proofs.R9A.FreshNativeId
import Engine.Proofs.R9A.WorkerClaimFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem boundsIDs (ids : List SessionId) : ∃ bound, ∀ id ∈ ids, id < bound := by
  induction ids with
  | nil => exact ⟨0, fun _ absent => by cases absent⟩
  | cons id ids old =>
    obtain ⟨bound, all⟩ := old
    refine ⟨max (id + 1) bound, fun got member => ?_⟩
    rcases List.mem_cons.mp member with rfl | previous
    · exact Nat.lt_of_lt_of_le (Nat.lt_succ_self _) (Nat.le_max_left _ _)
    · exact Nat.lt_of_lt_of_le (all got previous) (Nat.le_max_right _ _)

/-- The architect's address is fresh in the timed tables and native rows
and is not claimed by any accepted worker request. -/
theorem freshArchitectIdOutsideWork (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n issue : Nat) : ∃ id,
    (timed (r.state n)).starts id = none ∧ (timed (r.state n)).sent id = none ∧
    (world (r.state n)).daemon.attempts id = none ∧ (timed (r.state n)).results id = none ∧
    (∀ kind, ((r.state n).native.drain.rows issue).effects (kind, id) = none) ∧
    (world (r.state n)).workerIdUnclaimed id := by
  obtain ⟨ids, covered⟩ := acceptedWorkerIdsFinite r boot n
  obtain ⟨bound, under⟩ := boundsIDs ids
  obtain ⟨id, above, noTicket, noSent, noAttempt, noResult, noEffect⟩ :=
    freshNativeStartIdAtLeast r boot cfg n issue bound
  refine ⟨id, noTicket, noSent, noAttempt, noResult, noEffect, ?_⟩
  intro i req work found same
  have small := under work.worker (covered i req work found)
  rw [same] at small
  exact Nat.not_lt_of_ge above small

#print axioms freshArchitectIdOutsideWork

end Engine.V7.Contracts.Proofs.R9A
