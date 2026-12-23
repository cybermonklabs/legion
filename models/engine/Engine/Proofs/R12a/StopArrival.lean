import Engine.Contracts
import Engine.Proofs.R12a.AttemptIdentity

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6

/-- The original takes the buffered stop without charging another clock
sample, including when taking it also repairs the disconnected view. -/
theorem originalStopRetiresAtArrival (r : Runner Original) {arrival id : Nat} {stop : StopReceipt}
    {limits : Limits} {old : Attempt}
    (arrived : r.event arrival = .ingress (.stopFeed stop))
    (configured : (r.state (arrival + 1)).native.limits = some limits)
    (present : (world (r.state arrival)).daemon.attempts id = some old)
    (older : NativeTiming.retires stop old) :
    r.event (arrival + 1) = .applyStop stop ∧
      (world (r.state (arrival + 2))).daemon.attempts id = some { old with phase := .ended } ∧
      (timed (r.state (arrival + 2))).now = (timed (r.state arrival)).now := by
  have ingest := (r.ingressAt arrival _ arrived).ingressEffects.2
  have buffer : (r.state (arrival + 1)).native.pendingInput = some (.stopFeed stop) := by
    rw [ingest]
    rfl
  have handle : r.event (arrival + 1) = .applyStop stop :=
    r.originalHandlesBuffered (arrival + 1) configured buffer
  have effect := r.nativeStepAt (arrival + 1) _ handle (by intro action impossible; cases impossible)
  have original : r.policy (arrival + 1) = Original := by simp [Runner.policy]
  rw [original] at effect
  have applied := effect.appliesStopReceipt (by decide)
  have fleetBefore : (r.state (arrival + 1)).fleet = (r.state arrival).fleet :=
    by rw [ingest]
  have fleetAfter : (r.state (arrival + 2)).fleet = NativeTiming.applyStop (r.state arrival).fleet stop :=
    applied.2.2.1.trans (congrArg (fun f => NativeTiming.applyStop f stop) fleetBefore)
  refine ⟨handle, ?_, ?_⟩
  · change (r.state (arrival + 2)).fleet.fleet.engine.world.daemon.attempts id = _
    rw [fleetAfter, NativeTiming.applyStopExactly _ _ _ _ present, ite_eq_left older]
  · exact (congrArg (fun f : TimedFleet.State => f.now) fleetAfter).trans
      (NativeTiming.applyStopFramesDispatch _ _).2

private theorem originalRetiresAtBoundedFeed (r : Runner Original) {b : Boundary} {limits : Limits}
    (configured : (r.state 0).native.limits = some limits)
    {n arrival id : Nat} {stop : StopReceipt} {a : Attempt}
    (feed : StopFeedWithinBound r b n stop arrival)
    (found : (world (r.state (n + 1))).daemon.attempts id = some a)
    (sameIssue : a.key.issue = stop.stopped.issue) (older : a.key.epoch < stop.newEpoch) :
    (world (r.state (arrival + 2))).daemon.attempts id = some { a with phase := .ended } ∧
    (timed (r.state (arrival + 2))).now ≤ (timed (r.state (n + 1))).now + b.stopLimit stop.stopped.issue := by
  obtain ⟨_, later, _, label, bounds, onTime⟩ := feed
  obtain ⟨phase, present⟩ := originalAttemptIdentity r (Nat.succ_le_of_lt later) found
  have takes := originalStopRetiresAtArrival r label
    ((r.configurationIsImmutable (arrival + 1)).trans configured) present ⟨sameIssue, older⟩
  refine ⟨takes.2.1, ?_⟩
  rw [takes.2.2]
  exact Nat.le_trans onTime (Nat.add_le_add_left bounds _)

theorem originalRetirement (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (b : Boundary) : Retirement r b := by
  constructor
  · intro n stop arrival id a feed found sameIssue older running k afterArrival still
    have details := feed
    obtain ⟨_, later, _, label, bounds, onTime⟩ := details
    have retired := (originalRetiresAtBoundedFeed r configured feed found sameIssue older).1
    have beforeRetired : k < arrival + 2 := by
      by_cases early : k < arrival + 2
      · exact early
      · exact (still (arrival + 2) (by omega) (by omega) retired).elim
    have arrivalBound := Nat.le_trans onTime (Nat.add_le_add_left bounds _)
    by_cases arrivalSample : k = arrival
    · subst k
      exact arrivalBound
    · have nextSample : k = arrival + 1 := by omega
      subst k
      have ingest := (r.ingressAt arrival _ label).ingressEffects.2
      rw [ingest]
      exact arrivalBound
  · intro n stop arrival id a feed found sameIssue older running
    have before : n < arrival := feed.2.1
    obtain ⟨retired, onTime⟩ := originalRetiresAtBoundedFeed r configured feed found sameIssue older
    exact ⟨arrival + 2, by omega, onTime, retired⟩

theorem staleViewLeavesOldAttempt {s t : RuleRunner.State} {p stop id attempt cursor status epoch}
    (step : RuleRunner.Step { gap := .losesGapSnapshot } s p (.applyStop stop) t)
    (tracked : s.gap = some cursor) (disconnected : cursor.connected = false)
    (seen : cursor.observed.issues stop.stopped.issue = some (status, epoch))
    (oldView : epoch ≤ attempt.key.epoch)
    (present : (world s).daemon.attempts id = some attempt) :
    (world t).daemon.attempts id = some attempt ∧ (timed t).now = (timed s).now := by
  obtain ⟨_, _, applied, _, _⟩ := step.appliesObservedStop
  let truncated := { stop with newEpoch := min stop.newEpoch epoch }
  have read : ({ gap := .losesGapSnapshot } : Rules).stopFromView s stop = truncated := by
    simp [RuleRunner.Rules.stopFromView, RuleRunner.Rules.stopGap, tracked, disconnected, seen, truncated]
  rw [read] at applied
  have notOlder : ¬ NativeTiming.retires truncated attempt := by
    intro older
    exact Nat.not_lt_of_le (Nat.le_trans (Nat.min_le_right _ _) oldView) older.2
  refine ⟨?_, ?_⟩
  · change t.fleet.fleet.engine.world.daemon.attempts id = some attempt
    rw [applied, NativeTiming.applyStopExactly _ _ _ _ present, ite_eq_right notOlder]
  · exact (congrArg (fun f : TimedFleet.State => f.now) applied).trans
      (NativeTiming.applyStopFramesDispatch _ _).2

#print axioms staleViewLeavesOldAttempt

#print axioms originalRetirement

#print axioms originalStopRetiresAtArrival

end Engine.V7.Contracts.Proofs.R12a
