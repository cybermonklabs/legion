import Cores.Workflow.LegacyWaitsTable

/-!
# LegacyWaitUnconverted: a legacy wait the migration did not convert, held at no step, cleared, let through, or cleared at place 0

The loader contract on migrated rows (`LegacyWaits.Migrated`, LEGION's migration of 2026-12-18 18:18Z, with the changes
agreed at 20:37Z and 20:46Z) and the migration's statements (`LegacyWaits.MigrationKeeps`, `MigrationRefuses`) exclude
five shapes, each planted here with its control. File:line is at `infra-3570/cof-next` 9b1fa1c3 unless another tree is
named.

- The unconverted wait (`LegacyWaitsTable.free`): the row the release before #10082 left, which loads as `Wait = agent`
  and no waiter. With no held start, the hand-on changes nothing (`handOn_inert`), so no run of agent-available facts
  and start work points ever releases it (`never_released`). Without the contract, `HoldContract.backed` fails on it
  (`refutes_unconverted`).
- A hold at no step (`LegacyWaitsTable.retroHeld`): the retro the loader reads at place 0 given a held start of the
  migrated shape. The hold is stale at once, so `backed` fails on it even with every other clause of the contract
  (`refutes_held_no_step`).
- The cleared retro (`clearRetroWaits`, the migration's (B) at a56b9307, its `up.sql:124-129`, on a retro at a place
  its line holds): the task runs at its retro waiting for nothing, with no run and no owed start. The state meets the
  contract and is backed, yet no agent-available fact, settle or start work point moves it, and it keeps its agent from
  another task's start (`retro_cleared_stuck`). The migration lost the wait: `refutes_retro_cleared` refutes
  `MigrationKeeps` against it. 9b1fa1c3 holds it (`up.sql:144-164`).
- The place-0 wait let through (`migrateWaits` with neither the refusal nor the clear): the retro beside the merge,
  which the loader reads as place 0 (`line.go:76-100`), left waiting. No hold of it is valid, so the output keeps a
  wait at no place its line holds: `refutes_place0_unrefused` refutes `MigrationKeeps`.
- The place-0 retro cleared (`migrateRows` with no record place read as a retro, the migration at a56b9307): it writes
  where 9b1fa1c3 raises (`up.sql:156-162`), and the task it clears runs at place 0 waiting for nothing, which no event
  moves (`place0_cleared_stuck`). `refutes_place0_cleared` refutes `MigrationRefuses`. Main never writes such a wait
  (`giveRetroBesideMerge` enqueues the retro through `openRetroOn`, `workflow/retro.go:428-452` on main), and the
  loader drops a waiter below place 1 (`settle_inputs.go:113-116`).

`controls`: the migrated states meet the contract and are backed, and the agent-available fact releases the migrated
wait, while the unconverted state stays as it is over the same fact; the copy's migration writes nothing at the
place-0 retro and migrates the retro at a place its line holds, held, which the fact releases
(`LegacyWaitsTable.retro_held_released`). `copy_backs` (`migrated_backed`), `copy_keeps` (`migrate_keeps`) and
`copy_refuses` (`migrate_refuses`) are the rules.
-/

namespace Workflow.Faults.LegacyWaitUnconverted

open Workflow Workflow.LegacyWaits Workflow.LegacyWaitsTable

instance (t : Task) : Decidable (AgentWaiting t) := by unfold AgentWaiting; infer_instance

/-! ## The hand-on releases only held starts -/

/-- With no held start, a start pass changes nothing. -/
theorem startPass_nil {st : Stepping} {g : Int64} {p : Option WorkPoint} (h : st.s.agentWaiters = []) :
    startPass st g p = st := by
  unfold startPass
  simp [h]

/-- With no held start, the start passes (`startPasses`) change nothing. -/
theorem startPasses_nil {st : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : st.s.agentWaiters = []) :
    startPasses g p n st = st :=
  StartPasses.startPasses_induct (P := fun y => y = st) g p (fun y hy => by subst hy; exact startPass_nil h) n st rfl

/-- With no held start, the hand-on (`agentAvailable`) changes nothing and emits nothing. -/
theorem handOn_inert (s : State) (h : s.agentWaiters = []) (at_ : Core.Time) (g : Int64) (p : Option WorkPoint) :
    agentAvailable s at_ g p = (s, []) := by
  unfold agentAvailable
  simp only [h]
  split <;> simp_all [startPasses_nil]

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

/-- The migration's (B) at a56b9307 (its `up.sql:124-129`) on one row: a converted row at a retro has its wait
cleared. -/
def clearRetro (s : State) (t : Task) : Task :=
  if legacyAt s t && (stepAt t t.«at»).1.phase == Retro then { t with wait := "" } else t

/-- The migration's (B) at a56b9307 on a retro at a place its line holds: each converted row at a retro has its wait
cleared, and the rest are migrated as the copy reads it (`migrateWaits`). -/
def clearRetroState (s : State) : State := migrateWaits { s with tasks := s.tasks.map (clearRetro s) }
def clearRetroWaits (s : State) : Option State := some (clearRetroState s)

/-- The cleared retro of `LegacyWaitsTable.retroLegacy`. -/
def retroCleared : State := clearRetroState retroLegacy

/-- The planted output is stuck: it meets the contract and is backed, yet no agent-available fact, settle or start
work point moves it or emits anything, and it keeps its agent from another task's start. -/
theorem retro_cleared_stuck :
    Migrated retroCleared ∧ Backed retroCleared ∧ retroCleared.tasks = [c] ∧ isStepPlace c 2 = false ∧
      (stepAt c 2).2 = true ∧ step retroCleared avail = (retroCleared, []) ∧
      step retroCleared (NewSettle 600) = (retroCleared, []) ∧ step retroCleared startPoint = (retroCleared, []) ∧
      agentBusy retroCleared q implStep "LEG-7/i" = true := by
  decide +kernel

