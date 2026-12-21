import Cores.Workflow.AwaitAgentRepeat

/-!
# Legacy waits for an agent, migrated at the deploy of #10082: the loader contract

The release before #10082 kept a task's wait for its agent on its row alone (`step_wait = 'agent'`); migration
`20261217084907_core_agent_wait` gives each such row `agent_wait_effect = 0`, and the loader builds a held start only for
a row whose mark names an open start obligation of the generation (`corerun/workflowcore/settle_inputs.go:136-143`).
Unconverted, such a task loads as `Wait = agent` and no waiter, and nothing releases it: the hand-on releases only held
starts (`Faults/LegacyWaitUnconverted.lean`). File:line is at `infra-3570/cof-next` 9b1fa1c3 unless another tree is
named, and `up.sql` is its `store/migrations/20261218200127_legacy_agent_waits.up.sql`.

LEGION's decision of 2026-12-18 03:49Z converted these waits at the boot, in a core event (`adoptLegacyAgentWaits` at
`infra-6532/legacy-agent-waits` 272041d9). The owner's direction, applied by LEGION at 18:18Z
(dispatch://INFRA-3570/comment/8a197617-1309-4aa1-adce-abf0d0d2c15d), moves the one-time conversion out of the
application into a database migration that writes the converted rows once at the deploy. The copy therefore has no
boot event; it states what the loader gives after that migration (`Migrated`), and the theorems the event established
are facts of every loaded state under it.

`Migrated` is the contract on the rows migration `20261218200127_legacy_agent_waits` writes (LW-MIG, with the changes
LEGION agreed at 2026-12-18 20:37Z and 20:46Z). Each running task that waits for its agent stands at a place its line
holds and holds a start of exactly the shape the boot's adoption produced at 272041d9 (`MigratedHold`): the state's
generation, the task's id and place, the role and claim of the line's step there (`claimOf`), the agents of that step
(`agentOfStep`), an episode above 0 that the state has minted (at most `lastEffect`, the subject's
`core_subjects.minted`), and a start naming that task, place, role, claim and phase.

The migration takes each running row of the issue's current generation with `step_wait = 'agent'` and
`agent_wait_effect = 0` (`up.sql:129-134`), and its place and role as the loader does (`:135-165`; the loader's
`corerun/workflowcore/line.go:30-46` and `:76-100`, `record.PlaceRole` at `record/record_running.go:298-311`):

- A step at position `p` of its plan's `n` steps is place `p`, its role the step's, or `architect` where the step's
  agent is the key owner (`:140-143`).
- A retro is place `n + 1`, role `implementer` (`:163-164`), where the task's line holds it: the task merges (its
  plan's one sink, or any task at its retro where the plan has not exactly one, `:145-153`) and the run does not walk
  the retro beside the merge (`:154-155`).
- A retro its line holds no place for raises `legacy agent wait at a retro its line holds no place for: ...` (`:156-162`).
  A migration and its `schema_version` row commit together (`store/store.go:94-97`), so the whole migration writes
  nothing and the deploy stops. Main never writes such a wait: `giveRetroBesideMerge` enqueues the retro's start
  through `openRetroOn` with no wait (`workflow/retro.go:428-452` on main); a run with no row that stands in its retro
  writes its row on the line that holds the retro (`workflow/engine_phase_start.go:267-268`, the write
  `MarkRunStarted(..., false)` at `:279`, at a56b9307); and the loader drops a waiter below place 1
  (`settle_inputs.go:113-116`). CompleteOnceFinish's read-only count on the six projects' databases found 0 retro agent
  waits at 20:59Z (9b1fa1c3's message).
- Any other wait at place 0 (a merge, or a step position past the plan) is cleared (`:166-171`). Main never writes one
  either: `waitForAgent` (`workflow/effects_starts.go:246-260` on main, called only at `:149` and `:612`) writes a
  wait only where `stepAgentsForStart` (`:397`) names an agent, through `stepAgentsOfPlace` (`:379-393`) and
  `stepAgentsOf` (`:353-358`), which name one only where `Walk.stepAt` (`workflow/line.go:270-275`) finds a step:
  `record.StepOfPlace` (`record/plan.go:810-822` on main) finds one at a step the plan holds (`StepAt`, `:796-801`)
  and at the retro of a task with a step of the type implementation, and none at a merge, past the plan, or at the
  retro its owner does. With no agent named, `waitForAgent` clears the row's wait (`:249-260`).

For each row at a place its line holds, the migration writes the held start's mark and the obligation the loader
matches it against, and no claim or agent: the loader gives them from the line (`settle_inputs.go:117-133`), the claim
by `claimAt` (`corerun/workflowcore/events.go:216-222`: the owner's architect at the retro of a task whose owner does
it, `record.OwnersRetro` at `load.go:240`, the architect claim at `load.go:86`), as the copy's `claimOf` reads it.

The theorems, each a fact of the loaded state under the contract, in place of the boot event's:

- `migrated_backed` (was `adopt_backs`): every running task that waits for its agent has its held start
  (`HoldContract.backed`, `Backed`, with `HeldStartOf` word for word).
- `migrated_released` (was `adopt_released`): each such held start stands in the queue after an agent-available fact's
  reconciling pass, and where its agent is free at its turn (`WaitReady`) and no earlier held start starts at that
  fact, the fact closes it `started`.
- `migrated_no_loop` (was `adopt_again_changes_nothing`): no reconciling pass withdraws a migrated held start, so the
  hand-on never moots one and holds it again; and no task is left as an unconverted wait (`migrated_backed`).
- `migrate_keeps` (`MigrationKeeps`) and `migrate_refuses` (`MigrationRefuses`), over the migration as the copy reads
  it (`migrateRows`): a retro wait at no place its line holds anywhere makes it write nothing; otherwise it clears each
  other wait at no place its line holds, keeps every other waiting task waiting, with its held start, and leaves no
  wait at no place.

`adopt_frame_rules` (the conversion changes nothing else) is the migration's property, which its Go test checks on the
rows it writes; `migrateRows` writes the held starts, the effect counter and the cleared waits alone.
[LegacyWaitsTable.lean](LegacyWaitsTable.lean) holds the table cases;
[Faults/LegacyWaitUnconverted.lean](Faults/LegacyWaitUnconverted.lean) plants the unconverted shape, a hold at no
step, the cleared retro, the place-0 wait let through and the place-0 retro cleared, each refuted, with controls.
-/

namespace Workflow.LegacyWaits

open Workflow AwaitAgentRepeat

/-! ## `HoldContract.backed` -/

/-- The held start at index `j` is `t`'s: the core's own wait (its episode is the `await_agent` that opened it) of the
current generation, at `t`'s place, and not stale (`staleWait`). Word for word `NoObsoleteHold.HeldStartOf`
(`infra-6532/no-obsolete-hold` ac29aeb0). -/
def HeldStartOf (s : State) (t : Task) (j : Nat) : Prop :=
  j < s.agentWaiters.length ∧ (s.agentWaiters.getD j default).task = t.id ∧
    (s.agentWaiters.getD j default).place = t.«at» ∧ (s.agentWaiters.getD j default).episode ≠ 0 ∧
    (s.agentWaiters.getD j default).generation = s.generation ∧ staleWait s (s.agentWaiters.getD j default) = ""

instance (s : State) (t : Task) (j : Nat) : Decidable (HeldStartOf s t j) := by unfold HeldStartOf; infer_instance

/-- `HoldContract.backed`: a running task that waits for its agent has its held start. -/
def Backed (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → ∃ j < s.agentWaiters.length, HeldStartOf s t j

instance (s : State) : Decidable (Backed s) := by unfold Backed; infer_instance

/-- `t` runs and its step waits for its agent. -/
def AgentWaiting (t : Task) : Prop := t.state = TaskRunning ∧ t.wait = WaitAgent

/-- `w` is a held start of `t` in `s`, as `HeldStartOf` reads the one at its index. -/
def HeldBy (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  w.task = t.id ∧ w.place = t.«at» ∧ w.episode ≠ 0 ∧ w.generation = s.generation ∧ staleWait s w = ""

theorem held_iff (s : State) (t : Task) :
    (∃ j < s.agentWaiters.length, HeldStartOf s t j) ↔ ∃ w ∈ s.agentWaiters, HeldBy s t w := by
  constructor
  · rintro ⟨j, hj, -, h1, h2, h3, h4, h5⟩
    refine ⟨s.agentWaiters.getD j default, ?_, h1, h2, h3, h4, h5⟩
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
    exact List.getElem_mem hj
  · rintro ⟨w, hw, h1, h2, h3, h4, h5⟩
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hw
    have hg : s.agentWaiters.getD j default = s.agentWaiters[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
      rfl
    exact ⟨j, hj, hj, by rw [hg]; exact h1, by rw [hg]; exact h2, by rw [hg]; exact h3, by rw [hg]; exact h4,
      by rw [hg]; exact h5⟩

theorem backed_iff (s : State) :
    Backed s ↔ ∀ t ∈ s.tasks, AgentWaiting t → ∃ w ∈ s.agentWaiters, HeldBy s t w :=
  ⟨fun h t ht hw => (held_iff s t).1 (h t ht hw.1 hw.2), fun h t ht h1 h2 => (held_iff s t).2 (h t ht ⟨h1, h2⟩)⟩

/-- A held start is not stale exactly where it is of the state's generation and the task of its id still waits for it
at its place, whose step still wants it. -/
theorem stale_empty_iff (s : State) (w : AgentWaiter) :
    staleWait s w = "" ↔ w.generation = s.generation ∧
      ∃ t, taskWithId s w.task = some t ∧ KeepsWaitAt t w.place ∧ WantsWait s t w := by
  unfold staleWait
  by_cases hg : w.generation = s.generation
  · simp only [hg, ne_eq, not_true_eq_false, ↓reduceIte, true_and]
    cases taskWithId s w.task with
    | none => simp [Core.TaskWithdrawn]
    | some t =>
      simp only [Option.some.injEq, exists_eq_left']
      by_cases hk : KeepsWaitAt t w.place
      · by_cases hw : WantsWait s t w
        · simp [hk, hw]
        · simp [hk, hw, Core.NoLongerWanted]
      · simp [hk, Core.EntrySuperseded]
  · simp [hg, Core.RunEnd]

/-! ## The contract on migrated rows -/

/-- The held start the migration writes for a legacy wait of `t`, field by field: the shape the boot's adoption produced
(`holdForAgent`'s `waitAgent` at 272041d9), at a step and at the retro alike. The migration writes the row's mark and
the open start obligation the loader matches it against (`up.sql` at 9b1fa1c3: `:129-134` the rows read; `:135-165`
the place and role; `:174-175` the subject `<issue>/<task>/<place>/<role>/agent-wait`; `:177-214` the owning
architect; `:216-220` the episode `e`, the subject's minted + 1, minted raised to `e + 1`; `:222-235` the project's
obligation table and its runner time; `:237-245` the entry `{start, subject, e}`; `:247-256` `Highest` raised to `e`;
`:258-264` the entry appended, `LastEffect` raised by 3 and the table's now; `:266-274` its three `core_point` rows;
`:276-277` its live projection at the issue's generation; `:278-279` `agent_wait_effect = e`; `:280-281` the row of
`legacy_agent_waits_migrated`), and the loader builds the waiter from them and the row
(`corerun/workflowcore/settle_inputs.go:110-147`): every field here but the episode is the loader's (the claim by
`claimAt`, `events.go:216-222`), the episode the migration's. Its since (the row's `step_wait_since`, which the
migration keeps), its start's move back, reason, report and failed input, and whether the issue's children hold it,
are the row's. -/
def MigratedHold (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  w.generation = s.generation ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.role = (stepAt t t.«at»).1.role ∧
    w.claim = claimOf s t t.«at» ∧ w.agent = (agentOfStep (stepAt t t.«at»).1 (claimOf s t t.«at»)).planned ∧
    w.claimAgent = (agentOfStep (stepAt t t.«at»).1 (claimOf s t t.«at»)).claim ∧ w.episode ≠ 0 ∧
    w.episode ≤ s.lastEffect ∧ w.start.task = t.id ∧ w.start.place = t.«at» ∧
    w.start.role = (stepAt t t.«at»).1.role ∧ w.start.claim = claimOf s t t.«at» ∧
    w.start.phase = (stepAt t t.«at»).1.phase

instance (s : State) (t : Task) (w : AgentWaiter) : Decidable (MigratedHold s t w) := by
  unfold MigratedHold; infer_instance

/-- The loader contract after the migration: each running task that waits for its agent stands at a place its line
holds (a step, or its retro at `after(Retro)`) and holds a start of the migrated shape. Its step clause is the
migration's: a retro wait at no place its line holds stops the deploy (`up.sql:156-162`), and any other wait at no
place is cleared (`:166-171`), so the loader gives none (`WaitOffLine`). -/
def Migrated (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent →
    (stepAt t t.«at»).2 = true ∧ ∃ w ∈ s.agentWaiters, MigratedHold s t w

instance (s : State) : Decidable (Migrated s) := by unfold Migrated; infer_instance

/-- The start the migrated waiter holds for task `t`: the claim, role, task, place and phase of its step there, of no
move back, reason, report or failed input. -/
def migratedStart (s : State) (t : Task) : Owe :=
  { (default : Owe) with claim := claimOf s t t.«at», role := (stepAt t t.«at»).1.role, task := t.id,
                         place := t.«at», phase := (stepAt t t.«at»).1.phase }

/-- The waiter of the migrated shape for task `t`, of episode `episode` and since `since`. -/
def migratedWait (s : State) (t : Task) (episode : Core.EffectID) (since : Core.Time) : AgentWaiter :=
  { generation := s.generation, task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role,
    claim := claimOf s t t.«at», agent := (agentOfStep (stepAt t t.«at»).1 (claimOf s t t.«at»)).planned,
    claimAgent := (agentOfStep (stepAt t t.«at»).1 (claimOf s t t.«at»)).claim, since := since,
    episode := episode, childrenHeld := false, start := migratedStart s t }

theorem migratedWait_hold (s : State) (t : Task) {e : Core.EffectID} (since : Core.Time) (h0 : e ≠ 0)
    (hle : e ≤ s.lastEffect) : MigratedHold s t (migratedWait s t e since) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, h0, hle, rfl, rfl, rfl, rfl, rfl⟩

/-! ## Every running task that waits for its agent has its held start -/

theorem taskIndex_mem_found {l : List Task} {t : Task} (ht : t ∈ l) : (taskIndex l t.id).2 = true := by
  rw [C5Frames.taskIndex_eq]
  cases h : l.findIdx? (fun u => u.id == t.id) with
  | none =>
    rw [List.findIdx?_eq_none_iff] at h
    exact absurd (h t ht) (by simp)
  | some j => rfl

theorem getD_taskIndex_self {l : List Task} {t : Task} (hN : (l.map (·.id)).Nodup) (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨-, hmem, hid⟩ := C5Frames.taskIndex_found (taskIndex_mem_found ht)
  exact C5Frames.eq_of_ids_nodup hN hmem ht hid

/-- A migrated hold of a running task that waits for its agent at a step of its line is a held start of it: of the
state's generation, at its place, of an episode above 0, and not stale. -/
theorem migrated_heldBy {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hw : AgentWaiting t) (hst : (stepAt t t.«at»).2 = true) {w : AgentWaiter} (hm : MigratedHold s t w) :
    HeldBy s t w := by
  obtain ⟨hg, htk, hpl, hrole, hcl, hag, hca, h0, -, hsk, hsp, hsr, hsc, hsph⟩ := hm
  refine ⟨htk, hpl, h0, hg, (stale_empty_iff s w).2 ⟨hg, t, ?_, ⟨Or.inl ⟨hw.2, hpl.symm⟩, Or.inl hw.1⟩, ?_⟩⟩
  · rw [taskWithId_eq, htk]
    simp only [taskIndex_mem_found ht, getD_taskIndex_self hN ht, ↓reduceIte]
  · unfold WantsWait
    rw [hpl, hcl]
    exact ⟨hst, hrole.symm, rfl, fun _ => ⟨hag, hca, hsk.trans htk.symm, hsp, hsr.trans hrole.symm, hsc, hsph⟩⟩

/-- The statement over states: under the contract on migrated rows, every running task that waits for its agent has
its held start (`HoldContract.backed`). -/
def ContractBacks : Prop := ∀ s : State, (s.tasks.map (·.id)).Nodup → Migrated s → Backed s

/-- Was `adopt_backs`: under the contract, every running task that waits for its agent has its held start. -/
theorem migrated_backed : ContractBacks := by
  intro s hN hM
  rw [backed_iff]
  intro t ht hw
  obtain ⟨hst, w, hw', hm⟩ := hM t ht hw.1 hw.2
  exact ⟨w, hw', migrated_heldBy hN ht hw hst hm⟩

/-! ## No loop: the reconciling pass keeps every migrated held start -/

/-- A state an agent-available fact's reconciling pass leaves: the input with its owed tasks, held starts and effect
counter alone written. -/
def Framed (s x : State) : Prop := ∃ ow ws L, x = { s with owed := ow, agentWaiters := ws, lastEffect := L }

theorem heldBy_framed {s x : State} (h : Framed s x) (t : Task) (w : AgentWaiter) : HeldBy x t w ↔ HeldBy s t w := by
  obtain ⟨ow, ws, L, rfl⟩ := h
  rfl

/-- A held start stands in the queue after an agent-available fact's reconciling pass, as a held start of its task. -/
theorem reconciled_keeps {s : State} {t : Task} {w : AgentWaiter} (hw : w ∈ s.agentWaiters) (hh : HeldBy s t w)
    (at' : Core.Time) :
    ∃ j < (reconciled s at').s.agentWaiters.length, HeldStartOf (reconciled s at').s t j ∧
      (reconciled s at').s.agentWaiters.getD j default = w := by
  have hmem : w ∈ (reconciled s at').s.agentWaiters := by
    show w ∈ s.agentWaiters.filter _
    exact List.mem_filter.mpr ⟨hw, by simp [hh.2.2.2.2]⟩
  have hF : Framed s (reconciled s at').s := ⟨s.owed, _, _, rfl⟩
  obtain ⟨j, hj, hget⟩ := List.mem_iff_getElem.mp hmem
  have hg : (reconciled s at').s.agentWaiters.getD j default = w := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
    exact hget
  obtain ⟨h1, h2, h3, h4, h5⟩ := (heldBy_framed hF t w).2 hh
  exact ⟨j, hj, ⟨hj, by rw [hg]; exact h1, by rw [hg]; exact h2, by rw [hg]; exact h3, by rw [hg]; exact h4,
    by rw [hg]; exact h5⟩, hg⟩

/-- Was `adopt_again_changes_nothing`: under the contract, an agent-available fact's reconciling pass withdraws no
migrated held start of a task that waits for its agent: each stays in the queue, as a held start of its task, of the
migrated shape. So the hand-on never moots a migrated start and holds it again, and no task is left as an unconverted
wait (`migrated_backed`). -/
theorem migrated_no_loop (s : State) (at' : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) (hM : Migrated s) :
    ∀ t ∈ s.tasks, AgentWaiting t → ∃ j < (reconciled s at').s.agentWaiters.length,
      HeldStartOf (reconciled s at').s t j ∧ MigratedHold s t ((reconciled s at').s.agentWaiters.getD j default) := by
  intro t ht hw
  obtain ⟨hst, w, hwm, hm⟩ := hM t ht hw.1 hw.2
  obtain ⟨j, hj, hheld, hget⟩ := reconciled_keeps hwm (migrated_heldBy hN ht hw hst hm) at'
  exact ⟨j, hj, hheld, by rw [hget]; exact hm⟩

/-! ## The migration, as the copy reads it -/

/-- A running task that waits for its agent at no place its line holds. The loader reads a retro its line holds no
place for, a merge and a step position past the plan all as place 0 (`corerun/workflowcore/line.go:76-100`). -/
def WaitOffLine (s : State) : Prop := ∃ t ∈ s.tasks, AgentWaiting t ∧ (stepAt t t.«at»).2 = false

instance (s : State) : Decidable (WaitOffLine s) := by unfold WaitOffLine AgentWaiting; infer_instance

instance (s : State) (t : Task) (w : AgentWaiter) : Decidable (HeldBy s t w) := by unfold HeldBy; infer_instance

/-- `t` runs and waits for its agent at no place its line holds. -/
def offLine (t : Task) : Bool := t.state == TaskRunning && t.wait == WaitAgent && !(stepAt t t.«at»).2

/-- The migration's clear of a wait at no place its line holds (`up.sql:166-171`). -/
def clearOffLine (t : Task) : Task := if offLine t = true then { t with wait := "" } else t

/-- The rows the migration converts: a running task that waits for its agent at a place its line holds, with no held
start of its own (`agent_wait_effect = 0`, which names none). -/
def legacyAt (s : State) (t : Task) : Bool :=
  t.state == TaskRunning && t.wait == WaitAgent && (stepAt t t.«at»).2 &&
    !s.agentWaiters.any (fun w => decide (HeldBy s t w))

/-- The migration's write of the held starts, as the loader then gives them: each converted row holds the migrated
start, of an episode the subject mints, and the subject's minted ids rise past it. The copy gives each the same episode
`lastEffect + 1`, which no statement here reads; the migration mints one per row (`up.sql:216-220`). -/
def migrateWaits (s : State) : State :=
  { s with
    agentWaiters := s.agentWaiters ++ (s.tasks.filter (legacyAt s)).map fun t => migratedWait s t (s.lastEffect + 1) 0
    lastEffect := s.lastEffect + 1 }

/-- The migration as the copy reads it. `retroAt t` is whether the record's place of `t` is a retro
(`running_kind = 'retro'`), which the copy's task, at place 0, does not carry. Where any running task waits for its
agent at a retro its line holds no place for, the migration raises and writes nothing (`none`: `up.sql:156-162`, and a
migration commits with its `schema_version` row or not at all, `store/store.go:94-97`). Otherwise it clears each other
wait at no place its line holds (`up.sql:166-171`) and writes each converted row's held start (`migrateWaits`). -/
def migrateRows (retroAt : Task → Bool) (s : State) : Option State :=
  if s.tasks.any (fun t => offLine t && retroAt t) then none
  else some (migrateWaits { s with tasks := s.tasks.map clearOffLine })

/-- The statement over migrations: where it writes, from a state with distinct task ids and an effect id left to mint,
it leaves no wait at no place its line holds, and keeps every running task that waits for its agent at a place its
line holds as it stood, with its held start. -/
def MigrationKeeps (mig : State → Option State) : Prop :=
  ∀ s s' : State, (s.tasks.map (·.id)).Nodup → s.lastEffect + 1 ≠ 0 → mig s = some s' →
    ¬ WaitOffLine s' ∧ ∀ t ∈ s.tasks, AgentWaiting t → (stepAt t t.«at»).2 = true →
      t ∈ s'.tasks ∧ ∃ j < s'.agentWaiters.length, HeldStartOf s' t j

/-- The statement of the refusal: a retro wait at no place its line holds, anywhere in the state, makes the migration
write nothing. -/
def MigrationRefuses (retroAt : Task → Bool) (mig : State → Option State) : Prop :=
  ∀ s : State, (∃ t ∈ s.tasks, AgentWaiting t ∧ (stepAt t t.«at»).2 = false ∧ retroAt t = true) → mig s = none

/-- The write of the held starts keeps every wait of a state with none at no place its line holds: a task already held
keeps its held start, and each converted row gets the migrated one, a held start of it (`migrated_heldBy`). -/
theorem migrateWaits_keeps (s : State) (hN : (s.tasks.map (·.id)).Nodup) (h0 : s.lastEffect + 1 ≠ 0)
    (hoff : ¬ WaitOffLine s) (t : Task) (ht : t ∈ s.tasks) (hw : AgentWaiting t) :
    t ∈ (migrateWaits s).tasks ∧ ∃ j < (migrateWaits s).agentWaiters.length, HeldStartOf (migrateWaits s) t j := by
  have hst : (stepAt t t.«at»).2 = true := by
    cases h : (stepAt t t.«at»).2
    · exact absurd ⟨t, ht, hw, h⟩ hoff
    · rfl
  refine ⟨ht, (held_iff _ t).2 ?_⟩
  have hF : Framed s (migrateWaits s) := ⟨s.owed, _, _, rfl⟩
  by_cases hh : ∃ w ∈ s.agentWaiters, HeldBy s t w
  · obtain ⟨w, hw', hh⟩ := hh
    exact ⟨w, List.mem_append_left _ hw', (heldBy_framed hF t w).2 hh⟩
  · have hl : legacyAt s t = true := by
      simp only [legacyAt, hw.1, hw.2, hst, beq_self_eq_true, Bool.true_and, Bool.not_eq_true',
        List.any_eq_false]
      exact fun w hw' hhw => hh ⟨w, hw', of_decide_eq_true hhw⟩
    refine ⟨migratedWait s t (s.lastEffect + 1) 0,
      List.mem_append_right _ (List.mem_map.2 ⟨t, List.mem_filter.2 ⟨ht, hl⟩, rfl⟩), ?_⟩
    have hm : MigratedHold (migrateWaits s) t (migratedWait (migrateWaits s) t (s.lastEffect + 1) 0) :=
      migratedWait_hold _ t 0 h0 (Int64.le_refl _)
    exact migrated_heldBy (s := migrateWaits s) hN ht hw hst hm

theorem clearOffLine_id (t : Task) : (clearOffLine t).id = t.id := by
  unfold clearOffLine
  split <;> rfl

/-- The migration, as the copy reads it, keeps every wait at a place its line holds, held, and leaves none at no place,
whatever the record's places of its tasks. -/
theorem migrate_keeps (retroAt : Task → Bool) : MigrationKeeps (migrateRows retroAt) := by
  intro s s' hN h0 hmig
  unfold migrateRows at hmig
  split at hmig
  · cases hmig
  · obtain rfl := Option.some.inj hmig
    have hcid : (s.tasks.map clearOffLine).map (·.id) = s.tasks.map (·.id) := by
      rw [List.map_map]
      exact List.map_congr_left fun t _ => clearOffLine_id t
    have hcoff : ¬ WaitOffLine { s with tasks := s.tasks.map clearOffLine } := by
      rintro ⟨u, hu, ⟨hrun, hwait⟩, hst⟩
      obtain ⟨v, -, rfl⟩ := List.mem_map.1 hu
      unfold clearOffLine at hrun hwait hst
      by_cases hv : offLine v = true
      · rw [if_pos hv] at hwait
        exact absurd (show ("" : String) = WaitAgent from hwait) (by decide)
      · rw [if_neg hv] at hrun hwait hst
        exact hv (by simp [offLine, hrun, hwait, hst])
    refine ⟨hcoff, fun t ht hw hst => ?_⟩
    have hkeep : clearOffLine t = t := by
      unfold clearOffLine
      rw [if_neg (by simp [offLine, hst])]
    exact migrateWaits_keeps { s with tasks := s.tasks.map clearOffLine } (by show (List.map _ _).Nodup; rw [hcid]; exact hN)
      h0 hcoff t (List.mem_map.2 ⟨t, ht, hkeep⟩) hw

/-- The migration, as the copy reads it, writes nothing where any running task waits for its agent at a retro its
line holds no place for. -/
theorem migrate_refuses (retroAt : Task → Bool) : MigrationRefuses retroAt (migrateRows retroAt) := by
  rintro s ⟨t, ht, hw, hst, hr⟩
  have hany : s.tasks.any (fun t => offLine t && retroAt t) = true :=
    List.any_eq_true.2 ⟨t, ht, by simp [offLine, hw.1, hw.2, hst, hr]⟩
  unfold migrateRows
  rw [if_pos hany]

/-! ## The hand-on releases the start -/

/-- The `Close` `started` of the held start at index `j` of `B` that a start from `B` emits first. -/
def startedClose (B : Stepping) (j : Nat) : Effect :=
  { (default : Effect) with
    id := B.s.lastEffect + 1, kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject B.s.issue (B.s.agentWaiters.getD j default),
               episode := (B.s.agentWaiters.getD j default).episode, outcome := Core.Started } }

/-- A start emits, after the effects before it, the `Close` `started` of its held start first. -/
theorem startFrom_effects {B : Stepping} {j : Nat} {s' : State} {effs : List Effect} (h : StartFrom B j s' effs) :
    ∃ rest, effs = B.effects ++ startedClose B j :: rest := by
  unfold StartFrom at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  let w := B.s.agentWaiters.getD j default
  let T := B.s.tasks.getD (taskIndex B.s.tasks w.task).1 default
  let step := (stepAt T T.«at»).1
  let T₀ := { T with wait := "" }
  let waiting := if HoldPoint T₀ then { T₀ with retroHeldTold := [] } else T₀
  -- The take rule (LEGION 2026-12-18 01:51Z): the move into a merge reads the moving task's own pull request, and takes
  -- the merge only where no step of the task runs again (S3).
  let take := step.phase == Merging && takesMergeNow B.s waiting
  let mergedBase := step.phase == Merging && waiting.pullState == PullRequestMerged && waiting.pullMergedIntoIssueBase
  let V := { T with «at» := w.place }
  let vstep := (stepAt T w.place).1
  let vtake := vstep.phase == Merging && takesMergeNow B.s V
  let vbase := vstep.phase == Merging && V.pullState == PullRequestMerged && V.pullMergedIntoIssueBase
  by_cases hrw : RerunWaitsAt T w.place
  · -- A stale step's held start, started at its own place while its task stands at its merge (S3, R2).
    by_cases ht : vtake = true
    · obtain ⟨-, he⟩ := h5 hrw ht
      exact ⟨_, he⟩
    · have ht' : vtake = false := by simpa using ht
      by_cases hm : vbase = true
      · obtain ⟨-, he⟩ := h6 hrw ht' hm
        exact ⟨_, he⟩
      · have hm' : vbase = false := by simpa using hm
        obtain ⟨-, he⟩ := h7 hrw ht' hm'
        exact ⟨_, he⟩
  rcases hr : (retroHoldOf B.s T₀).2 with _ | _
  · by_cases ht : take = true
    · obtain ⟨-, he⟩ := h2 hrw hr ht
      exact ⟨_, he⟩
    · have ht' : take = false := by simpa using ht
      by_cases hm : mergedBase = true
      · obtain ⟨-, he⟩ := h3 hrw hr ht' hm
        exact ⟨_, he⟩
      · have hm' : mergedBase = false := by simpa using hm
        obtain ⟨-, he⟩ := h4 hrw hr ht' hm'
        exact ⟨_, he⟩
  · obtain ⟨-, he⟩ := h1 hrw hr
    exact ⟨_, he⟩

/-- A starting pass keeps every effect it starts with. -/
theorem startPass_keeps {p : Option WorkPoint} :
    ∀ (n j : Nat) (B R : Stepping), StartPass p n j B R → ∀ f ∈ B.effects, f ∈ R.effects
  | 0, _, B, R, h, f, hf => by
    have hR : R = B := h
    rw [hR]
    exact hf
  | n + 1, j, B, R, h, f, hf => by
    by_cases hr : StartReady B.s j ∧ Names p B.s j
    · obtain ⟨s', effs, hs, hp⟩ := h.1 hr
      obtain ⟨rest, he⟩ := startFrom_effects hs
      exact startPass_keeps n j _ R hp f (by show f ∈ effs; rw [he]; exact List.mem_append_left _ hf)
    · exact startPass_keeps n (j + 1) B R (h.2 hr) f hf

/-- An agent-available fact's starting pass starts the first held start that may start: its `Close` `started` is among
the pass's effects. -/
theorem startPass_reaches :
    ∀ (n i : Nat) (B R : Stepping) (j : Nat), StartPass none n i B R → i ≤ j → j < i + n →
      (∀ k, i ≤ k → k < j → ¬ StartReady B.s k) → StartReady B.s j → startedClose B j ∈ R.effects
  | 0, i, _, _, j, _, hij, hjn, _, _ => absurd hjn (by omega)
  | n + 1, i, B, R, j, h, hij, hjn, hk, hj => by
    have hnames : ∀ k, Names none B.s k := fun _ p hp => absurd hp (by simp)
    by_cases hji : j = i
    · subst hji
      obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hj, hnames j⟩
      obtain ⟨rest, he⟩ := startFrom_effects hs
      exact startPass_keeps n j _ R hp _ (by show _ ∈ effs; rw [he]; simp)
    · have hni : ¬ (StartReady B.s i ∧ Names none B.s i) := fun hr => hk i (Nat.le_refl i) (by omega) hr.1
      exact startPass_reaches n (i + 1) B R j (h.2 hni) (by omega) (by omega)
        (fun k hk1 hk2 => hk k (by omega) hk2) hj

/-- A starting pass keeps the generation of the state it starts from. -/
theorem startPass_generation {p : Option WorkPoint} :
    ∀ (n j : Nat) (B R : Stepping), StartPass p n j B R → R.s.generation = B.s.generation
  | 0, _, B, R, h => by
    have hR : R = B := h
    rw [hR]
  | n + 1, j, B, R, h => by
    by_cases hr : StartReady B.s j ∧ Names p B.s j
    · obtain ⟨s', effs, hs, hp⟩ := h.1 hr
      exact (startPass_generation n j _ R hp).trans (StartFrom.frame hs).2.2
    · exact startPass_generation n (j + 1) B R (h.2 hr)

/-- The passes (`startPasses`, LEGION's ruling of 2026-12-19 11:23:24Z) keep every effect of the stepping they start
from, of the event's generation: each pass is a starting pass (`startPass_spec`), which keeps them. -/
theorem startPasses_keeps {g : Int64} {p : Option WorkPoint} {f : Effect} (n : Nat) (B : Stepping)
    (hg : B.s.generation = g) (hf : f ∈ B.effects) : f ∈ (startPasses g p n B).effects :=
  (StartPasses.startPasses_induct (P := fun y => y.s.generation = g ∧ f ∈ y.effects) g p
    (fun y hy => ⟨(startPass_generation _ _ _ _ (startPass_spec y g p hy.1)).trans hy.1,
      startPass_keeps _ _ _ _ (startPass_spec y g p hy.1) f hy.2⟩) n B ⟨hg, hf⟩).2

/-- Every effect of the first pass is among the effects of the passes. -/
theorem startPasses_first {g : Int64} {p : Option WorkPoint} {f : Effect} (n : Nat) (B : Stepping)
    (hg : B.s.generation = g) (hf : f ∈ (startPass B g p).effects) : f ∈ (startPasses g p (n + 1) B).effects := by
  have hg' : (startPass B g p).s.generation = g := (startPass_generation _ _ _ _ (startPass_spec B g p hg)).trans hg
  rw [StartPasses.startPasses_succ]
  split
  · exact startPasses_keeps n _ hg' hf
  · exact hf

/-- The first pass of an agent-available fact starts the first held start that may start. -/
theorem startPass_starts_first (B : Stepping) (g : Int64) (hg : B.s.generation = g) (j : Nat)
    (hlen : j < B.s.agentWaiters.length) (hfirst : ∀ k < j, ¬ StartReady B.s k) (hj : StartReady B.s j) :
    startedClose B j ∈ (startPass B g none).effects :=
  startPass_reaches _ 0 B
    { s := (startPass B g none).s, effects := (startPass B g none).effects, «at» := B.«at» } j
    (startPass_spec B g none hg) (Nat.zero_le j) (by rw [Nat.zero_add]; exact hlen) (fun k _ hk => hfirst k hk) hj

/-- Was `adopt_released`: under the contract, a task that waits for its agent has its held start in the queue an
agent-available fact's reconciling pass leaves, and where its agent is free at its turn (`WaitReady`) and no held start
before it starts at that fact, the fact closes it `started`. -/
theorem migrated_released (s : State) (at' : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) (hM : Migrated s)
    {t : Task} (ht : t ∈ s.tasks) (hw : AgentWaiting t) :
    ∃ j < (reconciled s at').s.agentWaiters.length, HeldStartOf (reconciled s at').s t j ∧
      (s.lingers = false → WaitReady (reconciled s at').s j →
        (∀ i < j, ¬ StartReady (reconciled s at').s i) →
        startedClose (reconciled s at') j ∈ (step s (NewAgentAvailable at' s.generation)).2) := by
  obtain ⟨w, hwm, hh⟩ := (backed_iff s).1 (migrated_backed s hN hM) t ht hw
  obtain ⟨j, hj, hheld, -⟩ := reconciled_keeps hwm hh at'
  refine ⟨j, hj, hheld, fun hl hready hfirst => ?_⟩
  have hpass := (agent_available s (NewAgentAvailable at' s.generation) rfl rfl).2 hl
  rw [hpass]
  have hc := startPass_starts_first (reconciled s at') (NewAgentAvailable at' s.generation).agentGeneration rfl j hj
    (fun k hk => hfirst k hk) ⟨hheld.2.2.2.1, hheld.2.2.2.2.1, hheld.2.2.2.2.2, hready⟩
  let e := NewAgentAvailable at' s.generation
  let before := reconciled s at'
  let ordinary := startPasses e.agentGeneration none (before.s.agentWaiters.length + 1) before
  obtain ⟨suffix, heffects⟩ := PullRequestRules.technicalAfter_effects_prefix s e (ordinary.s, ordinary.effects)
  rw [heffects]
  exact List.mem_append_left suffix (startPasses_first _ _ rfl hc)

/-- info: 'Workflow.LegacyWaits.migratedWait_hold' depends on axioms: [propext] -/
#guard_msgs in #print axioms migratedWait_hold
/-- info: 'Workflow.LegacyWaits.migrated_backed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_backed
/-- info: 'Workflow.LegacyWaits.migrate_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrate_keeps
/-- info: 'Workflow.LegacyWaits.migrate_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrate_refuses
/-- info: 'Workflow.LegacyWaits.migrated_no_loop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_no_loop
/-- info: 'Workflow.LegacyWaits.migrated_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_released

end Workflow.LegacyWaits
