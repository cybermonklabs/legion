import Cores.Workflow.LegacyWaitsTable

/-!
# LegacyWaitUnconverted: a legacy wait the migration did not convert, held at no step, cleared, or let through

The loader contract on migrated rows (`LegacyWaits.Migrated`, LEGION's migration of 2026-12-18 18:18Z, with the changes
agreed at 20:37Z and 20:46Z) and the migration's statement (`LegacyWaits.MigrationKeeps`) exclude four shapes, each
planted here with its control:

- The unconverted wait (`LegacyWaitsTable.free`): the row the release before #10082 left, which loads as `Wait = agent`
  and no waiter. With no held start, the hand-on changes nothing (`handOn_inert`), so no run of agent-available facts
  and start work points ever releases it (`never_released`). Without the contract, `HoldContract.backed` fails on it
  (`refutes_unconverted`).
- A hold at no step (`LegacyWaitsTable.retroHeld`): the retro the loader reads at place 0 given a held start of the
  migrated shape. The hold is stale at once, so `backed` fails on it even with every other clause of the contract
  (`refutes_held_no_step`).
- The cleared retro (`clearRetroWaits`, the migration's (B) at a56b9307, `up.sql:124-129`, on a retro at a place its
  line holds): the task runs at its retro waiting for nothing, with no run and no owed start. The state meets the
  contract and is backed, yet no agent-available fact, settle or start work point moves it, and it keeps its agent from
  another task's start (`retro_cleared_stuck`). The migration lost the wait: `refutes_retro_cleared` refutes
  `MigrationKeeps` against it.
- The place-0 wait let through (`MigrationKeepsUnrefused`): the retro beside the merge, which the loader reads as place
  0 (`line.go:76-90`), migrated with no refusal. No hold of it is valid, so no migration of it keeps it held:
  `refutes_place0_unrefused` refutes the statement without the refusal against the copy's own `migrateWaits`. The
  migration refuses the row (LEGION 20:46Z); main never writes one (`giveRetroBesideMerge` enqueues the retro through
  `openRetroOn`, `workflow/retro.go:428-452` on main; `waitForAgent`'s only callers are
  `workflow/effects_starts.go:149` and `:612` on main), and the loader drops a waiter below place 1
  (`settle_inputs.go:113-116` at a56b9307).

`controls`: the migrated states meet the contract and are backed, and the agent-available fact releases the migrated
wait, while the unconverted state stays as it is over the same fact; the refusal names the place-0 wait and passes the
retro at a place its line holds, which the copy's migration keeps, held, and the fact releases
(`LegacyWaitsTable.retro_held_released`). `copy_backs` (`migrated_backed`) and `copy_keeps` (`migrate_keeps`) are the
rules.
-/

namespace Workflow.Faults.LegacyWaitUnconverted

open Workflow Workflow.LegacyWaits Workflow.LegacyWaitsTable

instance (t : Task) : Decidable (AgentWaiting t) := by unfold AgentWaiting; infer_instance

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

/-! ## The cleared retro -/

/-- The migration's (B) at a56b9307 (`up.sql:124-129`) on one row: a converted row at a retro has its wait cleared. -/
def clearRetro (s : State) (t : Task) : Task :=
  if legacyAt s t && (stepAt t t.«at»).1.phase == Retro then { t with wait := "" } else t

/-- The migration's (B) at a56b9307 on a retro at a place its line holds: each converted row at a retro has its wait
cleared, and the rest are migrated as the copy reads it (`migrateWaits`). -/
def clearRetroWaits (s : State) : State := migrateWaits { s with tasks := s.tasks.map (clearRetro s) }

/-- The cleared retro of `LegacyWaitsTable.retroLegacy`. -/
def retroCleared : State := clearRetroWaits retroLegacy

/-- The planted output is stuck: it meets the contract and is backed, yet no agent-available fact, settle or start
work point moves it or emits anything, and it keeps its agent from another task's start. -/
theorem retro_cleared_stuck :
    Migrated retroCleared ∧ Backed retroCleared ∧ retroCleared.tasks = [c] ∧ isStepPlace c 2 = false ∧
      (stepAt c 2).2 = true ∧ step retroCleared avail = (retroCleared, []) ∧
      step retroCleared (NewSettle 600) = (retroCleared, []) ∧ step retroCleared startPoint = (retroCleared, []) ∧
      agentBusy retroCleared q implStep "LEG-7/i" = true := by
  decide +kernel

