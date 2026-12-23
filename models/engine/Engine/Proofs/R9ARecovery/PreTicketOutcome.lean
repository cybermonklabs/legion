import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem readPreTicketCancellation {s t : RuleRunner.State} {p issue successor}
    (source : NativeDrain.CommittedWorker) (limits : Limits)
    (configured : s.native.limits = some limits)
    (move : RuleRunner.Step Original s p
      (.drain (.cancelWorkerReservation issue source.decision.work.worker source successor)) t) :
    p = .dispatch ∧ s.native.drain.workerCancellationEnabled s.fleet issue source.decision.work.worker source successor ∧
      let fence := (s.native.drain.ledger s.fleet issue).epoch
      (t.native.drain.ledger t.fleet issue).epoch = fence ∧
      t.native.drain.workerCancellations source.decision.work.worker = some ⟨source, fence, successor⟩ ∧
      match successor with
      | none => True
      | some id =>
        (world t).dispatch.obligations id = some source.clock ∧
        t.native.dutyDrain.inherited (issue, fence - 1, .work id) =
          some ((.workDecision, source.obligation), ⟨source.clock.key, source.clock.since, source.clock.deadline, none⟩) ∧
        (source.nudge.isSome → t.native.dutyDrain.workerNudges (issue, id) =
          some ⟨source.decision.work.worker, source, fence, none⟩) := by
  cases move
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  expose_names
  have sameIssue : issue = issue_1 := Option.some.inj identified
  subst issue_1
  have enabled : s.native.drain.workerCancellationEnabled s.fleet issue source.decision.work.worker source successor := by assumption
  refine ⟨rfl, enabled, ?_⟩
  cases successor with
  | none => exact ⟨rfl, by simp [put], trivial⟩
  | some id =>
    have reservation := enabled.2.2.2.2.2
    have ownership := reservation.2.2.2.2.2
    have successorGuard := ownership.2.2.2.2.2
    have missing : (world s).daemon.nudged id = none := successorGuard.2.2.2.2
    refine ⟨rfl, by simp [put], ?_, ?_, ?_⟩
    · simp [world, NativeDrain.writeWorkerRedecision, NativeDrain.writeObligation, NativeDrain.world, put]
    · cases stamp : source.nudge <;>
        simp [RuleRunner.Rules.afterNativeDutyDrain, configured, NativeDutyDrain.State.seedWorkerNudge,
          NativeDutyDrain.State.inherit, NativeDutyDrain.source, NativeDrain.writeWorkerRedecision,
          NativeDrain.writeObligation, NativeDuties.world, NativeDrain.world, missing, stamp, put]
    · intro pending
      cases stamp : source.nudge with
      | none => rw [stamp] at pending; cases pending
      | some value =>
        simp [RuleRunner.Rules.afterNativeDutyDrain, configured, NativeDutyDrain.State.seedWorkerNudge,
          stamp, put]

/-- The real Dispatch cancellation of the reserved attempt classifies only
its exact pre-ticket worker action. The successor is still uninstalled. -/
theorem preTicketCancellationDisposesExactWorker (r : Runner Original) (input : InputTrace)
    (origin n issue : Nat) (req : V3.RequestKey) (source : NativeDrain.CommittedWorker) (succ : Option Nat)
    (later : origin ≤ n) (request : source.decision.request = req)
    (registered : (world (r.state origin)).dispatch.work issue req = some source.decision.work)
    (label : r.event n = .drain (.cancelWorkerReservation issue source.decision.work.worker source succ))
    {limits : Limits} (configured : (r.state n).native.limits = some limits) :
    DispositionAt r (project r input) origin n issue (.worker req) .cancelled := by
  have move := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  obtain ⟨owner, actual, epoch, written, lineage⟩ := readPreTicketCancellation source limits configured move
  cases succ <;> exact Or.inr (Or.inr ⟨req, rfl, later, owner, source, _, request, registered,
    ⟨_, label, actual⟩, epoch, written, lineage⟩)

#print axioms preTicketCancellationDisposesExactWorker

/-- Recurring cancellation service cannot choose a different reservation,
transfer or nudge. The selected Dispatch edge writes this exact disposition
and leaves application of an inherited nudge to its own daemon step. -/
theorem recurringPreTicketCancellationDisposesWorker (r : Runner Original) (input : InputTrace)
    (service : DispatchService r) (origin start issue : Nat) (req : V3.RequestKey)
    (source : NativeDrain.CommittedWorker) (later : origin ≤ start) (exactRequest : source.decision.request = req)
    (registered : (world (r.state origin)).dispatch.work issue req = some source.decision.work)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (recurs : ∀ k ≥ start, ∃ m ≥ k, ∃ event next,
      PreTicketCancellationSelects issue source.decision.work.worker source (r.state m) event ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event) :
    ∃ m ≥ start, DispositionAt r (project r input) origin m issue (.worker req) .cancelled := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, dispositions, _⟩ := service
  obtain ⟨m, after, _, successor, label, _⟩ :=
    dispositions.2.2.2 issue source.decision.work.worker source start recurs
  exact ⟨m, after, preTicketCancellationDisposesExactWorker r input origin m issue req source successor
    (Nat.le_trans later after) exactRequest registered label ((r.configurationIsImmutable m).trans configured)⟩

#print axioms recurringPreTicketCancellationDisposesWorker

private theorem readCarriedNudgeApplication {rules : Rules} {s t : RuleRunner.State} {p attempt owed}
    (step : RuleRunner.Step rules s p (.applyCarriedWorkerNudge attempt owed) t) :
    ∃ stamp, s.carriedWorkerNudgeEnabled attempt owed stamp ∧
      (world t).daemon.nudged owed = some stamp := by
  cases step
  exact ⟨_, by assumption, by simp [RuleRunner.State.applyCarriedWorkerNudge, NativeTiming.mapDaemon, world, put]⟩

/-- Daemon fairness applies the exact saved nudge when its actual installed
successor keeps offering lawful service cuts. This observes the real daemon
write, not the Dispatch cancellation or compare-and-set. -/
theorem recurringCarriedWorkerNudgeIsApplied (r : Runner Original) (service : DaemonService r)
    (n attempt owed : Nat)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, ∃ stamp,
      (r.state m).carriedWorkerNudgeEnabled attempt owed stamp ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.applyCarriedWorkerNudge attempt owed)) :
    ∃ m ≥ n, ∃ stamp,
      r.event m = .applyCarriedWorkerNudge attempt owed ∧
      (r.state m).carriedWorkerNudgeEnabled attempt owed stamp ∧
      (world (r.state (m+1))).daemon.nudged owed = some stamp := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, select⟩ := service
  obtain ⟨m, later, _, chosen⟩ := select attempt owed n (by
    intro k later
    obtain ⟨j, before, stamp, allowed, urgent⟩ := recurs k later
    exact ⟨j, before, _, _, rfl, .applyCarriedWorkerNudge _ attempt owed stamp allowed, urgent⟩)
  have step := r.nativeStepAt m _ chosen (by intro action impossible; cases impossible)
  obtain ⟨stamp, allowed, applied⟩ := readCarriedNudgeApplication step
  exact ⟨m, later, stamp, chosen, allowed, applied⟩

#print axioms recurringCarriedWorkerNudgeIsApplied

end Engine.V7.Contracts.Proofs.R9ARecovery
