import Cores.Workflow.Rows.Rerun

/-!
# Review of rule 4: a return may mark another task's stored start fresh

At 8dde7084 `RerunRule` read the agent waiters only of an episode the return's own `await_agent` opened.
`othersFresh` is the copy's `returnWork` that also marks the start of every agent waiter of another task fresh. The
review at 9be6a081 proved it met that statement (`othersFresh_rerun`): it keeps every waiter of the failed task, the
only ones the statement read (`markOthers_own`). It meets `ReturnWhole` (`othersFresh_whole`). On a state where task
`b` waits for an agent while task `a` fails, `b`'s stored start turns fresh (`control`), and by
`agentAvailable_keeps_fresh` every `owe_task` of `b` the next `agent_available` makes from it begins a new session
(`b_starts_fresh`): a fresh agent for a task that never ran again.

`RerunRule` now keeps every agent wait of another task, and refuses `othersFresh` (`refutes`). The state carries
`LastEffect` 7, so that `b`'s episode 7 is an id already minted (`IdsBelow`, which the statement now takes).
-/

namespace Workflow.Faults.ReviewRerunOtherWaiter

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- Every agent waiter of a task other than `id` holds a start that begins a new session. -/
def markOthers (id : String) (ws : List AgentWaiter) : List AgentWaiter :=
  ws.map fun w => if w.task = id then w else { w with start.fresh := true }

/-- The copy's `returnWork`, then `markOthers` for the failed task. -/
def othersFresh (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) : Stepping :=
  { returnWork st ti returnTo carried reason round ended worked with
    s.agentWaiters := markOthers (st.s.tasks.getD ti default).id
      (returnWork st ti returnTo carried reason round ended worked).s.agentWaiters }

/-- `markOthers` keeps every agent waiter of `id`, the only ones the waiter clause of 8dde7084 read. -/
theorem markOthers_own (id : String) (ws : List AgentWaiter) (w : AgentWaiter) (hw : w ∈ markOthers id ws)
    (ht : w.task = id) : w ∈ ws := by
  obtain ⟨w0, hw0, rfl⟩ := List.mem_map.mp hw
  by_cases h0 : w0.task = id
  · simp only [h0, ↓reduceIte]
    exact hw0
  · simp only [h0, ↓reduceIte] at ht

/-- Row 5 whole reads no agent waiter: `othersFresh` meets it as the copy does. -/
theorem othersFresh_whole : ReturnWhole othersFresh := return_whole

/-- `b`'s agent wait: at place 1, episode 7, its start not fresh. -/
def bWait : AgentWaiter := { (default : AgentWaiter) with task := "b", place := 1, episode := 7 }

/-- Task `a` one run again below the limit 2 at the outliner, and task `b` waiting for an agent, its stored start
not fresh; the last id minted is 7. -/
def twoTasks : Stepping :=
  { s := { planState [outliner, implementer] 1 2 with
      tasks := [planTask [outliner, implementer] 1, task "b" [outliner] 1],
      agentWaiters := [bWait], lastEffect := 7 },
    effects := [], «at» := 200 }

/-- The control: `a`'s run again reaches the limit and starts fresh under both; the copy keeps `b`'s stored start
as it was, `othersFresh` marks it. -/
theorem control :
    (returnWork twoTasks 0 0 default "" false default default).effects.countP (freshStart "a") = 1 ∧
    (othersFresh twoTasks 0 0 default "" false default default).effects.countP (freshStart "a") = 1 ∧
    ((returnWork twoTasks 0 0 default "" false default default).s.agentWaiters.filter (·.task == "b")).map
      (·.start.fresh) = [false] ∧
    ((othersFresh twoTasks 0 0 default "" false default default).s.agentWaiters.filter (·.task == "b")).map
      (·.start.fresh) = [true] := by
  decide

/-- Every agent waiter of `b` that `othersFresh` leaves holds a fresh start. -/
theorem b_waiters_fresh :
    ∀ w ∈ (othersFresh twoTasks 0 0 default "" false default default).s.agentWaiters, w.task = "b" →
      w.start.fresh = true := by
  decide

/-- Through the proved `agentAvailable_keeps_fresh`: each `owe_task` of `b` that `agent_available` makes from the
state `othersFresh` leaves begins a new session. -/
theorem b_starts_fresh (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    ∀ e ∈ (agentAvailable (othersFresh twoTasks 0 0 default "" false default default).s at_ g point).2,
      e.kind = EffectOweTask → e.owe.task = "b" → e.owe.fresh = true := by
  intro e he hk ht
  obtain ⟨w, hw, hwt, hf⟩ := agentAvailable_keeps_fresh _ at_ g point e he hk
  rw [hf]
  exact b_waiters_fresh w hw (hwt.trans ht)

/-- The statement refuses `othersFresh`: `b`'s wait, of another task than `a`, is gone from the waiters as it was. -/
theorem refutes : ¬ RerunRule othersFresh := by
  intro h
  have hw := (h twoTasks 0 0 default "" false default default (by decide) (by decide) (by decide) (by decide)
    (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide) (fun h => absurd h (by decide))
    (by decide) (by decide) (by decide) (by decide)).2.2.2.1 bWait (by decide)
  have hin : bWait ∈ (othersFresh twoTasks 0 0 default "" false default default).s.agentWaiters :=
    hw.mpr (by decide)
  exact absurd (b_waiters_fresh bWait hin rfl) (by decide)

/-- info: 'Workflow.Faults.ReviewRerunOtherWaiter.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReviewRerunOtherWaiter
