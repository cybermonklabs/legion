import Engine.Proofs.R9BSilent.InheritedNudgeOrigin
import Engine.Proofs.R9BSilent.NudgeBeforeInstall
import Engine.Proofs.R9BSilent.AdmittedConclusion

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- An active sample after a pre-ticket cancellation has an actual first
installing CAS after that cancellation. The exact seed is still present on
its input, with no fabricated stamp from an unrelated phase write. -/
theorem seededNudgeReachesFirstExactCAS (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (n attempt owed stamp : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record)
    (successor : record.successor = some owed) (nudged : record.source.nudge = some stamp)
    (active : ∃ installed,
      ((r.state n).native.drain.ledger (timed (r.state n)) record.source.clock.key.issue).phase = .active installed) :
    let issue := record.source.clock.key.issue
    ∃ seed install old target abort, seed < install ∧ install < n ∧
      r.event seed = .drain (.cancelWorkerReservation issue attempt record.source (some owed)) ∧
      ((r.state seed).native.drain.ledger (timed (r.state seed)) issue).epoch = record.fence ∧
      IssueDrainPhase (r.state seed) issue old target ∧
      (∀ j, seed ≤ j → j < install → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue) ∧
      CutoverConclusion r install issue record.fence old target abort ∧
      (r.state install).native.dutyDrain.workerNudges (issue, owed) = some ⟨attempt, record.source, record.fence, none⟩ ∧
      (world (r.state install)).dispatch.obligations owed = some record.source.clock := by
  let issue := record.source.clock.key.issue
  obtain ⟨seed, before, selected, fence, ⟨_, old, target, phase⟩, stored, seeded⟩ :=
    inheritedWorkerNudgeSeedOrigin r boot limits config n attempt owed stamp record saved successor nudged
  let Exit (k : Nat) := Outbox.DrainExitLabel (r.state k) (r.event k) issue
  have notSeed : ¬ Exit seed := by
    intro exit
    rcases exit with ⟨_, _, label⟩ | ⟨_, label⟩ | ⟨_, ⟨_, _, label⟩ | ⟨_, label⟩⟩ <;>
      cases selected.symm.trans label
  have someExit : ∃ k, seed ≤ k ∧ k ≤ n-1 ∧ Exit k := by
    apply Classical.byContradiction
    intro none
    have maintained := Outbox.keepsDrainingThrough r limits (config 0) seed issue record.fence old target phase fence.symm n
      (Nat.le_of_lt before) (fun j lower upper exit => none ⟨j, lower, by omega, exit⟩)
    obtain ⟨owner, active⟩ := active
    exact OpaqueModeDrain.Phase.noConfusion (maintained.1.symm.trans active)
  obtain ⟨install, later, earlier, exit, first⟩ := firstWitness Exit seed (n-1) someExit
  have after : seed < install := Nat.lt_of_le_of_ne later (fun same => notSeed (same.symm ▸ exit))
  have window := Outbox.keepsDrainingThrough r limits (config 0) seed issue record.fence old target phase fence.symm install later first
  obtain ⟨abort, actual⟩ := actualDrainExitConcludes r boot install issue record.fence old target limits (config install)
    (drainExitFromDispatch r install issue exit) exit window.1 window.2
  have remains := inheritedNudgeKeepsEntryBeforeInstall r (seed+1) install issue owed record.source.clock stored
    (Nat.succ_le_of_lt after) (fun j lo hi => first j (by omega) hi)
  exact ⟨seed, install, old, target, abort, after, by omega, selected, fence.symm, phase,
    first, actual, remains.trans seeded, (R9.recordedWakeRowsPersist r (seed+1) install (Nat.succ_le_of_lt after)).2.2 owed _ stored⟩

#print axioms seededNudgeReachesFirstExactCAS

end Engine.V7.Contracts.Proofs.R9BSilent
