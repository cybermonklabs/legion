import Cores.Workflow.HandOffEndsWait

/-!
# AwaitLosesSince: an `AwaitAgent` whose held start loses its place in the queue

`awaitAgent` here is the copy's `awaitAgent` (the free branch ending the task's wait, LEGION 2026-12-18 08:34Z) with one
change: it does not take the Since of the wait of no episode the engine kept for the start's task, place and
generation, so the held start and its `await_agent` wait from the event's time, and the held start stands behind every
held start older than the event. `step` is the copy's but at an `AwaitAgent`, where it calls it. The held start and its
`await_agent` carry the same Since, so the clause that ties one to the other holds of it. `refutes` shows that
`AwaitAgentHoldsStart` does not hold of it, by the clause from
`doc.go:398-400` ("from the Since of a wait of no episode the engine kept for that task, place and Generation, which
keeps its place in the queue and leaves, and from t where none is"): on `legacyQ`, task `a`'s kept wait of no episode
has Since 100, and the fault holds `a`'s start from the event's time 300, behind task `c`'s held start of Since 200
(`fires`), where the copy holds it from 100, ahead of `c`'s (`unchanged`).

`keepsLegacy` is the copy's `step` with another change: where an `AwaitAgent` holds its start, the task's waits of no
episode stay in `AgentWaiters` beside it. On `legacyQ` every wait it leaves is the copy's or one of the input's
(`fires_kept_legacy`), which the statement's last clause allows; `refutes_kept_legacy` shows that the clause from
`doc.go:398` ("its earlier waits withdrawn") refuses it.

`control`: where no kept wait of no episode stands (a busy and a free hand-off, and the two stale traces of
`HandOffEndsWait`, whose free branch ends the task's wait), the plant is the copy.
-/

namespace Workflow.Faults.AwaitLosesSince

open C5Witness

/-- The copy's `awaitAgent` without `since := w.Since`: the held start waits from the event's time. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  let since := at_
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if !startBusy s t step start.claim then
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (st.s, st.effects)
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- The copy, but where an `AwaitAgent` holds its start, the task's waits of no episode stay in `AgentWaiters`, each
at its place in the queue. -/
def keepsLegacy (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent && !(Workflow.step s e).2.isEmpty then
    ({ (Workflow.step s e).1 with
        agentWaiters := (s.agentWaiters.filter (fun w => w.task == e.agentStart.task && w.episode == 0)).foldl
          (fun ws w => put ws w fun a b =>
            (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode))
          (Workflow.step s e).1.agentWaiters },
      (Workflow.step s e).2)
  else Workflow.step s e

def stepX (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }

/-- Task `a` at its implementer step (place 2, agent `x`); task `b` runs under agent `x`; task `c` holds a start on
agent `x` (episode 5, Since 200). The engine kept a wait of no episode for `a` at place 2 since 100. -/
def legacyQ : State :=
  { at_ 2 with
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

/-- Task `a`'s implementer start handed over at time 300. -/
def handed : Event := NewAwaitAgent 300 implStart

/-- The control: the copy holds `a`'s start from the Since 100 of its kept wait, ahead of `c`'s held start, and its
`await_agent` carries that Since. -/
theorem unchanged :
    (Workflow.step legacyQ handed).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) =
      [("a", 100, 7), ("c", 200, 5)] ∧
    ((Workflow.step legacyQ handed).2.filter (·.kind == EffectAwaitAgent)).map (·.agentWait.since) = [100] := by
  decide +kernel

/-- The fault fires there: it holds `a`'s start from the event's time, behind `c`'s, and its `await_agent` carries
that time; it emits the copy's kinds of effect. -/
theorem fires :
    (step legacyQ handed).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) =
      [("c", 200, 5), ("a", 300, 7)] ∧
    ((step legacyQ handed).2.filter (·.kind == EffectAwaitAgent)).map (·.agentWait.since) = [300] ∧
    (step legacyQ handed).2.map (·.kind) = (Workflow.step legacyQ handed).2.map (·.kind) := by
  decide +kernel

/-- The control: where no kept wait of no episode stands, the plant is the copy, on a busy and a free hand-off and on
the two stale traces, whose free branch ends the task's wait. -/
theorem control :
    step busyAt2 (NewAwaitAgent 300 implStart) = Workflow.step busyAt2 (NewAwaitAgent 300 implStart) ∧
      step (C5Witness.at_ 2) (NewAwaitAgent 300 implStart) =
        Workflow.step (C5Witness.at_ 2) (NewAwaitAgent 300 implStart) ∧
      step HandOffEndsWait.stale1 HandOffEndsWait.hand = Workflow.step HandOffEndsWait.stale1 HandOffEndsWait.hand ∧
      step HandOffEndsWait.owedStale1 HandOffEndsWait.hand =
        Workflow.step HandOffEndsWait.owedStale1 HandOffEndsWait.hand := by
  decide +kernel

theorem refutes : ¬ AwaitAgentHoldsStart step := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, w, hw, -, -, -, -, -, -, -, -, -, -, -, -, htask, -, -, -, -, -, -, -, -, hsince,
      -⟩ :=
    h legacyQ handed rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (legacyQ.tasks.getD 0 default)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ legacyQ.agentWaiters, _; decide +kernel) (by decide +kernel)
  rcases hsince with ⟨w0, hw0, -, ht0, -, -, hs⟩ | ⟨hnone, -⟩
  · have hno : ∀ x ∈ (step legacyQ handed).1.agentWaiters, x.task = (legacyQ.tasks.getD 0 default).id →
        ∀ y ∈ legacyQ.agentWaiters, y.task = (legacyQ.tasks.getD 0 default).id → x.since ≠ y.since := by
      decide +kernel
    exact hno w hw htask w0 hw0 ht0 hs
  · exact hnone (legacyQ.agentWaiters.headD default) (by decide +kernel) (by decide +kernel)

/-- The second fault fires at the same input: it leaves `a`'s kept wait of no episode beside its held start, where the
copy leaves the held start alone (`unchanged`), and emits the copy's effects; every wait it leaves is the copy's or
one of the input's. -/
theorem fires_kept_legacy :
    (keepsLegacy legacyQ handed).1.agentWaiters.map (fun w => (w.task, w.since, w.episode)) =
      [("a", 100, 0), ("a", 100, 7), ("c", 200, 5)] ∧
    (keepsLegacy legacyQ handed).2 = (Workflow.step legacyQ handed).2 ∧
    ∀ x ∈ (keepsLegacy legacyQ handed).1.agentWaiters,
      x ∈ (Workflow.step legacyQ handed).1.agentWaiters ∨ x ∈ legacyQ.agentWaiters := by
  decide +kernel

theorem refutes_kept_legacy : ¬ AwaitAgentHoldsStart keepsLegacy := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, w, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hleaves,
      -⟩ :=
    h legacyQ handed rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (legacyQ.tasks.getD 0 default)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ legacyQ.agentWaiters, _; decide +kernel) (by decide +kernel)
  have htwo : ∃ x ∈ (keepsLegacy legacyQ handed).1.agentWaiters, ∃ y ∈ (keepsLegacy legacyQ handed).1.agentWaiters,
      x.task = (legacyQ.tasks.getD 0 default).id ∧ y.task = (legacyQ.tasks.getD 0 default).id ∧ x ≠ y := by
    decide +kernel
  obtain ⟨x, hx, y, hy, hxt, hyt, hne⟩ := htwo
  exact hne ((hleaves x hx hxt).trans (hleaves y hy hyt).symm)

/-- info: 'Workflow.Faults.AwaitLosesSince.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.AwaitLosesSince.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.AwaitLosesSince.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.AwaitLosesSince.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.AwaitLosesSince.fires_kept_legacy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fires_kept_legacy
/--
info: 'Workflow.Faults.AwaitLosesSince.refutes_kept_legacy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_kept_legacy

end Workflow.Faults.AwaitLosesSince
