import Cores.Workflow.HandOffEndsWait

/-!
# OpenTwice: a busy agent's held start opens its start obligation twice

`waitAgent` here is the copy's `waitAgent` with one change: the `Open` of the held start's obligation
is emitted twice. `awaitAgent` and `step` are the copy's (the free branch ending the task's wait, LEGION
2026-12-18 08:34Z), calling it. `refutes` shows that `OpenOnce` does not hold of this `step`, by the
hand-off of task `a`'s implementer start: the second `Open` follows no trigger, since `expects` reads
the effect before it, which is that `Open` and not the `await_agent`. `control`: on a free hand-off
and on the two stale traces of `HandOffEndsWait` no start is held, and the plant is the copy.

Until `NoStop` (LEGION 81211bb4 and the copy at `57f5eba3`) this fault was planted on the notice
obligation of a stop: a failed step with no step to return to stopped its task and opened the
notice twice. No step stops a task now, and no effect opens a notice obligation, so the fault moved
to the other trigger that opens an obligation of its own.
-/

namespace Workflow.Faults.OpenTwice

/-- The copy's `waitAgent`, opening the start obligation twice. -/
def waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : Stepping := Id.run do
  let mut st := mootAgentTask st t.id Core.EntrySuperseded
  let claim := start.claim
  let o : Owe := { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, movedBack := start.movedBack,
    report := start.report, reason := start.reason, failed := start.failed }
  let a := agentOfStep step claim
  let identity : AgentWaitIdentity :=
    { generation := st.s.generation, since, agent := a.planned, claimAgent := a.claim }
  let (id, next) := emit st { (default : Effect) with kind := EffectAwaitAgent, owe := o, agentWait := identity }
  st := next
  let w : AgentWaiter := { generation := identity.generation, task := t.id, place := t.«at», role := step.role,
                           claim, agent := identity.agent, claimAgent := identity.claimAgent,
                           since := identity.since, episode := id, childrenHeld := false, start := o }
  st := { st with s.agentWaiters := put st.s.agentWaiters w fun a b =>
    (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode) }
  let (ti, _) := taskIndex st.s.tasks t.id
  st := { st with s.tasks := putTask st.s.tasks ti { t with wait := WaitAgent } }
  let opened : Core.Open := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := id,
                              owner := st.s.owner, workLimit := Core.StartBound, «until» := 0 }
  st := (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2
  return (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2

/-- The copy's `awaitAgent`, calling the faulted `waitAgent`. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  let mut since := at_
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
    if w.episode == 0 then
      since := w.since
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

/-- The control: the copy opens the start obligation once, the fault twice, on the same hand-off. -/
theorem unchanged :
    (Workflow.step (C5Witness.busyAt2) (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] ∧
    (step (C5Witness.busyAt2) (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen, EffectOpen] := by
  decide +kernel

/-- The control: where no start is held (a free hand-off, and the two stale traces, whose free branch ends the task's
wait), the plant is the copy. -/
theorem control :
    step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart) =
        Workflow.step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart) ∧
      step HandOffEndsWait.stale1 HandOffEndsWait.hand = Workflow.step HandOffEndsWait.stale1 HandOffEndsWait.hand ∧
      step HandOffEndsWait.owedStale1 HandOffEndsWait.hand =
        Workflow.step HandOffEndsWait.owedStale1 HandOffEndsWait.hand := by
  decide +kernel

theorem refutes : ¬ OpenOnce step := by
  intro h
  obtain ⟨j, hj, o, hji, he, -⟩ :=
    (h (C5Witness.busyAt2) (NewAwaitAgent 300 C5Witness.implStart)).2.1 2 (by decide +kernel) (by decide +kernel)
  obtain rfl : j = 1 := by omega
  have hn : expects (C5Witness.busyAt2)
      ((step (C5Witness.busyAt2) (NewAwaitAgent 300 C5Witness.implStart)).2.getD 1 default) = none := by
    decide +kernel
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at hn
  rw [hn] at he
  cases he

/-- info: 'Workflow.Faults.OpenTwice.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.OpenTwice.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.OpenTwice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.OpenTwice
