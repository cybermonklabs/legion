import Engine.Proofs.R9BSilent.ActiveNudgeFrame
import Engine.Proofs.R9BSilent.InheritedNudgeService

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- An active uninterrupted generation with an installed inherited entry
cannot keep the exact successor's nudge empty. The entry need not be
assumed present at every later quiet sample; the runner preserves it. -/
theorem activeInstalledWorkerNudgeEventuallyWritten (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ m, (r.state m).native.limits = some limits) (service : DaemonService r)
    (n worker id stamp epoch : Nat) (record : NativeDrain.WorkerCancellation)
    (written : (r.state n).native.drain.workerCancellations worker = some record)
    (successor : record.successor = some id) (inherited : record.source.nudge = some stamp)
    (initial : (r.state n).native.dutyDrain.workerNudges (record.source.clock.key.issue, id) =
      some ⟨worker, record.source, record.fence, some epoch⟩) (afterFence : record.fence ≤ epoch)
    (active : ∀ m ≥ n,
      let s := r.state m
      let key := record.source.clock.key
      RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∧ s.fleet.current key ∧
      (world s).dispatch.decided id = none ∧ (s.native.drain.ledger s.fleet key.issue).epoch = epoch) :
    ∃ m ≥ n, ∃ t, (world (r.state m)).daemon.nudged id = some t := by
  apply Classical.byContradiction
  intro absent
  have empty : ∀ m ≥ n, (world (r.state m)).daemon.nudged id = none := by
    intro m past
    cases known : (world (r.state m)).daemon.nudged id with
    | none => rfl
    | some t => exact (absent ⟨m, past, t, known⟩).elim
  have stays (m : Nat) (past : n ≤ m) := active m past
  obtain ⟨m, later, _, stamped⟩ := installedInheritedNudgeIsServed r boot limits config service
    n worker id stamp record written successor inherited (by
      intro m past
      obtain ⟨owned, current, pending, _⟩ := stays m past
      exact ⟨owned, current, pending, empty m past⟩) (by
      intro m past
      obtain ⟨_, _, _, generation⟩ := stays m past
      have kept := activeWindowKeepsInheritedNudge r limits config n m record.source.clock.key.issue id .a2 past (by
        intro j lower _
        obtain ⟨_, _, _, _, native, _⟩ := (stays j lower).1
        exact native)
      let era := ((r.state m).native.drain.ledger (timed (r.state m)) record.source.clock.key.issue).epoch
      change (r.state m).native.dutyDrain.workerNudges (record.source.clock.key.issue, id) =
        some ⟨worker, record.source, record.fence, some era⟩ ∧ record.fence ≤ era
      dsimp only [era]
      rw [generation]
      exact ⟨kept.trans initial, afterFence⟩)
  exact absent ⟨m+1, Nat.le_trans later (Nat.le_succ _), stamp, stamped⟩

#print axioms activeInstalledWorkerNudgeEventuallyWritten

end Engine.V7.Contracts.Proofs.R9BSilent
