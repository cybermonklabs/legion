import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9.WorkerRetention
import Engine.Proofs.FairContinuation.ClockFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- In the configured runner a durable nudge can be old, but cannot be
in the future. The first differing row is tied to the selected writer. -/
theorem recordedWorkNudgeNotFuture (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n id stamp : Nat)
    (present : (world (r.state n)).daemon.nudged id = some stamp) : stamp ≤ (timed (r.state n)).now := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.engine.world.daemon.nudged id = some stamp at present
    rw [blank] at present
    cases present
  | succ k prior =>
    by_cases same : (world (r.state k)).daemon.nudged id = some stamp
    · exact Nat.le_trans (prior same) (FairContinuation.composedClockMonotone (r.valid k))
    · have changed : (world (r.state (k+1))).daemon.nudged id ≠ (world (r.state k)).daemon.nudged id :=
        fun equal => same (equal.symm.trans present)
      have wrote := (selectedNudgeUsesSample r k id limits (configured k) (workNudgeChangeHasWriter r k id changed)).1
      have exactClock := Option.some.inj (present.symm.trans wrote)
      exact exactClock.symm ▸ FairContinuation.composedClockMonotone (r.valid k)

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