/-! ## The rules, the facts, the controls and the refutations -/

/-- The rule under the contract: `migrated_backed`. -/
theorem copy_backs : ContractBacks := migrated_backed

/-- The migration's rule: `migrate_keeps`. -/
theorem copy_keeps : MigrationKeeps migrateWaits := migrate_keeps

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
        ∃ w ∈ retroHeld.agentWaiters, MigratedHold retroHeld t w) ∧
      (retroLegacy.tasks.map (·.id)).Nodup ∧ retroLegacy.lastEffect + 1 ≠ 0 ∧ ¬ WaitOffLine retroLegacy ∧
      { c with wait := WaitAgent } ∈ retroLegacy.tasks ∧ AgentWaiting { c with wait := WaitAgent } ∧
      { c with wait := WaitAgent } ∉ (clearRetroWaits retroLegacy).tasks ∧
      (retro.tasks.map (·.id)).Nodup ∧ retro.lastEffect + 1 ≠ 0 ∧ r ∈ retro.tasks ∧ AgentWaiting r ∧
      ¬ ∃ j < (migrateWaits retro).agentWaiters.length, HeldStartOf (migrateWaits retro) r j := by
  decide +kernel

/-- The controls: the migrated states meet the contract and are backed; the agent-available fact releases the migrated
wait and leaves the unconverted state as it is; the refusal names the place-0 wait and passes the retro at a place its
line holds, which the copy's migration keeps waiting, held, and the fact releases. -/
theorem controls :
    Migrated freeM ∧ Backed freeM ∧ kinds (run step freeM [avail]) = released ∧ run step free [avail] = (free, []) ∧
      WaitOffLine retro ∧ ¬ WaitOffLine retroLegacy ∧ { c with wait := WaitAgent } ∈ (migrateWaits retroLegacy).tasks ∧
      Migrated (migrateWaits retroLegacy) ∧ Backed (migrateWaits retroLegacy) ∧
      kinds (run step (migrateWaits retroLegacy) [avail]) =
        [("close", "LEG-7/c/2/implementer/agent-wait", "started"), ("owe_task", "c", ""),
          ("open", "LEG-7/c/2/implementer/1", "")] := by
  decide +kernel

theorem refutes_unconverted : ¬ BackedWithoutContract := fun h => facts.2.2.2.1 (h free facts.1)

theorem refutes_held_no_step : ¬ BackedWithoutStep :=
  fun h => facts.2.2.2.2.2.2.1 (h retroHeld facts.2.2.2.2.1 facts.2.2.2.2.2.2.2.1)

/-- The cleared retro breaks the migration's statement: the retro at a place its line holds, which the migration does
not refuse, no longer waits. -/
theorem refutes_retro_cleared : ¬ MigrationKeeps clearRetroWaits := by
  obtain ⟨-, -, -, -, -, -, -, -, hN, h0, hoff, hmem, hw, hgone, -⟩ := facts
  exact fun h => hgone (h retroLegacy hN h0 hoff _ hmem hw).1

/-- The place-0 wait let through breaks the statement without the refusal, even for the copy's own migration: no hold
of a wait at no place its line holds is valid. -/
theorem refutes_place0_unrefused : ¬ MigrationKeepsUnrefused migrateWaits := by
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, hN, h0, hmem, hw, hnone⟩ := facts
  exact fun h => hnone (h retro hN h0 r hmem hw).2

/-- info: 'Workflow.Faults.LegacyWaitUnconverted.copy_backs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_backs
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.never_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms never_released
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.retro_cleared_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_cleared_stuck
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.facts' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_unconverted' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_unconverted
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_held_no_step' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_held_no_step
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_retro_cleared' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_retro_cleared
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_place0_unrefused' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_place0_unrefused

end Workflow.Faults.LegacyWaitUnconverted
