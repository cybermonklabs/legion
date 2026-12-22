import Engine.Historical.Timers

namespace Engine

private def both : State :=
  let s := stalledRun.state 14
  { s with
    daemon := { s.daemon with sessions := put s.daemon.sessions 1 (some ⟨0, .worker, .running⟩) }
    agent := { s.agent with reports := put s.agent.reports 1 (some .stillWorking) } }

private def marks (architect worker : Nat) : Table SessionId Nat :=
  put (put (fun _ => none) 0 (some architect)) 1 (some worker)

private theorem sameKey [DecidableEq Key] (xs : Table Key Value) (k : Key) (v w : Option Value) :
    put (put xs k v) k w = put xs k w := by
  funext i
  by_cases h : i = k <;> simp [put, h]

private theorem architectMark (a b c : Nat) : put (marks a b) 0 (some c) = marks c b := by
  funext i
  by_cases h : i = 0 <;> by_cases j : i = 1 <;> simp_all [marks, put]

private def initial : TimerState := {
  engine := both
  turnActive := put (put (fun _ => none) 0 (some true)) 1 (some true)
  lastOutput := marks 0 0
  lastLifecycle := marks 0 0
}

private def atOne : TimerState := { initial with now := 1 }
private def due : TimerState := { atOne with now := 2 }
private def noticed : TimerState := { due with workerNotice := put due.workerNotice 1 (some 0) }
private def kept : TimerState := { noticed.lifecycle 0 with
  dispositions := put noticed.dispositions (1, 0) (some .keepRunning) }

private def liveTimer : Watchdog := { basis := .lifecycle, limit := 2 }
private def rawTimer : Watchdog := { basis := .output, limit := 2 }

/-- Both sessions can act, the worker's deadline expires, and the architect
    answers the single notice by letting the worker run. -/
theorem keepRunningPrefix :
    TimerStep liveTimer initial .agent (.lifecycle 1 (.report 1 .stillWorking)) initial ∧
    TimerStep liveTimer initial .daemon .tick atOne ∧
    TimerStep liveTimer atOne .daemon .tick due ∧
    TimerStep liveTimer due .daemon (.stalled 1 0 0) noticed ∧
    TimerStep liveTimer noticed .agent (.resolve 0 1 0 .keepRunning) kept := by
  constructor
  · have step := TimerStep.lifecycle (w := liveTimer) initial 1 (.report 1 .stillWorking) both
        (.report .stillWorking) (.reportAgain both 1 0 .worker .stillWorking rfl rfl)
    simpa [initial, marks, TimerState.lifecycle, TimerState.output, sameKey] using step
  · exact ⟨.tick initial, .tick atOne,
      .workerStalled due 1 0 rfl (by decide) ⟨rfl, by decide, by decide⟩,
      .resolve noticed 0 1 0 0 .keepRunning ⟨rfl, rfl⟩ rfl rfl rfl⟩

private def cycle (time architectOutput workerOutput : Nat) : TimerState := {
  kept with
  now := time
  lastOutput := marks architectOutput workerOutput
  lastLifecycle := marks architectOutput 0
}

def keptWorkerBoundary (n : Nat) : TimerState := cycle (2 + n) (2 + n) (2 + n)
private def afterTick (n : Nat) : TimerState := cycle (2 + n + 1) (2 + n) (2 + n)
private def afterOutput (n : Nat) : TimerState := cycle (2 + n + 1) (2 + n) (2 + n + 1)

theorem keptWorkerStartsCycle : TimerStep liveTimer kept .agent (.output 1) (keptWorkerBoundary 0) := by
  have outputMatches : put kept.lastOutput 1 (some kept.now) = marks 2 2 := by
    change put (put (marks 0 0) 0 (some 2)) 1 (some 2) = _
    rw [architectMark]
    exact sameKey _ _ _ _
  have lifecycleMatches : kept.lastLifecycle = marks 2 0 := architectMark 0 0 2
  change TimerStep liveTimer kept .agent (.output 1)
    { kept with lastOutput := marks 2 2, lastLifecycle := marks 2 0 }
  rw [← outputMatches, ← lifecycleMatches]
  exact .output kept 1 rfl

/-- Each cycle advances time, has worker output without worker lifecycle progress,
    and emits a fresh architect report with the same judgement as before. -/
theorem keptWorkerCycle (w : Watchdog) (n : Nat) :
    TimerStep w (keptWorkerBoundary n) .daemon .tick (afterTick n) ∧
    TimerStep w (afterTick n) .agent (.output 1) (afterOutput n) ∧
    TimerStep w (afterOutput n) .agent (.lifecycle 0 (.report 0 .stillWorking))
      (keptWorkerBoundary (n + 1)) := by
  refine ⟨.tick _, ?_, ?_⟩
  · have step := TimerStep.output (w := w) (afterTick n) 1 rfl
    simpa [afterTick, afterOutput, cycle, TimerState.output, marks, sameKey] using step
  · have step := TimerStep.lifecycle (w := w) (afterOutput n) 0 (.report 0 .stillWorking) kept.engine
        (.report .stillWorking) (.reportAgain both 0 0 .architect .stillWorking rfl rfl)
    simpa [keptWorkerBoundary, afterOutput, cycle, TimerState.lifecycle,
      TimerState.output, architectMark, Nat.add_assoc] using step

private theorem cycleHasNoDue (t a b : Nat) (near : t < a + 2) :
    ¬ liveTimer.due (cycle t a b) 0 .architect ∧ ¬ liveTimer.due (cycle t a b) 1 .worker := by
  constructor
  · intro pending
    change liveTimer.nudgeDue (cycle t a b) 0 ∨ liveTimer.askDue (cycle t a b) 0 at pending
    rcases pending with nudge | ask
    · have limit : a + 2 ≤ t := nudge.2.1
      omega
    · obtain ⟨sent, recorded, _⟩ := ask.2
      cases recorded
  · intro blocked
    have unseen : (cycle t a b).workerNotice 1 ≠ some (liveTimer.baseline (cycle t a b) 1) := blocked.2.2
    exact unseen rfl

/-- Every state in the unbounded cycle is unresolved, with neither another
    notice for the same worker stall nor an architect nudge or ask due. -/
theorem keptWorkerNeverResolves (n : Nat) :
    ∀ s ∈ [keptWorkerBoundary n, afterTick n, afterOutput n],
      s.engine.dispatch.status 0 = some .in_progress ∧ s.waitsForPerson 0 = false ∧
      ¬ liveTimer.due s 0 .architect ∧ ¬ liveTimer.due s 1 .worker := by
  intro s member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl
  · exact ⟨rfl, rfl, cycleHasNoDue (2 + n) (2 + n) (2 + n) (by omega)⟩
  · exact ⟨rfl, rfl, cycleHasNoDue (2 + n + 1) (2 + n) (2 + n) (by omega)⟩
  · exact ⟨rfl, rfl, cycleHasNoDue (2 + n + 1) (2 + n) (2 + n + 1) (by omega)⟩

/-- Positive and negative controls check the same overdue worker and notice key. -/
theorem stalledNoticeControls : liveTimer.workerDue due 1 ∧
    ¬ ({ liveTimer with notifyWorkerStall := false } : Watchdog).workerDue due 1 ∧
    ¬ rawTimer.workerDue (keptWorkerBoundary 0) 1 := by
  refine ⟨⟨rfl, by decide, by decide⟩, ?_, ?_⟩
  · intro blocked
    cases blocked.1
  · intro blocked
    exact (by decide : ¬ 2 + 2 ≤ 2) blocked.2.1

end Engine
