import Cores.Workflow.Rows.Rerun

/-!
# Review of rule 4: a return may mark another task's stored start fresh

`RerunRule` reads the agent waiters only of an episode the return's own `await_agent` opened. `othersFresh` is the
copy's `returnWork` that also marks the start of every agent waiter of another task fresh. It meets `RerunRule`
and `ReturnWhole` (`othersFresh_rerun`, `othersFresh_whole`); on a state where task `b` waits for an agent while
task `a` fails, `b`'s stored start turns fresh (`control`), and by `agentAvailable_keeps_fresh` every `owe_task` of
`b` the next `agent_available` makes from it begins a new session (`b_starts_fresh`): a fresh agent for a task
that never ran again.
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

theorem othersFresh_rerun : RerunRule othersFresh := by
  intro st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8 h9 h10
  have h := rerun_rule st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8 h9 h10
  simp only [] at h ⊢
  obtain ⟨hA, hB, hC, m, hm, c1, c2, c3, c4, c5, c6, c7, c8, c9, c10⟩ := h
  refine ⟨hA, hB, hC, m, hm, c1, c2, c3, ?_, c5, c6, c7, c8, c9, c10⟩
  intro e he hs hk hno
  obtain ⟨⟨w, hw, hwe⟩, hall⟩ := c4 e he hs hk hno
  refine ⟨⟨_, List.mem_map_of_mem hw, by dsimp only; split <;> exact hwe⟩, fun w' hw' hwe' => ?_⟩
  obtain ⟨w0, hw0, rfl⟩ := List.mem_map.mp hw'
  have hep : w0.episode = e.id := by
    revert hwe'
    dsimp only
    split <;> exact id
  obtain ⟨ht, hf⟩ := hall w0 hw0 hep
  dsimp only
  rw [if_pos ht]
  exact ⟨ht, hf⟩

/-- info: 'Workflow.Faults.ReviewRerunOtherWaiter.othersFresh_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms othersFresh_rerun

/-- Row 5 whole reads no agent waiter: `othersFresh` meets it as the copy does. -/
theorem othersFresh_whole : ReturnWhole othersFresh := return_whole

/-- Task `a` one run again below the limit 2 at the outliner, and task `b` waiting for an agent, its stored start
not fresh. -/
def twoTasks : Stepping :=
  { s := { planState [outliner, implementer] 1 2 with
      tasks := [planTask [outliner, implementer] 1, task "b" [outliner] 1],
      agentWaiters := [{ (default : AgentWaiter) with task := "b", place := 1, episode := 7 }] },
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

end Workflow.Faults.ReviewRerunOtherWaiter
