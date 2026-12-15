import Cores.AcceptCore.Workflow.AwaitTransport

/-!
# An `AwaitAgent` that holds the start with the right effects but records the wrong wait

doc.go:389-398 (and 105-110, 280-285): an `AwaitAgent` that takes its start "waits for its agent as a move's busy
entry waits (await_agent with its open, the task's Wait "agent", its earlier waits withdrawn), from the Since of a
wait of no episode the engine kept for that task, place and Generation, which keeps its place in the queue"; the
waiter AgentWaiters keeps names "for a core-owned waiter its Episode (the await_agent effect's id) and Start (the Owe
payload)". `AwaitAgentHoldsStart` (`C5Answers.lean:31-42`) states only the effects: an `await_agent` of the start's
task, place, role, claim and phase, and one `Open` of kind `start` whose episode is that effect's id. No statement of
the entry states the waiter the step records. `AwaitAgentAgainChangesNothing` forces only that some still-valid
waiter of that task, place and generation stands after the step (a step that records none, or one `staleWait` finds
stale, takes the start again at the second `AwaitAgent`, and `AwaitAgentHoldsStart` then asks another open).

Each plant below is `Workflow.step` with one change at one `AwaitAgent` input; each emits the copy's effects and
leaves a waiter the copy's `staleWait` finds valid, so it satisfies `ValidReportAdvances` and all fifteen statements
of `Transport.AllC5` (`*_satisfies_all`):

1. `wrongEpisode`: the waiter's Episode is not the `await_agent`'s id. The start obligation the step opened (episode
   1) is then never closed: at the next `AgentAvailable` the copy's step closes episode 1 `started`; after
   `wrongEpisode` it closes episode 7, which no `Open` opened, and nothing ends episode 1 (`wrong_episode_lost`).
2. `lateSince`: the waiter's Since is the event's time, not the Since of the engine's wait of no episode for that task
   and place, so the start loses its place in the queue: with task `c`'s held start (Since 200) on the same agent, the
   copy starts `a` (Since 100) first once the agent is free; after `lateSince` it starts `c` and `a` waits
   (`late_since_reorders`).
3. `dropsReport`: the waiter's Start keeps no Report. When the start starts, the copy's `owe_task` carries the report
   the engine handed over; after `dropsReport` it carries none (`drops_report_lost`). Whether the runner's own kept
   start (doc.go:283-285) masks this at run time is outside the core: a hypothesis.
-/

namespace AccCoreWf.AwaitStartState

open Workflow AwaitAgentRepeat AccCoreWf.Await

/-! ## 1. The waiter's Episode -/

/-- Task `a`'s implementer start at place 2, carrying the planner's report. -/
def reportA : Handoff := { (default : Handoff) with version := 1, role := Planner, head := "h2", body := "plan" }

def startA : Owe := { C5Witness.implStart with report := reportA }

def sA : State := C5Witness.at_ 2

def eA : Event := NewAwaitAgent 300 startA

