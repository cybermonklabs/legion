import Cores.Workflow.LegacyWaitsTable

/-!
# LegacyWaitUnconverted: a legacy wait the migration did not convert, or held at no step

The loader contract on migrated rows (`LegacyWaits.Migrated`, LEGION's migration of 2026-12-18 18:18Z) excludes two
shapes, each planted here with its control:

- The unconverted wait (`LegacyWaitsTable.free`): the row the release before #10082 left, which loads as `Wait = agent`
  and no waiter. With no held start, the hand-on changes nothing (`handOn_inert`), so no run of agent-available facts
  and start work points ever releases it (`never_released`). Without the contract, `HoldContract.backed` fails on it
  (`refutes_unconverted`).
- A hold at no step (`LegacyWaitsTable.retroHeld`): the retro the loader reads at place 0 given a held start of the
  migrated shape instead of a cleared wait. The hold is stale at once, so `backed` fails on it even with every other
  clause of the contract (`refutes_held_no_step`).

`controls`: the migrated states meet the contract, are backed, and the agent-available fact releases the migrated wait,
while the unconverted state stays as it is over the same fact; `copy_backs` is the rule under the contract
(`migrated_backed`).
-/

namespace Workflow.Faults.LegacyWaitUnconverted

open Workflow Workflow.LegacyWaits Workflow.LegacyWaitsTable

/-! ## The hand-on releases only held starts -/

/-- With no held start, the hand-on (`agentAvailable`) changes nothing and emits nothing. -/
theorem handOn_inert (s : State) (h : s.agentWaiters = []) (at_ : Core.Time) (g : Int64) (p : Option WorkPoint) :
    agentAvailable s at_ g p = (s, []) := by
  unfold agentAvailable
  simp only [h]
  split <;> simp_all

/-- An agent-available fact, or a held start's work point. -/
def HandOn (e : Event) : Prop := e.kind = EventAgentAvailable ∨ e.kind = EventWorkPoint ∧ e.point.kind = "start"

theorem step_handOn_inert (s : State) (h : s.agentWaiters = []) (e : Event) (he : HandOn e) : step s e = (s, []) := by
  rcases he with hk | ⟨hk, hp⟩
  · simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, handOn_inert s h]
  · simp [step, hk, hp, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
      EventSettle, EventSettleStart, EventWorkPoint, handOn_inert s h]

/-- A run of events from `s`: the state it leaves and every effect, in order. -/
def run (f : State → Event → State × List Effect) : State → List Event → State × List Effect
  | s, [] => (s, [])
  | s, e :: es => ((run f (f s e).1 es).1, (f s e).2 ++ (run f (f s e).1 es).2)

/-- An unconverted wait is never released: from a state with no held start, every run of agent-available facts and
start work points leaves it as it is and emits nothing. -/
theorem never_released (s : State) (h : s.agentWaiters = []) :
    ∀ es : List Event, (∀ e ∈ es, HandOn e) → run step s es = (s, [])
  | [], _ => rfl
  | e :: es, hes => by
    have he1 := step_handOn_inert s h e (hes e List.mem_cons_self)
    have ih := never_released s h es fun e' he' => hes e' (List.mem_cons_of_mem _ he')
    simp only [run, he1, ih, List.append_nil]

/-! ## The rule, the facts, the controls and the refutations -/

/-- The rule under the contract: `migrated_backed`. -/
theorem copy_backs : ContractBacks := migrated_backed

/-- `HoldContract.backed` without the contract on migrated rows. -/
def BackedWithoutContract : Prop := ∀ s : State, (s.tasks.map (·.id)).Nodup → Backed s

/-- `HoldContract.backed` with every clause of the contract but its step clause: each running task that waits for its
agent holds a start of the migrated shape. -/
def BackedWithoutStep : Prop :=
  ∀ s : State, (s.tasks.map (·.id)).Nodup →
    (∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → ∃ w ∈ s.agentWaiters, MigratedHold s t w) → Backed s

theorem facts :
    (free.tasks.map (·.id)).Nodup ∧ free.agentWaiters = [] ∧ ¬ Migrated free ∧ ¬ Backed free ∧
      (retroHeld.tasks.map (·.id)).Nodup ∧ ¬ Migrated retroHeld ∧ ¬ Backed retroHeld ∧
      (∀ t ∈ retroHeld.tasks, t.state = TaskRunning → t.wait = WaitAgent →
        ∃ w ∈ retroHeld.agentWaiters, MigratedHold retroHeld t w) := by
  decide +kernel

/-- The controls: the migrated states meet the contract and are backed; the agent-available fact releases the migrated
wait and leaves the unconverted state as it is; the cleared retro meets the contract. -/
theorem controls :
    Migrated freeM ∧ Backed freeM ∧ kinds (run step freeM [avail]) = released ∧ run step free [avail] = (free, []) ∧
      Migrated retroM ∧ Backed retroM := by
  decide +kernel

theorem refutes_unconverted : ¬ BackedWithoutContract := fun h => facts.2.2.2.1 (h free facts.1)

theorem refutes_held_no_step : ¬ BackedWithoutStep :=
  fun h => facts.2.2.2.2.2.2.1 (h retroHeld facts.2.2.2.2.1 facts.2.2.2.2.2.2.2)

/-- info: 'Workflow.Faults.LegacyWaitUnconverted.copy_backs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_backs
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.never_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms never_released
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.facts' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_unconverted' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_unconverted
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_held_no_step' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_held_no_step

end Workflow.Faults.LegacyWaitUnconverted
