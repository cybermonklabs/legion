import Cores.Workflow.AwaitAgentRepeat

/-!
# The boot's adoption of the legacy waits for an agent (#10082)

LEGION's decision of 2026-12-18 03:49Z, into cybermonklabs/legion#10082, model first. The release before #10082 kept a
task's wait for its agent on its row alone (`step_wait = 'agent'`); migration `20261217002207_core_agent_wait` gives
each such row `agent_wait_effect = 0`, and the loader builds a held start only for a row whose mark names an open start
obligation of the current generation (`corerun/workflowcore/settle_inputs.go:136-143`), so it gives such a task as
`Wait = agent` and no waiter. Nothing released it: the hand-on (`agentAvailable`) releases only held starts, and the
engine's `startReady` takes only unstarted tasks. Every task that release left waiting for an agent waited for ever.

A legacy wait need not stand at a step of its line. On `origin/main` before #10082 the one writer of
`step_wait = 'agent'` is `waitForAgent` (`workflow/effects_starts.go:325-331`), at the task's place wherever
`stepAgentsForStart` names a busy agent; for a retro (`PlaceRetro`) that is the last implementation step
(`record/plan.go:814-819`), so a retro waits for its agent, and `record.CarryPlan` carries the wait into the next
generation as it is (`record/plan.go:1552,1559`). The loader on `infra-3570/daemon-cutover` 3e5132c7 reads `PlaceRetro`
as the place of the retro past the line's steps (`corerun/workflowcore/line.go:84-85`), 0 on a line that walks its retro
beside the merge (`line.go:76-77`). The writers on 3e5132c7 (`corerun/workflowcore/carry.go:335`, `save.go:303`,
`workflow/effects_tasks.go:55`) write only the core's own wait, which its held start backs. So the contract has no
clause "a task that waits for its agent stands at a step", and the event covers a wait at no step (Main's decision of
2026-12-18).

The boot's one-time conversion is the core event `adoptLegacyAgentWaits` (`Step.lean`): each task that runs and waits
for its agent with no held start of its own has its start held as a busy entry holds it (`holdForAgent`, `enter`'s busy
branch) where it stands at a step of its line, and its wait cleared where it does not, so it stands unstarted and the
engine's start takes it. Its theorems, from the loader's contract less `backed` (`HoldContract`, `NoObsoleteHold.lean`
on `infra-6532/no-obsolete-hold` at ac29aeb0, whose `backed` this event makes true):