/-- The copy, but the held start's waiter takes episode 7 where the `await_agent` has id 1. -/
def wrongEpisode (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then
    ({ (step s e).1 with agentWaiters := (step s e).1.agentWaiters.map fun w => { w with episode := 7 } }, (step s e).2)
  else step s e

theorem wrong_episode_other {s : State} {e : Event} (h : ¬ (s = sA ∧ e = eA)) : wrongEpisode s e = step s e := by
  simp only [wrongEpisode, h, ↓reduceIte]

theorem wrong_episode_at :
    wrongEpisode sA eA =
      ({ (step sA eA).1 with agentWaiters := (step sA eA).1.agentWaiters.map fun w => { w with episode := 7 } },
        (step sA eA).2) := by
  simp only [wrongEpisode, and_self, ↓reduceIte]

/-- The case: the copy emits `await_agent` 1 and the `Open` of episode 1, and records the waiter of episode 1;
`wrongEpisode` emits the same and records episode 7. -/
theorem wrong_episode_facts :
    (step sA eA).2.map (fun f => (f.kind, f.id, f.open.episode)) = [(EffectAwaitAgent, 1, 0), (EffectOpen, 2, 1)] ∧
    (step sA eA).1.agentWaiters.map (·.episode) = [1] ∧ (wrongEpisode sA eA).1.agentWaiters.map (·.episode) = [7] ∧
    (wrongEpisode sA eA).2 = (step sA eA).2 := by
  rw [wrong_episode_at]
  decide +kernel

theorem wrong_episode_satisfies_all : ValidReportAdvances wrongEpisode ∧ AccWf.Transport.AllC5 wrongEpisode := by
  have hk0 : PointKind eA := Or.inl rfl
  have hne : (step sA eA).2 ≠ [] := by decide +kernel
  have H1 : ∀ s e, ¬ (s = sA ∧ e = eA) → wrongEpisode s e = step s e := fun s e h => wrong_episode_other h
  refine ⟨vra_of_point wrongEpisode sA eA (pointKind_not_report hk0) H1, ?_⟩
  refine c5_of_point wrongEpisode sA eA hk0 H1 (by rw [wrong_episode_at]) hne
    (dc_of_point wrongEpisode sA eA H1 fun h => absurd h (by decide)) ?_
  refine again_of_point wrongEpisode sA eA H1 hne fun _ _ => ?_
  rw [wrong_episode_at, wrong_episode_other (by decide +kernel)]
  decide +kernel

/-- The start obligation opened with episode 1 never closes: once the agent is available the copy closes episode 1
`started`; after `wrongEpisode` the step closes episode 7 and emits no close or moot of episode 1. -/
theorem wrong_episode_lost :
    (step (step sA eA).1 (NewAgentAvailable 400 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1) = true ∧
    (step (wrongEpisode sA eA).1 (NewAgentAvailable 400 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 7) = true ∧
    (step (wrongEpisode sA eA).1 (NewAgentAvailable 400 3)).2.all
      (fun f => !(f.kind == EffectClose && f.close.episode == 1) && !(f.kind == EffectMoot && f.moot.episode == 1)) =
      true := by
  rw [wrong_episode_at]
  decide +kernel

/-! ## 2. The waiter's Since -/

def stepX (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }

/-- Task `a` at its implementer step (place 2, agent `x`); task `b` runs under agent `x`; task `c` holds a start on
agent `x` (episode 5, Since 200). The engine kept a wait of no episode for `a` at place 2 since 100. -/
def sQ : State :=
  { C5Witness.at_ 2 with
    tasks := [{ (default : Task) with
                id := "a", «at» := 2, state := TaskRunning,
                line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" }, stepX "i"] },
              { (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := [stepX "j"] },
              { (default : Task) with
                id := "c", «at» := 1, state := TaskRunning, wait := WaitAgent, line := [stepX "k"] }],
    agentWaiters := [
      { (default : AgentWaiter) with
        generation := 3, task := "a", place := 2, role := Implementer, claim := "i", agent := "x", claimAgent := "i",
        since := 100, episode := 0 },
      { (default : AgentWaiter) with
        generation := 3, task := "c", place := 1, role := Implementer, claim := "k", agent := "x", claimAgent := "k",
        since := 200, episode := 5,
        start := { (default : Owe) with
          claim := "k", role := Implementer, task := "c", place := 1, phase := Implementing } }],
    lastEffect := 6 }

def eQ : Event := NewAwaitAgent 300 C5Witness.implStart

/-- The copy, but the held start's waiter takes the event's time as its Since, and its place in the queue by it. -/
def lateSince (s : State) (e : Event) : State × List Effect :=
  if s = sQ ∧ e = eQ then
    ({ (step s e).1 with
        agentWaiters := (step s e).1.agentWaiters.filter (·.task != "a") ++
          ((step s e).1.agentWaiters.filter (·.task == "a")).map fun w => { w with since := e.«at» } },
      (step s e).2)
  else step s e

theorem late_since_other {s : State} {e : Event} (h : ¬ (s = sQ ∧ e = eQ)) : lateSince s e = step s e := by
  simp only [lateSince, h, ↓reduceIte]

theorem late_since_at :
    lateSince sQ eQ =
      ({ (step sQ eQ).1 with
          agentWaiters := (step sQ eQ).1.agentWaiters.filter (·.task != "a") ++
            ((step sQ eQ).1.agentWaiters.filter (·.task == "a")).map fun w => { w with since := eQ.«at» } },
        (step sQ eQ).2) := by
  simp only [lateSince, and_self, ↓reduceIte]

/-- The case: the copy holds `a`'s start from Since 100, ahead of `c`'s; `lateSince` from 300, behind it. -/
theorem late_since_facts :
    (step sQ eQ).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    (step sQ eQ).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) = [("a", 100, 7), ("c", 200, 5)] ∧
    (lateSince sQ eQ).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) = [("c", 200, 5), ("a", 300, 7)] := by
  rw [late_since_at]
  decide +kernel

theorem late_since_satisfies_all : ValidReportAdvances lateSince ∧ AccWf.Transport.AllC5 lateSince := by
  have hk0 : PointKind eQ := Or.inl rfl
  have hne : (step sQ eQ).2 ≠ [] := by decide +kernel
  have H1 : ∀ s e, ¬ (s = sQ ∧ e = eQ) → lateSince s e = step s e := fun s e h => late_since_other h
  refine ⟨vra_of_point lateSince sQ eQ (pointKind_not_report hk0) H1, ?_⟩
  refine c5_of_point lateSince sQ eQ hk0 H1 (by rw [late_since_at]) hne
    (dc_of_point lateSince sQ eQ H1 fun h => absurd h (by decide)) ?_
  refine again_of_point lateSince sQ eQ H1 hne fun _ _ => ?_
  rw [late_since_at, late_since_other (by decide +kernel)]
  decide +kernel

/-- `b` has passed, so agent `x` is free. -/
def freeB (s : State) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == "b" then { t with state := TaskPassed } else t }

/-- Once agent `x` is free, the copy starts `a`'s start (episode 7) and `c` waits; after `lateSince` the step starts
`c`'s (episode 5) and `a` waits. -/
theorem late_since_reorders :
    (step (freeB (step sQ eQ).1) (NewAgentAvailable 400 3)).2.filterMap
      (fun f => if f.kind == EffectClose then some f.close.episode else none) = [7] ∧
    (step (freeB (lateSince sQ eQ).1) (NewAgentAvailable 400 3)).2.filterMap
      (fun f => if f.kind == EffectClose then some f.close.episode else none) = [5] := by
  rw [late_since_at]
  decide +kernel

/-! ## 3. The waiter's Start -/

/-- The copy, but the held start's waiter keeps no Report of its start. -/
def dropsReport (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then
    ({ (step s e).1 with agentWaiters := (step s e).1.agentWaiters.map fun w => { w with start.report := default } },
      (step s e).2)
  else step s e

theorem drops_report_other {s : State} {e : Event} (h : ¬ (s = sA ∧ e = eA)) : dropsReport s e = step s e := by
  simp only [dropsReport, h, ↓reduceIte]

theorem drops_report_at :
    dropsReport sA eA =
      ({ (step sA eA).1 with agentWaiters := (step sA eA).1.agentWaiters.map fun w => { w with start.report := default } },
        (step sA eA).2) := by
  simp only [dropsReport, and_self, ↓reduceIte]

theorem drops_report_satisfies_all : ValidReportAdvances dropsReport ∧ AccWf.Transport.AllC5 dropsReport := by
  have hk0 : PointKind eA := Or.inl rfl
  have hne : (step sA eA).2 ≠ [] := by decide +kernel
  have H1 : ∀ s e, ¬ (s = sA ∧ e = eA) → dropsReport s e = step s e := fun s e h => drops_report_other h
  refine ⟨vra_of_point dropsReport sA eA (pointKind_not_report hk0) H1, ?_⟩
  refine c5_of_point dropsReport sA eA hk0 H1 (by rw [drops_report_at]) hne
    (dc_of_point dropsReport sA eA H1 fun h => absurd h (by decide)) ?_
  refine again_of_point dropsReport sA eA H1 hne fun _ _ => ?_
  rw [drops_report_at, drops_report_other (by decide +kernel)]
  decide +kernel

/-- When the start starts, the copy owes `a`'s implementer the report the engine handed over; after `dropsReport`
the `owe_task` carries none. -/
theorem drops_report_lost :
    (step (step sA eA).1 (NewAgentAvailable 400 3)).2.filterMap
      (fun f => if f.kind == EffectOweTask then some f.owe.report.body else none) = ["plan"] ∧
    (step (dropsReport sA eA).1 (NewAgentAvailable 400 3)).2.filterMap
      (fun f => if f.kind == EffectOweTask then some f.owe.report.body else none) = [""] := by
  rw [drops_report_at]
  decide +kernel

/-! ## Control: a step that records no waiter at all is caught -/

/-- The copy's state after `eA`, with no waiter. -/
def noWaiter : State := { (step sA eA).1 with agentWaiters := [] }

/-- The copy, but the held start leaves no waiter. -/
def forgetsWait (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then (noWaiter, (step s e).2) else step s e

/-- `AwaitAgentAgainChangesNothing` catches it: the same `AwaitAgent` again takes the start again. This is the check
that the transport above can fail: the plants pass only because each leaves a valid waiter. -/
theorem forgets_wait_refuted : ¬ AccWf.Transport.AllC5 forgetsWait := by
  intro h
  have hag := h.2.2.2.2.2.2.2.2.2.2.2.1 sA eA rfl (by decide +kernel)
  have hat : forgetsWait sA eA = (noWaiter, (step sA eA).2) := by
    simp only [forgetsWait, and_self, ↓reduceIte]
  have hoth : forgetsWait noWaiter eA = step noWaiter eA := by
    have hn : ¬ noWaiter = sA := by decide +kernel
    simp only [forgetsWait, hn, false_and, ↓reduceIte]
  rw [hat] at hag
  dsimp only at hag
  rw [hoth] at hag
  exact absurd (congrArg (fun r => r.2.length) hag) (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitStartState.wrong_episode_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_episode_facts
/--
info: 'AccCoreWf.AwaitStartState.wrong_episode_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms wrong_episode_satisfies_all
/-- info: 'AccCoreWf.AwaitStartState.wrong_episode_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_episode_lost
/-- info: 'AccCoreWf.AwaitStartState.forgets_wait_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forgets_wait_refuted
/-- info: 'AccCoreWf.AwaitStartState.late_since_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_since_facts
/--
info: 'AccCoreWf.AwaitStartState.late_since_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms late_since_satisfies_all
/-- info: 'AccCoreWf.AwaitStartState.late_since_reorders' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_since_reorders
/--
info: 'AccCoreWf.AwaitStartState.drops_report_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drops_report_satisfies_all
/-- info: 'AccCoreWf.AwaitStartState.drops_report_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drops_report_lost

end AccCoreWf.AwaitStartState
