import Cores.Acceptance.Workflow.Transport

/-!
# W-D2 (the acceptance worker's review, `infra-6532/accept-core` e1dda6a7): the waiter an `AwaitAgent` records

The worker's three mutants of `Cores/AcceptCore/Workflow/AwaitStartState.lean`, copied with their fixtures. Each
emits the copy's effects and records a held start that is not the one the rule records, and each satisfied
`AwaitAgentHoldsStart` as it stood:

1. `wrongEpisode`: the waiter takes episode 7 where the `await_agent` has id 1, so the obligation that `Open` opens
   never closes, and a close names an episode never opened. CLOSED by `w.episode = g.id`.
2. `lateSince`: the waiter takes the event's time as its `Since`, losing the queue place the engine's kept wait of no
   episode gave it (doc.go "Rules of Step", AwaitAgent); on `sQ` the copy starts `a` first and the mutant starts `c`.
   CLOSED by `w.since = g.agentWait.since`, since the mutant moves the waiter and not the effect.
3. `dropsReport`: the waiter's start keeps no `Report`, so the start, when it starts, owes the task with no report.
   CLOSED by `w.start = handedStart e.agentStart` (N2).

`forgetsWait`, the worker's control, records no waiter at all; the statement's `∃ w ∈ AgentWaiters` refuses it.
`facts` keeps the worker's own readings of the three cases.
-/

namespace AccWf.AwaitStartStateClosed

open Workflow

/-! ## 1. The waiter's Episode, and 3. its Start -/

/-- Task `a`'s implementer start at place 2, carrying the planner's report. -/
def reportA : Handoff := { (default : Handoff) with version := 1, role := Planner, head := "h2", body := "plan" }

def startA : Owe := { C5Witness.implStart with report := reportA }

def sA : State := C5Witness.busyAt2

def eA : Event := NewAwaitAgent 300 startA

/-- The copy, but the held start's waiter takes episode 7 where the `await_agent` has id 1. -/
def wrongEpisode (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then
    ({ (step s e).1 with agentWaiters := (step s e).1.agentWaiters.map fun w => { w with episode := 7 } },
      (step s e).2)
  else step s e

/-- The copy, but the held start's waiter keeps no Report of its start. -/
def dropsReport (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then
    ({ (step s e).1 with agentWaiters := (step s e).1.agentWaiters.map fun w => { w with start.report := default } },
      (step s e).2)
  else step s e

/-- The copy, but the held start leaves no waiter: the worker's control. -/
def forgetsWait (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-! ## 2. The waiter's Since -/

def stepX (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }

/-- Task `a` at its implementer step (place 2, agent `x`); task `b` runs under agent `x`; task `c` holds a start on
agent `x` (episode 5, Since 200). The engine kept a wait of no episode for `a` at place 2 since 100. -/
def sQ : State :=
  { C5Witness.busyAt2 with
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

/-- The worker's controls: the copy records the `await_agent`'s id as the waiter's episode, its start with the report
the event handed over, and `a`'s wait from the Since the engine kept (ahead of `c`'s); each mutant records otherwise,
and all four emit the copy's effects. -/
theorem facts :
    (step sA eA).2.map (fun f => (f.kind, f.id)) = [(EffectAwaitAgent, 1), (EffectOpen, 2)] ∧
    (step sA eA).1.agentWaiters.map (·.episode) = [1] ∧
    (wrongEpisode sA eA).1.agentWaiters.map (·.episode) = [7] ∧
    ((step sA eA).1.agentWaiters.headD default).start.report.body = "plan" ∧
    ((dropsReport sA eA).1.agentWaiters.headD default).start.report.body = "" ∧
    (forgetsWait sA eA).1.agentWaiters = [] ∧
    (step sQ eQ).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) = [("a", 100, 7), ("c", 200, 5)] ∧
    (lateSince sQ eQ).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) = [("c", 200, 5), ("a", 300, 7)] := by
  decide +kernel

/-- CLOSED: the waiter's episode is the `await_agent`'s id. -/
theorem refutes_episode : ¬ AwaitAgentHoldsStart wrongEpisode := by
  intro h
  obtain ⟨-, -, -, -, -, g, hg, f, -, w, hw, hk, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hep, -⟩ :=
    h sA eA rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (sA.tasks.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel : (sA.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ sA.agentWaiters, _; decide +kernel) (by decide +kernel)
  have hno : ∀ x ∈ (wrongEpisode sA eA).1.agentWaiters, ∀ y ∈ (wrongEpisode sA eA).2,
      y.kind = EffectAwaitAgent → x.episode ≠ y.id := by decide +kernel
  exact hno w hw g hg hk hep

/-- CLOSED: the waiter's start is the event's own. -/
theorem refutes_report : ¬ AwaitAgentHoldsStart dropsReport := by
  intro h
  obtain ⟨-, -, -, -, -, g, -, f, -, w, hw, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hstart, -⟩ :=
    h sA eA rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (sA.tasks.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel : (sA.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ sA.agentWaiters, _; decide +kernel) (by decide +kernel)
  have hno : ∀ x ∈ (dropsReport sA eA).1.agentWaiters, x.start ≠ handedStart eA.agentStart := by decide +kernel
  exact hno w hw hstart

/-- CLOSED: the waiter's Since is the `await_agent`'s, which the kept wait of no episode gave it. -/
theorem refutes_since : ¬ AwaitAgentHoldsStart lateSince := by
  intro h
  obtain ⟨-, -, -, -, -, g, hg, f, -, w, hw, hk, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hsince, -⟩ :=
    h sQ eQ rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (sQ.tasks.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel : (sQ.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ sQ.agentWaiters, _; decide +kernel) (by decide +kernel)
  have hno : ∀ x ∈ (lateSince sQ eQ).1.agentWaiters, ∀ y ∈ (lateSince sQ eQ).2,
      y.kind = EffectAwaitAgent → x.since ≠ y.agentWait.since := by decide +kernel
  exact hno w hw g hg hk hsince

/-- CLOSED: the control's step records no waiter at all. -/
theorem refutes_forgets : ¬ AwaitAgentHoldsStart forgetsWait := by
  intro h
  obtain ⟨-, -, -, -, -, g, -, f, -, w, hw, -⟩ :=
    h sA eA rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (sA.tasks.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel : (sA.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ sA.agentWaiters, _; decide +kernel) (by decide +kernel)
  have hnil : (forgetsWait sA eA).1.agentWaiters = [] := by
    simp only [forgetsWait, and_self, ↓reduceIte]
  rw [hnil] at hw
  exact absurd hw List.not_mem_nil

/-- info: 'AccWf.AwaitStartStateClosed.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'AccWf.AwaitStartStateClosed.refutes_episode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_episode
/-- info: 'AccWf.AwaitStartStateClosed.refutes_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_report
/-- info: 'AccWf.AwaitStartStateClosed.refutes_since' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_since
/-- info: 'AccWf.AwaitStartStateClosed.refutes_forgets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_forgets

end AccWf.AwaitStartStateClosed
