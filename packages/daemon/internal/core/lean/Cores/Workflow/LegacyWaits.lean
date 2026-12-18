import Cores.Workflow.AwaitAgentRepeat

/-!
# Legacy waits for an agent, migrated at the deploy of #10082: the loader contract

The release before #10082 kept a task's wait for its agent on its row alone (`step_wait = 'agent'`); migration
`20261217002207_core_agent_wait` gives each such row `agent_wait_effect = 0`, and the loader builds a held start only for
a row whose mark names an open start obligation of the generation (`corerun/workflowcore/settle_inputs.go:136-143`).
Unconverted, such a task loads as `Wait = agent` and no waiter, and nothing releases it: the hand-on releases only held
starts (`Faults/LegacyWaitUnconverted.lean`).

LEGION's decision of 2026-12-18 03:49Z converted these waits at the boot, in a core event (`adoptLegacyAgentWaits` at
`infra-6532/legacy-agent-waits` 272041d9). The owner's direction, applied by LEGION at 18:18Z
(dispatch://INFRA-3570/comment/8a197617-1309-4aa1-adce-abf0d0d2c15d), moves the one-time conversion out of the
application into a database migration that writes the converted rows once at the deploy. The copy therefore has no
boot event; it states what the loader gives after that migration (`Migrated`), and the theorems the event established
are facts of every loaded state under it.

`Migrated` is the contract on migrated rows, which migration `20261218200127_legacy_agent_waits` writes
(`store/migrations/20261218200127_legacy_agent_waits.up.sql` at `a56b9307`, LW-MIG). Each running task that waits for
its agent stands at a step of its line and holds a start of exactly the shape the boot's adoption produced at
272041d9 (`MigratedHold`): the state's generation, the task's id and place, the role and claim of its step there
(`claimOf`), the agents of that step (`agentOfStep`), an episode above 0 that the state has minted (at most
`lastEffect`, the subject's `core_subjects.minted`), and a start naming that task, place, role, claim and phase. A wait
the release before #10082 wrote at no step of its line (a retro, a merge, or a position past its plan's steps) is
cleared by the migration (`up.sql:124-129`), so the task waits for nothing; `LegacyWaitsTable.retro_cleared_stuck` is
what the copy then does with a retro its line holds (nothing, while the task keeps its agent).

The theorems, each a fact of the loaded state under the contract, in place of the boot event's:

- `migrated_backed` (was `adopt_backs`): every running task that waits for its agent has its held start
  (`HoldContract.backed`, `Backed`, with `HeldStartOf` word for word).
- `migrated_released` (was `adopt_released`): each such held start stands in the queue after an agent-available fact's
  reconciling pass, and where its agent is free at its turn (`WaitReady`) and no earlier held start starts at that
  fact, the fact closes it `started`.
- `migrated_no_loop` (was `adopt_again_changes_nothing`): no reconciling pass withdraws a migrated held start, so the
  hand-on never moots one and holds it again; and no task is left as an unconverted wait (`migrated_backed`).

`adopt_clears` is now the contract's step clause, and `adopt_frame_rules` (the conversion changes nothing else) the
migration's property, which its Go test checks on the rows it writes. [LegacyWaitsTable.lean](LegacyWaitsTable.lean)
holds the table cases; [Faults/LegacyWaitUnconverted.lean](Faults/LegacyWaitUnconverted.lean) plants the unconverted
shape and a hold at no step, each excluded by the contract, with controls.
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
(`holdForAgent`'s `waitAgent` at 272041d9). The migration writes the row's mark and the open start obligation the
loader matches it against (`up.sql:113-123`: the rows read, a `running_kind` 'step' row with a plan step at its
position; `:174-178`: the episode `e`, the subject's minted + 1, minted raised to `e + 1`; `:199-222`: the entry
`{start, <issue>/<task>/<position>/<role>/agent-wait, e}` of the project's obligation table; `:224-232`: its three
points; `:234-235`: its live projection at the issue's generation; `:236-237`: `agent_wait_effect = e`), and the
loader builds the waiter from them and the row (`corerun/workflowcore/settle_inputs.go:127-147`): every field here
but the episode is the loader's, the episode the migration's. Its since (the row's `step_wait_since`, which the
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

/-- The loader contract after the migration: each running task that waits for its agent stands at a step of its line
and holds a start of the migrated shape. -/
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
  refine ⟨htk, hpl, h0, hg, (stale_empty_iff s w).2 ⟨hg, t, ?_, ⟨hw.2, hpl.symm, Or.inl hw.1⟩, ?_⟩⟩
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
  obtain ⟨h1, h2, h3, h4⟩ := h
  rcases hr : (retroHoldOf B.s { B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1
      default with wait := "" }).2 with _ | _
  · rcases ht : ((stepAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
        (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).«at»).1.phase ==
        Merging && takesMergeAtMove B.s) with _ | _
    · rcases hm : ((stepAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default)
          (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default).«at»).1.phase ==
          Merging && B.s.pullRequest.state == PullRequestMerged && B.s.pullRequest.mergedIntoIssueBase) with _ | _
      · obtain ⟨-, he⟩ := h4 hr ht hm
        exact ⟨_, he⟩
      · obtain ⟨-, he⟩ := h3 hr ht hm
        exact ⟨_, he⟩
    · obtain ⟨-, he⟩ := h2 hr ht
      exact ⟨_, he⟩
  · obtain ⟨-, he⟩ := h1 hr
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
  refine startPass_reaches _ 0 _ _ j hpass (Nat.zero_le j) (by rw [Nat.zero_add]; exact hj)
    (fun k _ hk => hfirst k hk) ?_
  exact ⟨hheld.2.2.2.1, hheld.2.2.2.2.1, hheld.2.2.2.2.2, hready⟩

/-- info: 'Workflow.LegacyWaits.migratedWait_hold' depends on axioms: [propext] -/
#guard_msgs in #print axioms migratedWait_hold
/-- info: 'Workflow.LegacyWaits.migrated_backed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_backed
/-- info: 'Workflow.LegacyWaits.migrated_no_loop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_no_loop
/-- info: 'Workflow.LegacyWaits.migrated_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_released

end Workflow.LegacyWaits
