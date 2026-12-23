import Engine.NativeDrainControls

namespace Engine.V7.RuleRunner.AdmissionReleaseControl

open Engine.V6 TimedFleet

private def mutant : Rules := { admission := .dropsStoppedSlotRelease }
private def releaseEvent (id : Nat) : TimedFleet.Event := .base (.admission (.release id))

/-- The selected gate cannot run this ordinary release, even after a later
stale-grant refusal. The dormant original rule still permits it. -/
theorem exactStoppedReservationKeepsOnlyMutantSlot
    (s : State) (next : TimedFleet.State) {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (id : Nat) (res : Admission.Reservation) (row : Issue) (stop : StopReceipt)
    (issued : s.fleet.fleet.grants id = some res) (occupied : res ∈ s.fleet.fleet.occupied)
    (seen : s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row)
    (marked : row.stopped = some stop) (sameRun : stop.stopped = res.key) :
    ({} : Rules).permitsNativeFleet s (releaseEvent id) next ∧
    ¬ mutant.permitsNativeFleet s (releaseEvent id) next ∧
    ¬ mutant.permitsNativeGap s (.fleet (releaseEvent id)) next := by
  have blocked : ¬ mutant.permitsNativeFleet s (releaseEvent id) next := by
    intro enabled
    simp only [Rules.permitsNativeFleet, releaseEvent, configured] at enabled
    exact enabled.2 ⟨res, row, stop, issued, occupied, seen, marked, sameRun⟩
  exact ⟨by simp [Rules.permitsNativeFleet, releaseEvent, configured, Rules.allowsNormal, quiet], blocked,
    by simpa only [Rules.permitsNativeGap, configured] using blocked⟩

theorem noPlainOrTrackedStoppedRelease
    {s t : State} {limits : NativeTiming.Limits} (configured : s.native.limits = some limits)
    (quiet : s.native.pendingInput = none) {id : Nat} {res : Admission.Reservation} {row : Issue} {stop : StopReceipt}
    (issued : s.fleet.fleet.grants id = some res) (occupied : res ∈ s.fleet.fleet.occupied)
    (seen : s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row)
    (marked : row.stopped = some stop) (sameRun : stop.stopped = res.key) :
    ¬ Step mutant s .daemon (.fleet (releaseEvent id)) t ∧
    ¬ Step mutant s .daemon (.gap (.fleet (releaseEvent id))) t := by
  constructor
  · intro actual
    cases actual <;>
      exact (exactStoppedReservationKeepsOnlyMutantSlot s _ configured quiet id res row stop issued occupied
        seen marked sameRun).2.1 (by assumption)
  · intro actual
    cases actual
    exact (exactStoppedReservationKeepsOnlyMutantSlot s _ configured quiet id res row stop issued occupied
      seen marked sameRun).2.2 (by assumption)

/-- A stop for another run does not block a release, and neither does a
missing stop marker. This tests that the gate is not a global release mask. -/
theorem onlyMatchingStopBlocksRelease (s : State) (next : TimedFleet.State)
    {limits : NativeTiming.Limits} (configured : s.native.limits = some limits)
    (quiet : s.native.pendingInput = none) (id : Nat)
    (unrelated : ∀ res row stop, s.fleet.fleet.grants id = some res → res ∈ s.fleet.fleet.occupied →
      s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row → row.stopped = some stop →
      stop.stopped ≠ res.key) :
    mutant.permitsNativeFleet s (releaseEvent id) next := by
  simp only [Rules.permitsNativeFleet, releaseEvent, configured]
  refine ⟨by simp [Rules.allowsNormal, quiet], ?_⟩
  rintro ⟨res, row, stop, issued, occupied, seen, marked, sameRun⟩
  exact unrelated res row stop issued occupied seen marked sameRun

#print axioms noPlainOrTrackedStoppedRelease
#print axioms onlyMatchingStopBlocksRelease

#print axioms exactStoppedReservationKeepsOnlyMutantSlot

end Engine.V7.RuleRunner.AdmissionReleaseControl