/-! ## The place-0 retro, let through or cleared -/

/-- The place-0 wait let through: the held starts written, with neither the refusal nor the clear. -/
def letThrough (s : State) : Option State := some (migrateWaits s)

/-- The place-0 retro cleared: the migration at a56b9307, which reads no record place as a retro to raise at. -/
def clearPlace0 : State → Option State := migrateRows fun _ => false

/-- The cleared place-0 retro of `LegacyWaitsTable.retro`. -/
def place0Cleared : State := migrateWaits { retro with tasks := retro.tasks.map clearOffLine }

/-- The planted output is stuck: task `r` runs at place 0 waiting for nothing, and no agent-available fact, settle or
start work point moves it or emits anything. -/
theorem place0_cleared_stuck :
    clearPlace0 retro = some place0Cleared ∧ taskWaits place0Cleared = [("x", "done", ""), ("r", "running", "")] ∧
      step place0Cleared avail = (place0Cleared, []) ∧ step place0Cleared (NewSettle 600) = (place0Cleared, []) ∧
      step place0Cleared startPoint = (place0Cleared, []) := by
  decide +kernel

/-! ## The rules, the facts, the controls and the refutations -/

/-- The rule under the contract: `migrated_backed`. -/
theorem copy_backs : ContractBacks := migrated_backed

/-- The migration's rules: `migrate_keeps` and `migrate_refuses`, whatever the record's places. -/
theorem copy_keeps : ∀ retroAt : Task → Bool, MigrationKeeps (migrateRows retroAt) := migrate_keeps
theorem copy_refuses : ∀ retroAt : Task → Bool, MigrationRefuses retroAt (migrateRows retroAt) := migrate_refuses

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
      (retroLegacy.tasks.map (·.id)).Nodup ∧ retroLegacy.lastEffect + 1 ≠ 0 ∧
      { c with wait := WaitAgent } ∈ retroLegacy.tasks ∧ AgentWaiting { c with wait := WaitAgent } ∧
      (stepAt { c with wait := WaitAgent } c.«at»).2 = true ∧
      { c with wait := WaitAgent } ∉ (clearRetroState retroLegacy).tasks ∧
      (retro.tasks.map (·.id)).Nodup ∧ retro.lastEffect + 1 ≠ 0 ∧ WaitOffLine (migrateWaits retro) ∧
      r ∈ retro.tasks ∧ AgentWaiting r ∧ (stepAt r r.«at»).2 = false ∧ retroKind r = true ∧
      clearPlace0 retro ≠ none := by
  decide +kernel

/-- The controls: the migrated states meet the contract and are backed; the agent-available fact releases the migrated
wait and leaves the unconverted state as it is; the copy's migration writes nothing at the place-0 retro, and migrates
the retro at a place its line holds, which it keeps waiting, held, and the fact releases. -/
theorem controls :
    Migrated freeM ∧ Backed freeM ∧ kinds (run step freeM [avail]) = released ∧ run step free [avail] = (free, []) ∧
      migrateRows retroKind retro = none ∧ migrateRows retroKind retroLegacy = some retroHeldAtPlace ∧
      { c with wait := WaitAgent } ∈ retroHeldAtPlace.tasks ∧ Migrated retroHeldAtPlace ∧ Backed retroHeldAtPlace ∧
      kinds (run step retroHeldAtPlace [avail]) =
        [("close", "LEG-7/c/2/implementer/agent-wait", "started"), ("owe_task", "c", ""),
          ("open", "LEG-7/c/2/implementer/1", "")] := by
  decide +kernel

theorem refutes_unconverted : ¬ BackedWithoutContract := fun h => facts.2.2.2.1 (h free facts.1)

theorem refutes_held_no_step : ¬ BackedWithoutStep :=
  fun h => facts.2.2.2.2.2.2.1 (h retroHeld facts.2.2.2.2.1 facts.2.2.2.2.2.2.2.1)

/-- The cleared retro breaks the migration's statement: the retro at a place its line holds no longer waits. -/
theorem refutes_retro_cleared : ¬ MigrationKeeps clearRetroWaits := by
  obtain ⟨-, -, -, -, -, -, -, -, hN, h0, hmem, hw, hst, hgone, -⟩ := facts
  exact fun h => hgone ((h retroLegacy _ hN h0 rfl).2 _ hmem hw hst).1

/-- The place-0 wait let through breaks the migration's statement: its output keeps a wait at no place its line
holds. -/
theorem refutes_place0_unrefused : ¬ MigrationKeeps letThrough := by
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, hN, h0, hoff, -⟩ := facts
  exact fun h => (h retro _ hN h0 rfl).1 hoff

/-- The place-0 retro cleared breaks the refusal: the migration writes at a retro wait its line holds no place for. -/
theorem refutes_place0_cleared : ¬ MigrationRefuses retroKind clearPlace0 := by
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hmem, hw, hst, hr, hsome⟩ := facts
  exact fun h => hsome (h retro ⟨r, hmem, hw, hst, hr⟩)

/-- info: 'Workflow.Faults.LegacyWaitUnconverted.copy_backs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_backs
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.copy_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_refuses
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.never_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms never_released
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.retro_cleared_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_cleared_stuck
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.place0_cleared_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms place0_cleared_stuck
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
/-- info: 'Workflow.Faults.LegacyWaitUnconverted.refutes_place0_cleared' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms refutes_place0_cleared

end Workflow.Faults.LegacyWaitUnconverted
