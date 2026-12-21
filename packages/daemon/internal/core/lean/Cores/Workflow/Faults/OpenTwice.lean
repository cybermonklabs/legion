import Cores.Workflow.C5Answers

/-!
# OpenTwice: a busy agent's held start opens its start obligation twice

`waitAgent` here is the copy's `waitAgent` with one change: the `Open` of the held start's obligation
is emitted twice. `awaitAgent` and `step` are the copy's, calling it. `refutes` shows that `OpenOnce`
does not hold of this `step`, by the hand-off of task `a`'s implementer start: the second `Open`
follows no trigger, since `expects` reads the effect before it, which is that `Open` and not the
`await_agent`.

Until `NoStop` (LEGION 81211bb4 and the copy at `57f5eba3`) this fault was planted on the notice
obligation of a stop: a failed step with no step to return to stopped its task and opened the
notice twice. No step stops a task now, and no effect opens a notice obligation, so the fault moved
to the other trigger that opens an obligation of its own.
-/

namespace Workflow.Faults.OpenTwice

/-- The copy's `waitAgent`, opening the start obligation twice. -/
def waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : Stepping := Id.run do
  let mut st := Workflow.mootAgentTask st t.id Core.EntrySuperseded
  let identity := agentOfStep step start.claim
  let owed : Owe := { (default : Owe) with
    claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
    movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed }
  let (held, st') := emit st { (default : Effect) with
    kind := EffectAwaitAgent, owe := owed,
    agentWait := { generation := st.s.generation, since, agent := identity.planned, claimAgent := identity.claim } }
  st := st'
  let opened := { (default : Effect).open with
    kind := "start", subject := startSubject st.s.issue t.id t.«at» step.role, episode := held,
    owner := st.s.owner, workLimit := Core.StartBound, «until» := 0 }
  st := (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2
  st := (emit st { (default : Effect) with kind := EffectOpen, «open» := opened }).2
  let waiter : AgentWaiter :=
    { generation := st.s.generation, task := t.id, place := t.«at», role := step.role, claim := start.claim,
      agent := identity.planned, claimAgent := identity.claim, since, episode := held, childrenHeld := false,
      start := owed }
  st := { st with
    s.agentWaiters := put st.s.agentWaiters waiter
      (fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)),
    s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with wait := WaitAgent } }
  return st

/-- The copy's `awaitAgent`, calling the faulted `waitAgent`. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then
    return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok2) := stepAt t start.place
  if !ok2 || t.«at» != start.place || t.state != TaskRunning || step.role != start.role ||
      step.phase != start.phase || claimOf s t t.«at» != start.claim then
    return (s, [])
  let mut found : Option (State × List Effect) := none
  let mut since := at_
  for w in s.agentWaiters do
    if found.isSome then
      continue
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      found := some (s, [])
    else if w.episode == 0 then
      since := w.since
  match found with
  | some r => return r
  | none =>
    let st : Stepping := { s, effects := [], «at» := at_ }
    let st := Workflow.mootOwed st
      (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    let st := Workflow.forgetRunningAgent st t.id
    let st := waitAgent st t step start since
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

theorem refutes : ¬ OpenOnce step := by
  intro h
  let s := C5Witness.busyAt2
  let e := NewAwaitAgent 300 C5Witness.implStart
  have hi : 2 < (step s e).2.length := by decide +kernel
  have hkind : ((step s e).2[2]'hi).open.kind ≠ ObligationRound := by decide +kernel
  obtain ⟨j, hj, o, hji, he, -⟩ :=
    ((h s e).2.1 2 hi (by decide +kernel)).resolve_right (fun hr => hkind hr.kind)
  obtain rfl : j = 1 := by omega
  have hn : expects (C5Witness.busyAt2)
      ((step (C5Witness.busyAt2) (NewAwaitAgent 300 C5Witness.implStart)).2.getD 1 default) = none := by
    decide +kernel
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at hn
  rw [hn] at he
  cases he

/-- info: 'Workflow.Faults.OpenTwice.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.OpenTwice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.OpenTwice
