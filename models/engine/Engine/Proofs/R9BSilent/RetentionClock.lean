import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9BSilent.InheritedNudgeOrigin
import Engine.Proofs.R9.WorkerRetention
import Engine.Proofs.FairContinuation.ClockFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem clockAdvancesThrough (r : Runner Original) (n m : Nat) (later : n ≤ m) :
    (timed (r.state n)).now ≤ (timed (r.state m)).now := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact Nat.le_refl _
  | succ k prior => exact Nat.le_trans prior (FairContinuation.composedClockMonotone (r.valid (n+k)))

/-- In the configured runner a durable nudge can be old, but cannot be
in the future. The first differing row is tied to the selected writer. -/
theorem recordedWorkNudgeNotFuture (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n id stamp : Nat)
    (present : (world (r.state n)).daemon.nudged id = some stamp) : stamp ≤ (timed (r.state n)).now := by
  induction n using Nat.strongRecOn generalizing id stamp with
  | ind n prior =>
    cases n with
    | zero =>
      obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
      change (r.state 0).fleet.fleet.engine.world.daemon.nudged id = some stamp at present
      rw [blank] at present
      cases present
    | succ k =>
      have ticking := FairContinuation.composedClockMonotone (r.valid k)
      by_cases same : (world (r.state k)).daemon.nudged id = some stamp
      · exact Nat.le_trans (prior k (Nat.lt_succ_self _) id stamp same) ticking
      · have changed : (world (r.state (k+1))).daemon.nudged id ≠ (world (r.state k)).daemon.nudged id :=
          fun equal => same (equal.symm.trans present)
        have before : stamp ≤ (timed (r.state k)).now := by
          rcases workNudgeChangeHasWriter r k id changed with ordinary | ⟨attempt, inherited⟩
          · have wrote := (selectedNudgeUsesSample r k id limits (configured k) ordinary).1
            exact Nat.le_of_eq (Option.some.inj (present.symm.trans wrote))
          · obtain ⟨restored, guard, wrote⟩ := selectedInheritedNudgeRestoresStamp r k attempt id inherited
            obtain ⟨record, saved, _, source, _⟩ := guard
            obtain ⟨m, earlier, original, _⟩ := workerCancellationKeepsSourceSample r boot k attempt record saved
            have sampled := prior m (Nat.lt_trans earlier (Nat.lt_succ_self _)) record.source.obligation restored
              (original.trans source)
            have clock := Nat.le_trans sampled (clockAdvancesThrough r m k (Nat.le_of_lt earlier))
            exact (Option.some.inj (present.symm.trans wrote)).symm ▸ clock
        exact Nat.le_trans before ticking

/-- The actual retention witness also supplies the post-state nudge and
its bound for the retention arm of the silence contract. -/
theorem retentionProvidesSilentNudge (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (n id : Nat) (owed : OwedRecord) (attempt : SessionId)
    (retained : RetainedOn r (project r input) n id owed attempt) :
    ∃ stamp, (world (r.state (n+1))).daemon.nudged id = some stamp ∧ stamp ≤ (timed (r.state n)).now := by
  obtain ⟨_, _, _, _, _, _, _, _, _, ⟨stamp, known⟩, _⟩ := retained
  exact ⟨stamp, R9.recordedNudgePersists r n id stamp known (n+1) (Nat.le_succ _),
    recordedWorkNudgeNotFuture r boot limits configured n id stamp known⟩

#print axioms recordedWorkNudgeNotFuture
#print axioms retentionProvidesSilentNudge

end Engine.V7.Contracts.Proofs.R9BSilent
