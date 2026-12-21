import Cores.ProgressLine.Workflow.Proofs

namespace ProgressLine
open _root_.Workflow

/-!
# A repeated `AwaitAgent`

doc.go "AwaitAgent at time t" (lines 389-398): an `AwaitAgent` that takes its start holds it in a wait whose Episode is
its `await_agent` effect's id, of that task, place and Generation. Where a core-owned wait (Episode above 0) of that
task, place and Generation stands and is still valid, an `AwaitAgent` changes nothing; a wait of no episode is one the
next `AwaitAgent` takes the start from again. `await_agent_again` states the same `AwaitAgent` twice: where the first
gave its `await_agent` an id other than 0, the second changes nothing; where the first gave it id 0, the second takes
the start again.
-/

namespace Workflow

namespace AwaitAgentRepeat

set_option linter.unusedSimpArgs false

/-- The copy's guard of an `AwaitAgent` passes: `start`'s task, the first of its id, at index `ti`, runs at `start`'s
place, whose step `step` is of `start`'s Role and Phase on its Claim. -/
def Takes (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  taskIndex s.tasks start.task = (ti, true) ∧ stepAt (s.tasks.getD ti default) start.place = (step, true) ∧
  (s.tasks.getD ti default).«at» = start.place ∧ (s.tasks.getD ti default).state = TaskRunning ∧
  step.role = start.role ∧ step.phase = start.phase ∧ claimOf s (s.tasks.getD ti default) start.place = start.claim

/-- The copy's path of an `AwaitAgent` that takes its start, waiting from `since`. -/
def held (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) : Stepping :=
  waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id)
    (s.tasks.getD ti default) step start since

/-- The free branch's first write (LEGION's rule of 2026-12-18 08:34Z, #10082, applied to the whole branch): the task
at index `ti` waits for nothing. -/
def endWait (s : State) (ti : Nat) : State :=
  { s with tasks := putTask s.tasks ti { s.tasks.getD ti default with wait := "" } }

/-- The copy's path of an `AwaitAgent` whose agent is free and whose start the core does not owe yet: the task's wait
ended (`endWait`), then the start owed at once, by the call the release of its wait makes (`agentAvailable`'s
`enterReady`, `fromAgentWait` true). -/
def owes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) : Stepping :=
  enterReady { s := endWait s ti, effects := [], «at» := at_ } { s.tasks.getD ti default with wait := "" } step
    start.claim start.movedBack start.report start.reason default true start.failed

