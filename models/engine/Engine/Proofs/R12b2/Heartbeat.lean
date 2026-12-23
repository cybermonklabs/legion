import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

private def workerKey : EscalationKey := ⟨17, 3⟩

private def beforeHeartbeat : RuleRunner.State := {
  fleet := { now := 8, fleet := { engine := { world := { daemon := {
    attempts := put (fun _ => none) 5 (some ⟨workerKey, .worker, .running⟩)
    clocks := put (put (fun _ => none) 6 (some 7)) 5 (some 4) } } } } }
  merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {}, spent := fun _ => 12 } }

/-- A real heartbeat from attempt 5 at sample 8 cannot extend its progress
clock, which was last set at 4. The clock-reset mutant changes only that clock. -/
theorem heartbeatClockFork :
    ∃ before after : RuleRunner.State,
      RuleRunner.Step Original before .agent (.workerClock (.heartbeat 5)) before ∧
      RuleRunner.Step { fleet := .restartsWorkerProgressOnHeartbeat }
        before .agent (.workerClock (.heartbeat 5)) after ∧
      (world before).daemon.clocks 5 = some 4 ∧ (world after).daemon.clocks 5 = some 8 ∧
      (world after).daemon.clocks 6 = some 7 ∧
      (world after).dispatch.obligations = (world before).dispatch.obligations ∧
      after.native.spent = before.native.spent := by
  let badRules : Rules := { fleet := .restartsWorkerProgressOnHeartbeat }
  let s := beforeHeartbeat
  let next : RuleRunner.State := { s with fleet := badRules.afterWorkerClock s.fleet (.heartbeat 5) }
  have step : NativeWorker.Step {} s.native.spent s.native.sessionProvenance s.native.workers s.fleet
      .agent (.heartbeat 5) s.native.workers s.fleet := .heartbeat _ _ 5 workerKey rfl
  have good : RuleRunner.Step Original s .agent (.workerClock (.heartbeat 5)) s :=
    .workerClock _ {} rfl step (by intro i h; cases h)
  have bad : RuleRunner.Step badRules s .agent (.workerClock (.heartbeat 5)) next :=
    .workerClock _ {} rfl step (by intro i h; cases h)
  exact ⟨s, next, good, bad, rfl, rfl, rfl, rfl, rfl⟩

theorem changedHeartbeatRefutesDeadlines {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id key} (running : (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (heartbeat : b.stillWorking n id)
    (changed : (world (r.state (n + 1))).daemon.clocks id ≠ (world (r.state n)).daemon.clocks id) :
    ¬ Deadlines r b := by
  intro deadlines
  exact changed ((deadlines.2.2.2.2.2 n id key running).2 (Or.inl heartbeat)).2

#print axioms changedHeartbeatRefutesDeadlines
#print axioms heartbeatClockFork

end Engine.V7.Proofs.R12b2