- `adopt_backs` (`AdoptBacks`): after the event every running task that waits for its agent has its held start, which
  is `HoldContract.backed` (`Backed`, `HeldStartOf` word for word). It reads the contract's `ids` and the event's minted
  ids above 0 (`IdsNonZero`, the store's `check (id > 0)`).
- `adopt_clears`: a task that waits for its agent at no step of its line stands with its wait cleared.
- `adopt_frame_rules`: the event changes no row, run or other field; a task only by such a clearing (`TasksCleared`);
  of the obligations only those of a task that waits for its agent: the tasks owed at its place and role, and waits of
  its id; every held start of the input stays.
- `adopt_again_changes_nothing`: a second run of the event changes nothing.
- `adopt_released`: with the hand-on, the held start of each such task at a step stands in the queue after the
  agent-available fact's reconciling pass, and where its agent is free at its turn (`WaitReady`) and no earlier held
  start starts at that fact, the fact closes it `started`.

[Faults/LegacyWaitSkipped.lean](Faults/LegacyWaitSkipped.lean) plants today's skip and a hold at place 0, each refuted
against `AdoptBacks`; [LegacyWaitsTable.lean](LegacyWaitsTable.lean) holds the table cases.
-/

namespace Workflow.LegacyWaits

open Workflow AwaitAgentRepeat

/-! ## The loader's contract it reads -/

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

/-- The ids an event mints are not 0: the store's `check (id > 0)` (`Progress.IdsPositive` on the hold branch). -/
def IdsNonZero (effs : List Effect) : Prop := ∀ f ∈ effs, f.id ≠ 0

instance (effs : List Effect) : Decidable (IdsNonZero effs) := by unfold IdsNonZero; infer_instance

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

/-- The boot reads a legacy wait exactly where a task waits for its agent with no held start of its own. -/
theorem legacy_iff (s : State) (u : Task) :
    legacyAgentWait s u = true ↔ AgentWaiting u ∧ ¬ ∃ w ∈ s.agentWaiters, HeldBy s u w := by
  rw [legacyAgentWait_iff]
  simp only [AgentWaiting, HeldBy, staleWait_eq, and_assoc]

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

/-! ## The frame of the event's states -/

/-- A state the event's loop passes through: the input with its owed tasks, held starts and effect counter written,
and the waits cleared of tasks that wait for their agent at no step of their line (`TasksCleared`). -/
def Framed (s x : State) : Prop :=
  ∃ ts ow ws L, x = { s with tasks := ts, owed := ow, agentWaiters := ws, lastEffect := L } ∧ TasksCleared s.tasks ts

theorem Framed.refl (s : State) : Framed s s :=
  ⟨s.tasks, s.owed, s.agentWaiters, s.lastEffect, rfl, TasksCleared.refl _⟩

theorem Framed.tasks {s x : State} (h : Framed s x) : TasksCleared s.tasks x.tasks := by
  obtain ⟨ts, ow, ws, L, rfl, htc⟩ := h
  exact htc

theorem Framed.nodup {s x : State} (h : Framed s x) (hN : (s.tasks.map (·.id)).Nodup) :
    (x.tasks.map (·.id)).Nodup := by
  rw [h.tasks.ids]
  exact hN

/-- A clearing keeps every held start's staleness: a task at no step of its line has no held start that is not stale,
and once cleared it waits for none. -/
theorem stale_cleared {s x : State} (h : Framed s x) (w : AgentWaiter) : staleWait x w = "" ↔ staleWait s w = "" := by
  have htc := h.tasks
  obtain ⟨ts, ow, ws, L, rfl, -⟩ := h
  rw [stale_empty_iff, stale_empty_iff]
  have hid : taskIndex ts w.task = taskIndex s.tasks w.task := C5Frames.taskIndex_ids htc.ids w.task
  have hc := htc.2 (taskIndex s.tasks w.task).1
  simp only [taskWithId_eq]
  show (w.generation = s.generation ∧ ∃ t, (if (taskIndex ts w.task).2 = true then
      some (ts.getD (taskIndex ts w.task).1 default) else none) = some t ∧ KeepsWaitAt t w.place ∧
      WantsWait { s with tasks := ts, owed := ow, agentWaiters := ws, lastEffect := L } t w) ↔ _
  rw [hid]
  generalize taskIndex s.tasks w.task = p at hc ⊢
  generalize ts.getD p.1 default = b at hc ⊢
  generalize s.tasks.getD p.1 default = a at hc ⊢
  rcases hc with rfl | ⟨-, -, hs, rfl⟩
  · exact Iff.rfl
  · refine iff_of_false ?_ ?_
    · rintro ⟨-, t, ht, hk, -⟩
      split at ht
      · cases ht
        have h' : ("" : String) = WaitAgent := hk.1
        exact absurd h' (by decide)
      · cases ht
    · rintro ⟨-, t, ht, hk, hw⟩
      split at ht
      · cases ht
        have h1 := hw.1
        rw [← hk.2.1, hs] at h1
        exact Bool.false_ne_true h1
      · cases ht

theorem heldBy_framed {s x : State} (h : Framed s x) (t : Task) (w : AgentWaiter) : HeldBy x t w ↔ HeldBy s t w := by
  unfold HeldBy
  rw [stale_cleared h]
  obtain ⟨ts, ow, ws, L, rfl, -⟩ := h
  exact Iff.rfl

theorem adoptOne_framed {s : State} {x : Stepping} (h : Framed s x.s) (t : Task) : Framed s (adoptOne x t).s := by
  obtain ⟨ts, ow, ws, L, ms, h', -, htc'⟩ := adoptOne_frame x t
  obtain ⟨ts0, ow0, ws0, L0, hx, htc0⟩ := h
  rw [h']
  rw [hx] at htc' ⊢
  exact ⟨ts, ow, ws, L, rfl, htc0.trans htc'⟩

theorem adoptOne_effects (x : Stepping) (t : Task) : ∃ ms, (adoptOne x t).effects = x.effects ++ ms := by
  obtain ⟨ts, ow, ws, L, ms, h', -, -⟩ := adoptOne_frame x t
  exact ⟨ms, by rw [h']⟩

theorem foldl_effects (l : List Task) (x : Stepping) : ∃ ms, (l.foldl adoptOne x).effects = x.effects ++ ms := by
  induction l generalizing x with
  | nil => exact ⟨[], by simp⟩
  | cons t l ih =>
    rw [List.foldl_cons]
    obtain ⟨m1, h1⟩ := adoptOne_effects x t
    obtain ⟨m2, h2⟩ := ih (adoptOne x t)
    exact ⟨m1 ++ m2, by rw [h2, h1, List.append_assoc]⟩

theorem framed_fold (s : State) (at_ : Core.Time) :
    Framed s (s.tasks.foldl adoptOne { s, effects := [], «at» := at_ }).s :=
  adopt_inv (fun x => Framed s x.s) s.tasks _ (Framed.refl s) (fun x y _ hx => adoptOne_framed hx y)

/-! ## One pass -/

theorem taskIndex_mem_found {l : List Task} {t : Task} (ht : t ∈ l) : (taskIndex l t.id).2 = true := by
  rw [C5Frames.taskIndex_eq]
  cases h : l.findIdx? (fun u => u.id == t.id) with
  | none =>
    rw [List.findIdx?_eq_none_iff] at h
    exact absurd (h t ht) (by simp)
  | some j => rfl

/-- The task found at the index of an id of a list that holds a task. -/
theorem getD_taskIndex_mem {l : List Task} {id : String} (hne : l ≠ []) :
    l.getD (taskIndex l id).1 default ∈ l := by
  have hlt := taskIndex_lt l id hne
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt]
  exact List.getElem_mem hlt

theorem getD_taskIndex_self {l : List Task} {t : Task} (hN : (l.map (·.id)).Nodup) (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨-, hmem, hid⟩ := C5Frames.taskIndex_found (taskIndex_mem_found ht)
  exact C5Frames.eq_of_ids_nodup hN hmem ht hid

theorem ne_nil_of_cleared {l ts : List Task} (h : TasksCleared l ts) {t : Task} (ht : t ∈ l) : ts ≠ [] := by
  intro h0
  have hl := h.1
  rw [h0, List.length_nil] at hl
  exact List.ne_nil_of_mem ht (List.eq_nil_of_length_eq_zero hl.symm)

/-- A task at no step of its line has no held start that is not stale. -/
theorem held_at_step {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks) {w : AgentWaiter}
    (hh : HeldBy s t w) : (stepAt t t.«at»).2 = true := by
  obtain ⟨htk, hpl, -, -, hst⟩ := hh
  obtain ⟨-, u, hu, hk, hw⟩ := (stale_empty_iff s w).1 hst
  rw [taskWithId_eq, htk, taskIndex_mem_found ht, getD_taskIndex_self hN ht] at hu
  simp only [↓reduceIte, Option.some.injEq] at hu
  subst hu
  have h1 := hw.1
  rw [hpl] at h1
  exact h1

/-- The comparator of the queue of held starts. -/
abbrev byQueue : AgentWaiter → AgentWaiter → Ordering :=
  fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

theorem byQueue_ne {a b : AgentWaiter} (h : a.task ≠ b.task) : byQueue a b ≠ .eq := by
  intro he
  simp only [byQueue, Ordering.then_eq_eq, Std.compare_eq_iff_eq] at he
  exact h he.2.1

/-- A pass keeps every wait of another task than the one it reads. -/
theorem adoptOne_keeps_other {x : Stepping} {y : Task} {w : AgentWaiter} (hw : w ∈ x.s.agentWaiters)
    (hne : w.task ≠ (x.s.tasks.getD (taskIndex x.s.tasks y.id).1 default).id) : w ∈ (adoptOne x y).s.agentWaiters := by
  unfold adoptOne
  dsimp only
  split
  · split
    · unfold holdForAgent
      rw [waitAgent_waiters]
      refine mem_put_of_mem ?_ (byQueue_ne hne)
      rw [mootOwed_eq]
      simpa [bne_iff_ne] using ⟨hw, hne⟩
    · exact hw
  · exact hw

/-- A pass keeps every held start of the input. -/
theorem adoptOne_keeps_held {s : State} {x : Stepping} (hx : Framed s x.s) (hN : (s.tasks.map (·.id)).Nodup)
    {t : Task} (ht : t ∈ s.tasks) {w : AgentWaiter} (hw : w ∈ x.s.agentWaiters) (hh : HeldBy s t w) (y : Task) :
    w ∈ (adoptOne x y).s.agentWaiters := by
  by_cases hid : w.task = (x.s.tasks.getD (taskIndex x.s.tasks y.id).1 default).id
  · have hT := hx.tasks
    have hne := ne_nil_of_cleared hT ht
    have humem := getD_taskIndex_mem (id := y.id) hne
    generalize hu : x.s.tasks.getD (taskIndex x.s.tasks y.id).1 default = u at hid humem
    obtain ⟨a, ha, hc⟩ := hT.mem humem
    have hat : a = t := C5Frames.eq_of_ids_nodup hN ha ht (hc.id.symm.trans (hid.symm.trans hh.1))
    subst hat
    have hhx : HeldBy x.s u w := (heldBy_framed hx u w).2
      ⟨hid, hh.2.1.trans hc.same.2.2.1.symm, hh.2.2.1, hh.2.2.2.1, hh.2.2.2.2⟩
    have hnl : legacyAgentWait x.s u = false := by
      rw [Bool.eq_false_iff]
      intro hl
      exact ((legacy_iff _ _).1 hl).2 ⟨w, hw, hhx⟩
    unfold adoptOne
    simp only [hu, hnl, Bool.false_eq_true, ↓reduceIte]
    exact hw
  · exact adoptOne_keeps_other hw hid

/-- The stepping a pass holds `y`'s start from: the tasks owed at its place and role withdrawn. -/
def withdrawn (x : Stepping) (y : Task) : Stepping :=
  mootOwed x (fun o => o.task == y.id && o.place == y.«at» && o.role == (stepAt y y.«at»).1.role) Core.EntrySuperseded

/-- The wait a pass holds for task `y`. -/
def held (x : Stepping) (y : Task) : AgentWaiter :=
  newWait (withdrawn x y) y (stepAt y y.«at»).1 { (default : Owe) with claim := claimOf x.s y y.«at» }
    (withdrawn x y).«at»

theorem adoptOne_eq {x : Stepping} {y : Task} (hu : x.s.tasks.getD (taskIndex x.s.tasks y.id).1 default = y)
    (hl : legacyAgentWait x.s y = true) (hst : (stepAt y y.«at»).2 = true) :
    adoptOne x y = waitAgent (withdrawn x y) y (stepAt y y.«at»).1 { (default : Owe) with claim := claimOf x.s y y.«at» }
      (withdrawn x y).«at» := by
  unfold adoptOne
  simp only [hu, hl, hst, ↓reduceIte]
  rfl

/-- Where it holds `y`'s start, a pass holds `held x y`, and its `await_agent` is that wait's episode. -/
theorem adoptOne_holds {x : Stepping} {y : Task} (hu : x.s.tasks.getD (taskIndex x.s.tasks y.id).1 default = y)
    (hl : legacyAgentWait x.s y = true) (hst : (stepAt y y.«at»).2 = true) :
    held x y ∈ (adoptOne x y).s.agentWaiters ∧
      ∃ f ∈ (adoptOne x y).effects, f.kind = EffectAwaitAgent ∧ f.id = (held x y).episode := by
  rw [adoptOne_eq hu hl hst]
  generalize hq : withdrawn x y = q
  have hh : held x y = newWait q y (stepAt y y.«at»).1 { (default : Owe) with claim := claimOf x.s y y.«at» } q.«at» := by
    rw [← hq]; rfl
  rw [hh]
  refine ⟨?_, ?_⟩
  · rw [waitAgent_waiters]
    exact mem_put_self _ _ _
  · have hW := waitAgent_eq q y (stepAt y y.«at»).1 { (default : Owe) with claim := claimOf x.s y y.«at» } q.«at»
    dsimp only at hW
    rw [hW]
    exact ⟨_, List.mem_append_right _ List.mem_cons_self, rfl, rfl⟩

/-- The wait a pass holds for a task the input holds, waiting for its agent at a step of its line, is a held start of
it: of the input's generation, at its place, not stale; its episode is the `await_agent`'s id. -/
theorem held_fresh {s : State} {x : Stepping} (hx : Framed s x.s) (hN : (s.tasks.map (·.id)).Nodup) {y : Task}
    (hy : y ∈ s.tasks) (hw : AgentWaiting y) (hst : (stepAt y y.«at»).2 = true) (h0 : (held x y).episode ≠ 0) :
    HeldBy s y (held x y) := by
  obtain ⟨ts, ow, ws, L, hxs, -⟩ := hx
  have hq : (withdrawn x y).s.generation = s.generation := by
    simp only [withdrawn, mootOwed_eq, hxs]
  have hgen : (held x y).generation = s.generation := hq
  refine ⟨rfl, rfl, h0, hgen, ?_⟩
  have hget := getD_taskIndex_self hN hy
  have hf := taskIndex_mem_found hy
  generalize hi : (taskIndex s.tasks y.id).1 = i at hget
  have hti : taskIndex s.tasks y.id = (i, true) := Prod.ext hi hf
  obtain ⟨hrun, hwait⟩ := hw
  have hcl : claimOf x.s y y.«at» = claimOf s y y.«at» := by unfold claimOf; rw [hxs]
  unfold staleWait
  rw [taskWithId_eq]
  simp only [held, newWait, hq, ne_eq, not_true_eq_false, ↓reduceIte, hti, hget]
  simp only [KeepsWaitAt, WantsWait, hrun, hwait, hst, hcl, true_or, not_true_eq_false, ↓reduceIte, and_self,
    implies_true, true_and, and_true, not_false_eq_true, Bool.not_true, Bool.false_eq_true]

/-! ## The event's rules -/

theorem step_adopt (s : State) (at_ : Core.Time) :
    step s (NewAdoptLegacyAgentWaits at_) = adoptLegacyAgentWaits s at_ := by
  simp [step, NewAdoptLegacyAgentWaits, EventAdoptLegacyAgentWaits, EventReport, EventDelivered, EventPullRequest,
    EventAgentAvailable, EventAwaitAgent, EventSettle, EventSettleStart, EventWorkPoint]

theorem step_adopt_framed (s : State) (at_ : Core.Time) : Framed s (step s (NewAdoptLegacyAgentWaits at_)).1 := by
  rw [step_adopt, adopt_foldl]
  exact framed_fold s at_

/-- `t`'s wait is settled in `x`: `t` has a held start there, or no task of its id waits for its agent. -/
def Settled (s x : State) (t : Task) : Prop :=
  (∃ w ∈ x.agentWaiters, HeldBy s t w) ∨ ∀ u ∈ x.tasks, u.id = t.id → u.wait ≠ WaitAgent

theorem adoptOne_settled {s : State} {x : Stepping} (hx : Framed s x.s) (hN : (s.tasks.map (·.id)).Nodup)
    {t : Task} (ht : t ∈ s.tasks) (h : Settled s x.s t) (y : Task) : Settled s (adoptOne x y).s t := by
  rcases h with ⟨w, hw, hh⟩ | h
  · exact Or.inl ⟨w, adoptOne_keeps_held hx hN ht hw hh y, hh⟩
  · exact Or.inr fun u hu hid hw => h u ((adoptOne_cleared x y).mem_waiting hu hw) hid hw

/-- The pass over `t` settles `t`'s wait. -/
theorem adoptOne_settles {s : State} {x : Stepping} (hx : Framed s x.s) (hN : (s.tasks.map (·.id)).Nodup)
    {t : Task} (ht : t ∈ s.tasks) (hwt : AgentWaiting t) (h0 : ∀ f ∈ (adoptOne x t).effects, f.id ≠ 0) :
    Settled s (adoptOne x t).s t := by
  have hT := hx.tasks
  have hNx := hx.nodup hN
  have humem := getD_taskIndex_mem (id := t.id) (ne_nil_of_cleared hT ht)
  have hfound : (taskIndex x.s.tasks t.id).2 = true := by
    rw [C5Frames.taskIndex_ids hT.ids]
    exact taskIndex_mem_found ht
  have huid := (C5Frames.taskIndex_found hfound).2.2
  generalize hu : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = u at humem huid
  obtain ⟨a, ha, hc⟩ := hT.mem humem
  have hat : a = t := C5Frames.eq_of_ids_nodup hN ha ht (hc.id.symm.trans huid)
  subst hat
  have honly : ∀ u' ∈ x.s.tasks, u'.id = a.id → u' = u :=
    fun u' hu' hid => C5Frames.eq_of_ids_nodup hNx hu' humem (hid.trans huid.symm)
  rcases hc with rfl | ⟨-, -, -, rfl⟩
  · by_cases hle : legacyAgentWait x.s u = true
    · by_cases hst : (stepAt u u.«at»).2 = true
      · obtain ⟨hmem, f, hf, -, hfid⟩ := adoptOne_holds hu hle hst
        exact Or.inl ⟨held x u, hmem, held_fresh hx hN ht hwt hst (by rw [← hfid]; exact h0 f hf)⟩
      · refine Or.inr fun u' hu' hid hw' => ?_
        have hpass : (adoptOne x u).s.tasks = putTask x.s.tasks (taskIndex x.s.tasks u.id).1 { u with wait := "" } := by
          unfold adoptOne
          simp only [hu, hle, hst, ↓reduceIte, Bool.false_eq_true]
        have hu'x := (adoptOne_cleared x u).mem_waiting hu' hw'
        have he := honly u' hu'x hid
        subst he
        have hlt := taskIndex_lt x.s.tasks u'.id (ne_nil_of_cleared hT ht)
        have hNp := ((adoptOne_cleared x u').ids ▸ hNx : (((adoptOne x u').s.tasks).map (·.id)).Nodup)
        have hat' : (adoptOne x u').s.tasks.getD (taskIndex x.s.tasks u'.id).1 default = { u' with wait := "" } := by
          rw [hpass]
          exact C5Frames.getD_set_self hlt
        have hmem' : { u' with wait := "" } ∈ (adoptOne x u').s.tasks := by
          rw [← hat', List.getD_eq_getElem?_getD,
            List.getElem?_eq_getElem (by rw [hpass]; simpa [putTask] using hlt)]
          exact List.getElem_mem _
        have hsame := C5Frames.eq_of_ids_nodup hNp hu' hmem' rfl
        have h' : WaitAgent = ("" : String) := by
          have := congrArg Task.wait hsame
          rw [← hw']
          exact this
        exact absurd h' (by decide)
    · obtain ⟨w, hw, hh⟩ : ∃ w ∈ x.s.agentWaiters, HeldBy x.s u w := by
        by_cases hex : ∃ w ∈ x.s.agentWaiters, HeldBy x.s u w
        · exact hex
        · exact absurd ((legacy_iff _ _).2 ⟨hwt, hex⟩) hle
      have hh' := (heldBy_framed hx u w).1 hh
      exact Or.inl ⟨w, adoptOne_keeps_held hx hN ht hw hh' u, hh'⟩
  · refine Or.inr fun u' hu' hid hw' => ?_
    have he := honly u' ((adoptOne_cleared x _).mem_waiting hu' hw') hid
    subst he
    have h' : ("" : String) = WaitAgent := hw'
    exact absurd h' (by decide)

/-- Over a fold from a framed stepping: every settled wait stays settled, and every task of the list that waits for its
agent is settled at its end. -/
theorem fold_settles {s : State} (hN : (s.tasks.map (·.id)).Nodup) :
    ∀ (l : List Task) (x : Stepping), (∀ t ∈ l, t ∈ s.tasks) → Framed s x.s →
      IdsNonZero (l.foldl adoptOne x).effects →
      (∀ t ∈ s.tasks, Settled s x.s t → Settled s (l.foldl adoptOne x).s t) ∧
      (∀ t ∈ l, AgentWaiting t → Settled s (l.foldl adoptOne x).s t)
  | [], _, _, _, _ => ⟨fun _ _ h => h, fun _ ht => absurd ht List.not_mem_nil⟩
  | y :: l, x, hl, hx, hI => by
    rw [List.foldl_cons] at hI ⊢
    have hx' := adoptOne_framed hx y
    obtain ⟨ih1, ih2⟩ := fold_settles hN l (adoptOne x y) (fun t ht => hl t (List.mem_cons_of_mem _ ht)) hx' hI
    refine ⟨fun t ht h => ih1 t ht (adoptOne_settled hx hN ht h y), fun t ht hwt => ?_⟩
    rcases List.mem_cons.mp ht with rfl | ht'
    · have hy : t ∈ s.tasks := hl t List.mem_cons_self
      obtain ⟨ms, hms⟩ := foldl_effects l (adoptOne x t)
      exact ih1 t hy (adoptOne_settles hx hN hy hwt fun f hf => hI f (by rw [hms]; exact List.mem_append_left _ hf))
    · exact ih2 t ht' hwt

/-- After the boot's event every running task that waits for its agent has its held start: `HoldContract.backed`,
from the loader's contract less it (distinct ids), the event minting ids above 0. -/
def AdoptBacks (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (at_ : Core.Time), (s.tasks.map (·.id)).Nodup →
    IdsNonZero (stepFn s (NewAdoptLegacyAgentWaits at_)).2 → Backed (stepFn s (NewAdoptLegacyAgentWaits at_)).1

theorem adopt_backs : AdoptBacks step := by
  intro s at_ hN hI
  rw [step_adopt, adopt_foldl] at hI ⊢
  rw [backed_iff]
  have hF := framed_fold s at_
  intro t1 ht1 hw1
  have ht : t1 ∈ s.tasks := hF.tasks.mem_waiting ht1 hw1.2
  rcases (fold_settles hN s.tasks _ (fun _ h => h) (Framed.refl s) hI).2 t1 ht hw1 with ⟨w, hw, hh⟩ | h
  · exact ⟨w, hw, (heldBy_framed hF t1 w).2 hh⟩
  · exact absurd hw1.2 (h t1 ht1 rfl)

/-- A task that waits for its agent at no step of its line stands, after the boot's event, with its wait cleared:
unstarted, so the engine's start takes it. -/
theorem adopt_clears (s : State) (at_ : Core.Time) (hN : (s.tasks.map (·.id)).Nodup)
    (hI : IdsNonZero (step s (NewAdoptLegacyAgentWaits at_)).2) {t : Task} (ht : t ∈ s.tasks) (hw : AgentWaiting t)
    (hs : (stepAt t t.«at»).2 = false) : { t with wait := "" } ∈ (step s (NewAdoptLegacyAgentWaits at_)).1.tasks := by
  have hB := (backed_iff _).1 (adopt_backs s at_ hN hI)
  have hF := step_adopt_framed s at_
  generalize (step s (NewAdoptLegacyAgentWaits at_)).1 = s1 at hB hF ⊢
  obtain ⟨i, hi, hget⟩ := List.mem_iff_getElem.mp ht
  have hlen : i < s1.tasks.length := hF.tasks.1 ▸ hi
  have hc := hF.tasks.2 i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hlen,
    Option.getD_some, hget] at hc
  rcases hc with hc | ⟨-, -, -, hc⟩
  · have hmem : t ∈ s1.tasks := hc ▸ List.getElem_mem hlen
    obtain ⟨w, -, hh⟩ := hB t hmem hw
    have h1 := held_at_step (hF.nodup hN) hmem hh
    rw [hs] at h1
    exact absurd h1 Bool.false_ne_true
  · exact hc ▸ List.getElem_mem hlen

/-! ## Nothing else changes -/

/-- A pass changes nothing, holds the start of a task of the stepping that the boot reads as a legacy wait, or clears a
wait and writes no obligation, held start or effect. -/
theorem adoptOne_cases (x : Stepping) (y : Task) :
    adoptOne x y = x ∨
      (∃ u ∈ x.s.tasks, legacyAgentWait x.s u = true ∧
        adoptOne x y = waitAgent (withdrawn x u) u (stepAt u u.«at»).1
          { (default : Owe) with claim := claimOf x.s u u.«at» } (withdrawn x u).«at») ∨
      ((adoptOne x y).s.owed = x.s.owed ∧ (adoptOne x y).s.agentWaiters = x.s.agentWaiters ∧
        (adoptOne x y).effects = x.effects) := by
  unfold adoptOne
  dsimp only
  split
  · rename_i hl
    have hne : x.s.tasks ≠ [] := by
      intro h0
      rw [h0, List.getD_nil] at hl
      exact absurd ((legacy_iff _ _).1 hl).1.1 (by decide)
    split
    · exact Or.inr (Or.inl ⟨_, getD_taskIndex_mem hne, hl, rfl⟩)
    · exact Or.inr (Or.inr ⟨rfl, rfl, rfl⟩)
  · exact Or.inl rfl

/-- The owed task `o` is not owed at the place and role of a task of `s` that waits for its agent. -/
def OwedElsewhere (s : State) (o : Owed) : Prop :=
  ∀ t ∈ s.tasks, AgentWaiting t → ¬ (o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

/-- The wait `w` is of no task of `s` that waits for its agent. -/
def WaitElsewhere (s : State) (w : AgentWaiter) : Prop := ∀ t ∈ s.tasks, AgentWaiting t → w.task ≠ t.id

/-- The effects the event may emit: a `Moot` (C5 fixes its cause, `moot_only_at_withdrawal`: an owed task of the place
and role, or an earlier held start, of a task the event holds the start of), an `await_agent` of a task that waits for
its agent, at its place and role, or the `open` of a start. -/
def AdoptEffect (s : State) (f : Effect) : Prop :=
  f.kind = EffectMoot ∨
    f.kind = EffectAwaitAgent ∧ (∃ t ∈ s.tasks, AgentWaiting t ∧ f.owe.task = t.id ∧ f.owe.place = t.«at» ∧
      f.owe.role = (stepAt t t.«at»).1.role) ∨
    f.kind = EffectOpen ∧ f.open.kind = "start"

/-- What the event's loop keeps from the input. -/
def Kept (s : State) (x : Stepping) : Prop :=
  Framed s x.s ∧ (∀ o ∈ x.s.owed, o ∈ s.owed) ∧ (∀ o ∈ s.owed, OwedElsewhere s o → o ∈ x.s.owed) ∧
    (∀ w ∈ s.agentWaiters, WaitElsewhere s w → w ∈ x.s.agentWaiters) ∧
    (∀ w ∈ x.s.agentWaiters, w ∈ s.agentWaiters ∨ ∃ t ∈ s.tasks, AgentWaiting t ∧ w.task = t.id ∧ w.place = t.«at») ∧
    (∀ f ∈ x.effects, AdoptEffect s f)

theorem adoptOne_kept {s : State} {x : Stepping} (h : Kept s x) (y : Task) : Kept s (adoptOne x y) := by
  have hF' := adoptOne_framed h.1 y
  rcases adoptOne_cases x y with he | ⟨u, hu, hl, he⟩ | ⟨ho, hws, hef⟩
  · rw [he]; exact h
  · obtain ⟨hF, hown, hoth, hwk, hwfrom, heff⟩ := h
    have hra := ((legacy_iff _ _).1 hl).1
    have hu' : u ∈ s.tasks := hF.tasks.mem_waiting hu hra.2
    refine ⟨hF', ?_, ?_, ?_, ?_, ?_⟩ <;> rw [he]
    · intro o ho
      obtain ⟨ws', L', ms, hw⟩ := waitAgent_frame (withdrawn x u) u (stepAt u u.«at»).1
        { (default : Owe) with claim := claimOf x.s u u.«at» } (withdrawn x u).«at»
      rw [hw] at ho
      simp only [withdrawn, mootOwed_eq, List.mem_filter] at ho
      exact hown o ho.1
    · intro o ho hel
      obtain ⟨ws', L', ms, hw⟩ := waitAgent_frame (withdrawn x u) u (stepAt u u.«at»).1
        { (default : Owe) with claim := claimOf x.s u u.«at» } (withdrawn x u).«at»
      rw [hw]
      simp only [withdrawn, mootOwed_eq, List.mem_filter]
      refine ⟨hoth o ho hel, ?_⟩
      have := hel u hu' hra
      simp only [Bool.not_eq_true', Bool.and_eq_false_iff, beq_eq_false_iff_ne, ne_eq]
      by_cases h1 : o.task = u.id
      · by_cases h2 : o.place = u.«at»
        · exact Or.inr fun h3 => this ⟨h1, h2, h3⟩
        · exact Or.inl (Or.inr h2)
      · exact Or.inl (Or.inl h1)
    · intro w hw hel
      rw [waitAgent_waiters]
      have hne : w.task ≠ u.id := hel u hu' hra
      refine mem_put_of_mem ?_ (byQueue_ne hne)
      simp only [withdrawn, mootOwed_eq, List.mem_filter, bne_iff_ne, ne_eq, decide_not, Bool.not_eq_true',
        decide_eq_false_iff_not]
      exact ⟨hwk w hw hel, hne⟩
    · intro w hw
      rw [waitAgent_waiters] at hw
      rcases mem_put hw with hw | rfl
      · simp only [withdrawn, mootOwed_eq, List.mem_filter] at hw
        exact hwfrom w hw.1
      · exact Or.inr ⟨u, hu', hra, rfl, rfl⟩
    · intro f hf
      have hW := waitAgent_eq (withdrawn x u) u (stepAt u u.«at»).1
        { (default : Owe) with claim := claimOf x.s u u.«at» } (withdrawn x u).«at»
      dsimp only at hW
      rw [hW] at hf
      simp only [withdrawn, mootOwed_eq, List.mem_append, List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with ((hf | hf) | hf) | rfl | rfl
      · exact heff f hf
      · exact Or.inl (mem_emitted_moot hf).1
      · exact Or.inl (startWithdrawals_moot _ _ _ _ _ _ f hf)
      · exact Or.inr (Or.inl ⟨rfl, u, hu', hra, rfl, rfl, rfl⟩)
      · exact Or.inr (Or.inr ⟨rfl, rfl⟩)
  · obtain ⟨-, hown, hoth, hwk, hwfrom, heff⟩ := h
    refine ⟨hF', ?_, ?_, ?_, ?_, ?_⟩
    · rw [ho]; exact hown
    · rw [ho]; exact hoth
    · rw [hws]; exact hwk
    · rw [hws]; exact hwfrom
    · rw [hef]; exact heff

/-- The event changes no row, run or other field of the state; a task only by clearing the wait of one that waits for
its agent at no step of its line (`Framed`, `TasksCleared`); and of the obligations only those of a task that waits for
its agent: the tasks owed at its place and role, and the waits of its id. Every held start of the input stays. Each
effect is a `Moot`, an `await_agent` of such a task at its place and role, or the `open` of a start. -/
theorem adopt_frame_rules (s : State) (at_ : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    Framed s (step s (NewAdoptLegacyAgentWaits at_)).1 ∧
    (∀ o ∈ (step s (NewAdoptLegacyAgentWaits at_)).1.owed, o ∈ s.owed) ∧
    (∀ o ∈ s.owed, OwedElsewhere s o → o ∈ (step s (NewAdoptLegacyAgentWaits at_)).1.owed) ∧
    (∀ w ∈ s.agentWaiters, WaitElsewhere s w → w ∈ (step s (NewAdoptLegacyAgentWaits at_)).1.agentWaiters) ∧
    (∀ t ∈ s.tasks, ∀ w ∈ s.agentWaiters, HeldBy s t w → w ∈ (step s (NewAdoptLegacyAgentWaits at_)).1.agentWaiters) ∧
    (∀ w ∈ (step s (NewAdoptLegacyAgentWaits at_)).1.agentWaiters,
      w ∈ s.agentWaiters ∨ ∃ t ∈ s.tasks, AgentWaiting t ∧ w.task = t.id ∧ w.place = t.«at») ∧
    (∀ f ∈ (step s (NewAdoptLegacyAgentWaits at_)).2, AdoptEffect s f) := by
  rw [step_adopt, adopt_foldl]
  have hK := adopt_inv (Kept s) s.tasks { s, effects := [], «at» := at_ }
    ⟨Framed.refl s, fun _ h => h, fun _ h _ => h, fun _ h _ => h, fun _ h => Or.inl h,
      fun _ h => absurd h List.not_mem_nil⟩ (fun x y _ hx => adoptOne_kept hx y)
  have hH := adopt_inv (fun x => Framed s x.s ∧ ∀ t ∈ s.tasks, ∀ w ∈ s.agentWaiters, HeldBy s t w →
      w ∈ x.s.agentWaiters) s.tasks { s, effects := [], «at» := at_ }
    ⟨Framed.refl s, fun _ _ _ hw _ => hw⟩
    (fun x y _ hx => ⟨adoptOne_framed hx.1 y, fun t ht w hw hh =>
      adoptOne_keeps_held hx.1 hN ht (hx.2 t ht w hw hh) hh y⟩)
  obtain ⟨hF, hown, hoth, hwk, hwfrom, heff⟩ := hK
  exact ⟨hF, hown, hoth, hwk, hH.2, hwfrom, heff⟩

/-! ## A second run -/

/-- A second run of the event changes nothing: every running task that waits for its agent has its held start, so no
task is a legacy wait. -/
theorem adopt_again_changes_nothing (s : State) (at_ at' : Core.Time) (hN : (s.tasks.map (·.id)).Nodup)
    (hI : IdsNonZero (step s (NewAdoptLegacyAgentWaits at_)).2) :
    step (step s (NewAdoptLegacyAgentWaits at_)).1 (NewAdoptLegacyAgentWaits at') =
      ((step s (NewAdoptLegacyAgentWaits at_)).1, []) := by
  have hB := (backed_iff _).1 (adopt_backs s at_ hN hI)
  generalize (step s (NewAdoptLegacyAgentWaits at_)).1 = s1 at hB ⊢
  rw [step_adopt, adopt_foldl]
  have hone : ∀ t, adoptOne { s := s1, effects := [], «at» := at' } t = { s := s1, effects := [], «at» := at' } := by
    intro t
    unfold adoptOne
    dsimp only
    split
    · rename_i hl
      exfalso
      have hne : s1.tasks ≠ [] := by
        intro h0
        rw [h0, List.getD_nil] at hl
        exact absurd ((legacy_iff _ _).1 hl).1.1 (by decide)
      obtain ⟨hw, hno⟩ := (legacy_iff _ _).1 hl
      exact hno (hB _ (getD_taskIndex_mem hne) hw)
    · rfl
  have hfold : ∀ l : List Task, l.foldl adoptOne { s := s1, effects := [], «at» := at' } =
      { s := s1, effects := [], «at» := at' } := by
    intro l
    induction l with
    | nil => rfl
    | cons t l ih => rw [List.foldl_cons, hone, ih]
  rw [hfold]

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

/-- The held start the boot leaves for a task that waits for its agent stands in the queue after the agent-available
fact's reconciling pass, as a held start of that task (`HeldStartOf`). -/
theorem reconciled_keeps {s1 : State} {t : Task} {w : AgentWaiter} (hw : w ∈ s1.agentWaiters) (hh : HeldBy s1 t w)
    (at' : Core.Time) :
    ∃ j < (reconciled s1 at').s.agentWaiters.length, HeldStartOf (reconciled s1 at').s t j ∧
      (reconciled s1 at').s.agentWaiters.getD j default = w := by
  have hmem : w ∈ (reconciled s1 at').s.agentWaiters := by
    show w ∈ s1.agentWaiters.filter _
    exact List.mem_filter.mpr ⟨hw, by simp [hh.2.2.2.2]⟩
  have hF : Framed s1 (reconciled s1 at').s := ⟨s1.tasks, s1.owed, _, _, rfl, TasksCleared.refl _⟩
  obtain ⟨j, hj, hget⟩ := List.mem_iff_getElem.mp hmem
  have hg : (reconciled s1 at').s.agentWaiters.getD j default = w := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
    exact hget
  obtain ⟨h1, h2, h3, h4, h5⟩ := (heldBy_framed hF t w).2 hh
  exact ⟨j, hj, ⟨hj, by rw [hg]; exact h1, by rw [hg]; exact h2, by rw [hg]; exact h3, by rw [hg]; exact h4,
    by rw [hg]; exact h5⟩, hg⟩

/-- The hand-on releases the boot's held start: after the event, a task that waits for its agent at a step of its
line has its held start in the queue the agent-available fact's reconciling pass leaves, and where its agent is free at
its turn (`WaitReady`) and no held start before it starts at that fact, the fact closes it `started`. -/
theorem adopt_released (s : State) (at_ at' : Core.Time) (hN : (s.tasks.map (·.id)).Nodup)
    (hI : IdsNonZero (step s (NewAdoptLegacyAgentWaits at_)).2) {t : Task} (ht : t ∈ s.tasks) (hw : AgentWaiting t)
    (hst : (stepAt t t.«at»).2 = true) :
    ∃ j < (reconciled (step s (NewAdoptLegacyAgentWaits at_)).1 at').s.agentWaiters.length,
      HeldStartOf (reconciled (step s (NewAdoptLegacyAgentWaits at_)).1 at').s t j ∧
      ((step s (NewAdoptLegacyAgentWaits at_)).1.lingers = false →
        WaitReady (reconciled (step s (NewAdoptLegacyAgentWaits at_)).1 at').s j →
        (∀ i < j, ¬ StartReady (reconciled (step s (NewAdoptLegacyAgentWaits at_)).1 at').s i) →
        startedClose (reconciled (step s (NewAdoptLegacyAgentWaits at_)).1 at') j ∈
          (step (step s (NewAdoptLegacyAgentWaits at_)).1
            (NewAgentAvailable at' (step s (NewAdoptLegacyAgentWaits at_)).1.generation)).2) := by
  have hB := (backed_iff _).1 (adopt_backs s at_ hN hI)
  have hF := step_adopt_framed s at_
  generalize (step s (NewAdoptLegacyAgentWaits at_)).1 = s1 at hB hF ⊢
  have ht1 : t ∈ s1.tasks := hF.tasks.keep ht fun h => by
    rw [h.2.2] at hst
    exact Bool.false_ne_true hst
  obtain ⟨w, hwm, hh⟩ := hB t ht1 hw
  obtain ⟨j, hj, hheld, hget⟩ := reconciled_keeps hwm hh at'
  refine ⟨j, hj, hheld, fun hl hready hfirst => ?_⟩
  have hpass := (agent_available s1 (NewAgentAvailable at' s1.generation) rfl rfl).2 hl
  refine startPass_reaches _ 0 _ _ j hpass (Nat.zero_le j) (by rw [Nat.zero_add]; exact hj)
    (fun k _ hk => hfirst k hk) ?_
  exact ⟨hheld.2.2.2.1, hheld.2.2.2.2.1, hheld.2.2.2.2.2, hready⟩

/-- info: 'Workflow.LegacyWaits.adopt_backs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_backs
/-- info: 'Workflow.LegacyWaits.adopt_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_clears
/-- info: 'Workflow.LegacyWaits.adopt_frame_rules' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_frame_rules
/-- info: 'Workflow.LegacyWaits.adopt_again_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_again_changes_nothing
/-- info: 'Workflow.LegacyWaits.adopt_released' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adopt_released

end Workflow.LegacyWaits
