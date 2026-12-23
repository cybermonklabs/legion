import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def transferredDebt (entry : NativeDutyDrain.InheritedWorkerNudge) : NativeDutyDrain.Debt :=
  ⟨entry.source.clock.key, entry.source.clock.since, entry.source.clock.deadline, none⟩

/-- The original installing compare-and-set stamps the unspent nudge of
its own pre-ticket cancellation, without itself writing the daemon nudge. -/
theorem initialInstallationCarriesWorkerNudge (before after : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue id epoch installed : Nat) (entry : NativeDutyDrain.InheritedWorkerNudge)
    (pending : before.workerNudges (issue, id) = some entry)
    (source : NativeDutyDrain.source f (.work id) = some (transferredDebt entry))
    (scope : entry.source.clock.key.issue = issue) (waiting : entry.installed = none) (atFence : entry.fence = epoch)
    (undecided : (NativeDuties.world f).dispatch.decided id = none)
    (unnudged : (NativeDuties.world f).daemon.nudged id = none)
    (live : ∀ d, after.dispositions (issue, epoch - 1, .work id) = some d → d.conclusion ≠ .cancelled) :
    (before.installWorkerNudges after f issue epoch installed).workerNudges (issue, id) =
      some { entry with installed := some installed } := by
  have cancelled : ((after.dispositions (issue, epoch - 1, .work id)).any fun d => decide (d.conclusion = .cancelled)) = false := by
    cases found : after.dispositions (issue, epoch - 1, .work id) with
    | none => rfl
    | some record => simp [live record found]
  simp [NativeDutyDrain.State.installWorkerNudges, pending, source, transferredDebt, scope, waiting, atFence,
    undecided, unnudged, cancelled]

/-- A later Compare-and-set restamps precisely a newly installed typed
successor. This also applies to the legacy cut of previously native debt. -/
theorem onwardInstallationCarriesWorkerNudge (before after : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue id epoch installed : Nat) (entry : NativeDutyDrain.InheritedWorkerNudge) (owner : OpaqueModeDrain.Mode)
    (pending : before.workerNudges (issue, id) = some entry)
    (source : NativeDutyDrain.source f (.work id) = some (transferredDebt entry))
    (scope : entry.source.clock.key.issue = issue) (oldInstalled : entry.installed = some (epoch - 1))
    (fresh : before.successors (issue, epoch - 1, .work id) = none)
    (successor : after.successors (issue, epoch - 1, .work id) = some ⟨transferredDebt entry, owner, installed⟩)
    (undecided : (NativeDuties.world f).dispatch.decided id = none)
    (unnudged : (NativeDuties.world f).daemon.nudged id = none)
    (live : ∀ d, after.dispositions (issue, epoch - 1, .work id) = some d → d.conclusion ≠ .cancelled) :
    (before.installWorkerNudges after f issue epoch installed).workerNudges (issue, id) =
      some { entry with installed := some installed } := by
  have cancelled : ((after.dispositions (issue, epoch - 1, .work id)).any fun d => decide (d.conclusion = .cancelled)) = false := by
    cases found : after.dispositions (issue, epoch - 1, .work id) with
    | none => rfl
    | some record => simp [live record found]
  simp [NativeDutyDrain.State.installWorkerNudges, pending, source, transferredDebt, scope, oldInstalled,
    fresh, successor, undecided, unnudged, cancelled]

/-- At a quiet active sample, a known installed inherited clock offers the
actual daemon application for the same worker cancellation and owed ID. -/
theorem installedInheritedWorkerNudgeOffers (s : RuleRunner.State) (issue attempt owed stamp : Nat)
    (record : NativeDrain.WorkerCancellation)
    (cancelled : s.native.drain.workerCancellations attempt = some record) (successor : record.successor = some owed)
    (inherited : record.source.nudge = some stamp) (scope : record.source.clock.key.issue = issue)
    (stored : (world s).dispatch.obligations owed = some record.source.clock)
    (undecided : (world s).dispatch.decided owed = none) (current : (timed s).current record.source.clock.key)
    (unnudged : (world s).daemon.nudged owed = none) (configured : s.native.limits.isSome)
    (row : Issue) (found : (world s).dispatch.issues issue = some row)
    (active : (s.native.drain.ledger s.fleet issue).phase = .active (NativeDrain.issueMode row))
    (epoch : (s.native.drain.ledger s.fleet issue).epoch = row.modeEpoch)
    (installed : s.native.dutyDrain.workerNudges (issue, owed) = some ⟨attempt, record.source, record.fence, some row.modeEpoch⟩)
    (afterFence : record.fence ≤ row.modeEpoch) (quiet : s.native.pendingInput = none) :
    s.carriedWorkerNudgeEnabled attempt owed stamp ∧
      RuleRunner.NativeUrgency.permits Original s (.applyCarriedWorkerNudge attempt owed) := by
  refine ⟨⟨record, cancelled, successor, inherited, stored, undecided, configured, current, unnudged, row, ?_⟩,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩
  rw [scope]
  exact ⟨found, active, epoch, epoch.symm ▸ installed, epoch.symm ▸ afterFence⟩

#print axioms initialInstallationCarriesWorkerNudge
#print axioms onwardInstallationCarriesWorkerNudge
#print axioms installedInheritedWorkerNudgeOffers

end Engine.V7.Contracts.Proofs.R9BSilent
