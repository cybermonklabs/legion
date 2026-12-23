import Engine.Contracts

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
    congrArg RuleRunner.State.fleet ingest
  have fleetAfter : (r.state (arrival + 2)).fleet = NativeTiming.applyStop (r.state arrival).fleet stop :=
    applied.2.2.1.trans (congrArg (fun f => NativeTiming.applyStop f stop) fleetBefore)
  refine ⟨handle, ?_, ?_⟩
  · change (r.state (arrival + 2)).fleet.fleet.engine.world.daemon.attempts id = _
    rw [fleetAfter, NativeTiming.applyStopExactly _ _ _ _ present, if_pos older]
  · exact (congrArg (fun f : TimedFleet.State => f.now) fleetAfter).trans
      (NativeTiming.applyStopFramesDispatch _ _).2

#print axioms originalStopRetiresAtArrival

end Engine.V7.Contracts.Proofs.R12a