/-- No claim of the step's agent holds it and no earlier waiter does: the copy's `startBusy` is false. -/
def Free (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  startBusy s (s.tasks.getD ti default) step start.claim = false

/-- The core owes this start already: a task owed at that place and role, on the start's claim. -/
def Owing (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  (s.owed.any fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
    o.role == step.role && o.claim == start.claim) = true

/-- The awaitAgent loop's pass: what the copy's `forIn` body does with one wait. -/
abbrev pass (s : State) (t : Task) (w : AgentWaiter) (p : Option (State × List Effect) × Core.Time) :
    Id (ForInStep (Option (State × List Effect) × Core.Time)) :=
  if (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true then pure (ForInStep.yield (none, p.2))
  else if (w.episode != 0 && invalidAgentWait s w == "") = true then pure (ForInStep.done (some (s, []), p.2))
  else if (w.episode == 0) = true then pure (ForInStep.yield (none, w.since))
  else pure (ForInStep.yield (none, p.2))


theorem pass_none_or (s : State) (t : Task) (l : List AgentWaiter) (b0 : Core.Time) :
    (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = none ∨
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = some (s, []) := by sorry

theorem pass_none (s : State) (t : Task) :
    ∀ (l : List AgentWaiter) (b0 : Core.Time),
      (∀ w ∈ l, w.generation = s.generation → w.task = t.id → w.place = t.«at» → w.episode ≠ 0 →
        invalidAgentWait s w ≠ "") →
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = none
  := by sorry

/-- `l.set i` of the element `l.getD i` holds there is `l`. -/
theorem set_getD_self (l : List Task) (i : Nat) : l.set i (l.getD i default) = l := by sorry

/-- `endWait` changes no task's id. -/
theorem endWait_ids (s : State) (ti : Nat) : (endWait s ti).tasks.map (·.id) = s.tasks.map (·.id) := by sorry

/-- Where the task at `ti` waits for nothing already, `endWait` changes nothing. -/
theorem endWait_idle (s : State) (ti : Nat) (h : (s.tasks.getD ti default).wait = "") : endWait s ti = s := by sorry

section endWaitFields
variable (s : State) (ti : Nat)
@[simp] theorem endWait_runningAgentsKnown : (endWait s ti).runningAgentsKnown = s.runningAgentsKnown := by sorry

@[simp] theorem endWait_runningAgents : (endWait s ti).runningAgents = s.runningAgents := by sorry

@[simp] theorem endWait_ownArchitect : (endWait s ti).ownArchitect = s.ownArchitect := by sorry

@[simp] theorem endWait_owed : (endWait s ti).owed = s.owed := by sorry

@[simp] theorem endWait_agentWaiters : (endWait s ti).agentWaiters = s.agentWaiters := by sorry

@[simp] theorem endWait_generation : (endWait s ti).generation = s.generation := by sorry

@[simp] theorem endWait_lastEffect : (endWait s ti).lastEffect = s.lastEffect := by sorry

@[simp] theorem endWait_openRuns : (endWait s ti).openRuns = s.openRuns := by sorry

@[simp] theorem endWait_runs : (endWait s ti).runs = s.runs := by sorry

@[simp] theorem endWait_issue : (endWait s ti).issue = s.issue := by sorry

@[simp] theorem endWait_owner : (endWait s ti).owner = s.owner := by sorry

end endWaitFields

/-- A task of `endWait s ti` is a task of `s`, or the task at `ti` with its wait ended. -/
theorem mem_endWait {s : State} {ti : Nat} {u : Task} (hu : u ∈ (endWait s ti).tasks) :
    u ∈ s.tasks ∨ u = { s.tasks.getD ti default with wait := "" } := by sorry

/-- Where the core owes the start already, an `AwaitAgent` whose guard passes and whose agent is free changes
nothing but the task's wait, which it ends (`endWait`): the owe is the live start, and a task whose start is owed
waits for nothing (LEGION's rule of 2026-12-18 08:34Z, the free branch ends the wait, applied to the whole branch). -/
theorem awaitAgent_owing (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hf : Free s start ti step) (hO : Owing s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = (endWait s ti, []) := by sorry

/-- Where the core owes the start already and the task waits for nothing, an `AwaitAgent` whose guard passes and
whose agent is free changes nothing. -/
theorem awaitAgent_owing_idle (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hf : Free s start ti step) (hO : Owing s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") (hidle : (s.tasks.getD ti default).wait = "") :
    awaitAgent s at_ start = (s, []) := by sorry

/-- An `AwaitAgent` changes nothing; or, the guard passed and the agent free, ends the task's wait and changes nothing
else where the core owes the start already, else ends the wait and owes its start at once; or, the guard passed and
the agent busy, holds the start in a wait. -/
theorem awaitAgent_cases (s : State) (at_ : Core.Time) (start : Owe) :
    awaitAgent s at_ start = (s, []) ∨
      (∃ (ti : Nat) (step : LineStep), Takes s start ti step ∧ Free s start ti step ∧ Owing s start ti step ∧
        awaitAgent s at_ start = (endWait s ti, [])) ∨
      (∃ (ti : Nat) (step : LineStep), Takes s start ti step ∧ Free s start ti step ∧ ¬ Owing s start ti step ∧
        awaitAgent s at_ start = ((owes s at_ start ti step).s, (owes s at_ start ti step).effects)) ∨
      (∃ (ti : Nat) (step : LineStep) (since : Core.Time), Takes s start ti step ∧ ¬ Free s start ti step ∧
        awaitAgent s at_ start = ((held s at_ start ti step since).s, (held s at_ start ti step since).effects)) := by sorry

/-- Where the guard passes, no valid core-owned wait of that task, place and Generation stands, and the step's
agent is busy, an `AwaitAgent` takes its start along the copy's wait path. -/
theorem awaitAgent_takes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step)
    (hb : ¬ Free s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    ∃ since, awaitAgent s at_ start = ((held s at_ start ti step since).s, (held s at_ start ti step since).effects) := by sorry

/-- Where the guard passes, no valid core-owned wait stands, the agent is free and the core owes no start of that
task at that place and role on that claim, an `AwaitAgent` owes the start at once. -/
theorem awaitAgent_owes (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hf : Free s start ti step) (ho : ¬ Owing s start ti step)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = ((owes s at_ start ti step).s, (owes s at_ start ti step).effects) := by sorry

/-! ## The wait a taken start leaves -/

theorem lastAfter_eq : ∀ (L : Int64) (l : List Owed), lastAfter L l = L + Int64.ofNat l.length
  := by sorry

theorem startWithdrawals_length (issue : String) (gen : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter),
      (startWithdrawals issue gen task by_ last ws).length ≤ ws.length
  := by sorry

theorem startWithdrawals_moot (issue : String) (gen : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (last : Core.EffectID) (ws : List AgentWaiter) (f : Effect),
      f ∈ startWithdrawals issue gen task by_ last ws → f.kind = EffectMoot
  := by sorry

/-- An id the allocator gives after `n` more ids, from a last id at or above 0 that does not wrap, is not 0. -/
theorem id_ne_zero (L : Int64) (n : Nat) (h0 : 0 ≤ L.toInt) (h1 : L.toInt + n < 2 ^ 63 - 1) :
    L + Int64.ofNat n + 1 ≠ 0 := by sorry

/-- The wait `waitAgent q t step start since` holds. -/
def newWait (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : AgentWaiter :=
  { generation := q.s.generation, task := t.id, place := t.«at», role := step.role, claim := start.claim,
    agent := (agentOfStep step start.claim).planned, claimAgent := (agentOfStep step start.claim).claim, since,
    episode := q.s.lastEffect + Int64.ofNat (startWithdrawals q.s.issue q.s.generation t.id Core.EntrySuperseded
      q.s.lastEffect q.s.agentWaiters).length + 1,
    childrenHeld := false,
    start := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed } }

theorem waitAgent_waiters (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent q t step start since).s.agentWaiters =
      put (q.s.agentWaiters.filter (·.task != t.id)) (newWait q t step start since)
        (fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) := by sorry

/-- What the taken start leaves: one wait of the task, of the state's Generation at the start's place, valid by the
stale rule, its Episode the id of the step's one `await_agent`, which the allocator gives after at most one id per
owed task and per held start; and the guard still passes. -/
theorem held_holds (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hT : Takes s start ti step) :
    ∃ w ∈ (held s at_ start ti step since).s.agentWaiters,
      w.generation = (held s at_ start ti step since).s.generation ∧ w.task = start.task ∧ w.place = start.place ∧
      staleWait (held s at_ start ti step since).s w = "" ∧
      (∀ f ∈ (held s at_ start ti step since).effects, f.kind = EffectAwaitAgent → f.id = w.episode) ∧
      (∃ f ∈ (held s at_ start ti step since).effects, f.kind = EffectAwaitAgent) ∧
      (∀ x ∈ (held s at_ start ti step since).s.agentWaiters, x.task = start.task → x = w) ∧
      (∃ n ≤ s.owed.length + s.agentWaiters.length, w.episode = s.lastEffect + Int64.ofNat n + 1) ∧
      Takes (held s at_ start ti step since).s start ti step := by sorry

end AwaitAgentRepeat

open AwaitAgentRepeat

/-! ## The same `AwaitAgent` again -/

/-- doc.go "AwaitAgent at time t", applied twice: the same `AwaitAgent` again changes nothing. `hId` is the copy's
id contract on the input: LastEffect is at or above 0 and the ids this step gives (at most one per owed task, one per
held start, and the `await_agent`'s own) do not wrap past the largest Int64. Under it the first `AwaitAgent` that
takes its start gives its `await_agent`, the wait's Episode, an id above 0, so the wait is core-owned (doc.go
lines 301-303) and still valid when the second comes.

Where the contract comes from, outside this core: a subject's minted id starts at 0 and is only ever written back
from the state the step leaves (`packages/daemon/internal/corerun/apply.go:326-332,389,401-402`), and
`mintedInOrder` (called at `apply.go:389-392`, defined at `apply.go:448-465`) refuses a step whose effect ids do not
rise above the id the subject minted before it, or whose next state's last id falls below one it emitted, because a
reused id would name two effects. `TestAReloadsMintedIsNeverBelowTheHighestCommittedId`
(`packages/daemon/internal/corerun/workflowcore/minted_test.go:10-34`) is its test: it plants a reload whose minted id
is below an open obligation's and fails. So LastEffect at or above 0, and rising, is the runner's rule, not an
assumption of this proof; the Int64 bound is this step's own arithmetic.

S2 restates it to the hand-off that opens a wait (`hw`), since a hand-off whose agent is free owes the start
instead, and the second hand-off of an owed start is `OwedStartNotCheckedAgain` (`awaitAgent_owing`,
`StartHandedOff.owed_not_checked_again`). -/
def AwaitAgentAgainChangesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    0 ≤ s.lastEffect.toInt ∧ s.lastEffect.toInt + s.owed.length + s.agentWaiters.length < 2 ^ 63 - 1 →
    (∃ f ∈ (stepFn s e).2, f.kind = EffectAwaitAgent) →
    stepFn (stepFn s e).1 e = ((stepFn s e).1, [])

/-- The entry a free agent's start makes leaves the start owed, the tasks as `endWait` left them (the task's wait
ended) and the held starts as they were, so the same hand-off again finds it owed. -/
theorem owes_owing (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    (AwaitAgentRepeat.owes s at_ start ti step).s.tasks = (endWait s ti).tasks ∧
    (AwaitAgentRepeat.owes s at_ start ti step).s.agentWaiters = s.agentWaiters ∧
    ((AwaitAgentRepeat.owes s at_ start ti step).s.owed.any fun o => o.task == (s.tasks.getD ti default).id &&
      o.place == (s.tasks.getD ti default).«at» && o.role == step.role &&
      o.claim == start.claim) = true := by sorry

/-- The entry a free agent's start makes writes no `await_agent`: it owes the start, it does not hold it. -/
theorem owes_no_await (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) :
    ∀ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects, g.kind ≠ EffectAwaitAgent := by sorry

/-- A busy agent is a step that reserves one: never a merge. -/
theorem not_free_not_merging {s : State} {start : Owe} {ti : Nat} {step : LineStep}
    (hb : ¬ Free s start ti step) : step.phase ≠ Merging := by sorry

/-- The entry a free agent's start makes owes the start: one `owe_task` among its effects. -/
theorem owes_owe_task (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hm : step.phase ≠ Merging) :
    ∃ g ∈ (AwaitAgentRepeat.owes s at_ start ti step).effects, g.kind = EffectOweTask := by sorry

theorem await_agent_again_changes_nothing : AwaitAgentAgainChangesNothing step := by sorry

/-- The owed tasks a taken start leaves: the input's, with the ones owed at its place and role withdrawn, so the
start it held is owed no longer. -/
theorem held_owed (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) :
    (held s at_ start ti step since).s.owed =
      s.owed.filter (fun o => !(o.task == (s.tasks.getD ti default).id &&
        o.place == (s.tasks.getD ti default).«at» && o.role == step.role)) := by sorry

/-- The rule's other case: where the first `AwaitAgent` gave its `await_agent` id 0, the wait it left has no
episode, so it is not the core's own and does not stop the next hand-off: the same `AwaitAgent` again judges the
start again, holding it in another wait where its agent is busy, or owing it where the agent is free (S2's rule;
the first hand-off held it, and the wait it left reserves the agent for its own task alone). -/
theorem await_agent_again_takes_at_episode0 (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (h0 : ∃ f ∈ (step s e).2, f.kind = EffectAwaitAgent ∧ f.id = 0) :
    ∃ f ∈ (step (step s e).1 e).2, f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask := by sorry

/-- Task `a`'s implementer start handed over at place 2 of `C5Witness.busyAt2`, where another task's claim runs
under its agent, twice: the input meets the id contract, the first `AwaitAgent` holds the start in a wait whose
`await_agent` has id 1, and the second changes nothing. The same start on a free agent (`C5Witness.at_ 2`) is owed
at once instead (`C5.await_agent_free_coverage`), and the second hand-off of that owed start changes nothing
(`StartHandedOff.owed_not_checked_again`). -/
theorem await_agent_twice_coverage :
    0 ≤ C5Witness.busyAt2.lastEffect.toInt ∧
    C5Witness.busyAt2.lastEffect.toInt + C5Witness.busyAt2.owed.length + C5Witness.busyAt2.agentWaiters.length <
      2 ^ 63 - 1 ∧
    (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] ∧
    ((step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.getD 0 default).id = 1 ∧
    step (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).1 (NewAwaitAgent 300 C5Witness.implStart) =
      ((step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).1, []) := by sorry

end Workflow

end ProgressLine
