import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Proofs.R12b.Settled

open Engine.V6 Contracts TimedFleet

/-- A settled policy retains the complete cut and advances only its clock. -/
def atClock (s : RuleRunner.State) (now : Nat) : RuleRunner.State :=
  { s with fleet := { s.fleet with now } }

private theorem tickDoesNotQueue (s : NativeDrain.State) (f t : TimedFleet.State)
    (i : IssueId) (address : NativeDrain.Addr) : NativeDrain.captureQueue s f t .tick i address = none := by
  rcases address with ⟨kind, id⟩
  cases kind <;> rfl

private theorem tickDoesNotCommit (f t : TimedFleet.State) (i : IssueId) (address : NativeDrain.Addr) :
    NativeDrain.captureCommit f t .tick i address = false := by
  rcases address with ⟨kind, id⟩
  cases kind <;> rfl

private theorem quietWorkerSpend (s : RuleRunner.State) (n : Nat)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    NativeTiming.meters (atClock s n).fleet s.native.spent (n + 1) = s.native.spent := by
  funext id
  unfold NativeTiming.meters
  change s.native.spent id + (match (world s).daemon.attempts id with
    | some ⟨_, .worker, .running⟩ => (n + 1) - n
    | _ => 0) = s.native.spent id
  cases present : (world s).daemon.attempts id with
  | none => rfl
  | some a =>
    obtain ⟨key, role, phase⟩ := a
    cases role <;> cases phase <;> try rfl
    exact (noWorker id key present).elim

private theorem capturedClock (s : RuleRunner.State) (n : Nat)
    (noQueuedRelease : s.native.pendingRelease = none)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    s.native.captureFleet (atClock s n).fleet .tick (atClock s (n + 1)).fleet = s.native := by
  have metering : NativeTiming.meters (atClock s n).fleet s.native.spent (atClock s (n + 1)).fleet.now =
    s.native.spent := quietWorkerSpend s n noWorker
  have drainFrame : s.native.drain.afterFleet (atClock s n).fleet .tick (atClock s (n + 1)).fleet = s.native.drain := by
    simp [NativeDrain.State.afterFleet, tickDoesNotQueue, tickDoesNotCommit]
  cases configured : s.native.limits.isSome <;>
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, configured,
      Bool.false_eq_true, ite_false, ite_true, NativeDuties.State.captureFleet,
      RuleRunner.NativeState.captureReleasePendingTick, RuleRunner.NativeState.captureReleaseDebtTick,
      RuleRunner.NativeState.captureWorkerEndTick, NativeChoice.observesFleet, Bool.and_false,
      metering, drainFrame, noQueuedRelease]
  all_goals
    change { s.native with pendingRelease := none } = s.native
    generalize s.native = previous at noQueuedRelease ⊢
    cases previous
    cases noQueuedRelease
    rfl

/-- A native clock edge with no running worker does not change recorded worker use. -/
theorem nextClockWithoutWorker (s : RuleRunner.State) (rules : Rules) (n : Nat)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (noQueuedRelease : s.native.pendingRelease = none)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    RuleRunner.Step rules (atClock s n) .daemon (.fleet .tick) (atClock s (n + 1)) := by
  let before := atClock s n
  let after := atClock s (n + 1)
  have drain : rules.permitsDrainFleet before .tick after.fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · intro i address _ queued
        rw [tickDoesNotQueue] at queued
        cases queued
      · intro i address committed
        rw [tickDoesNotCommit] at committed
        cases committed
  have timing : rules.permitsNativeFleet before .tick after.fleet := by
    cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, before, atClock, configured, RuleRunner.Rules.allowsNormal, unbuffered]
  let next : RuleRunner.State := {
    before with fleet := after.fleet, native := s.native.captureFleet before.fleet .tick after.fleet }
  have actual : RuleRunner.Step rules before .daemon (.fleet .tick) next :=
    .fleet _ (.native (.tick _))
      (by intro _ attached; change s.modeIssue = _ at attached; rw [unattached] at attached; cases attached)
      ungapped trivial (Or.inr (by cases rules.parent <;> simp [ParentCapacityControls.removedRule])) timing drain
  have frame : s.native.captureFleet before.fleet .tick after.fleet = s.native :=
    capturedClock s n noQueuedRelease noWorker
  have equal : next = atClock s (n + 1) := by unfold next; rw [frame] <;> rfl
  exact equal ▸ actual

/-- A clock edge at a settled cut leaves the durable runtime state intact. -/
theorem nextClock (s : RuleRunner.State) (rules : Rules) (n : Nat)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (noQueuedRelease : s.native.pendingRelease = none)
    (ended : ∀ id a, (world s).daemon.attempts id = some a → a.phase = .ended) :
    RuleRunner.Step rules (atClock s n) .daemon (.fleet .tick) (atClock s (n + 1)) :=
  nextClockWithoutWorker s rules n unattached ungapped unbuffered noQueuedRelease
    (fun id key h => by cases ended id ⟨key, .worker, .running⟩ h)

#print axioms nextClockWithoutWorker

#print axioms nextClock

end Engine.V7.Proofs.R12b.Settled
