import Cores.Workflow.ProgressEvents

/-!
# An agent's hand-on keeps the invariant within a fact

INFRA-6532. `agentAvailable` (`Step.lean:1584-1600`), the core's `AgentAvailable` and its `WorkPoint` of a start, passes
over the held starts. The first pass (for `AgentAvailable` alone) withdraws each held start that is stale
(`invalidAgentWait`); a stale start is no task's held start (`HeldStart` reads a valid one), so the withdrawal keeps the
invariant (`removeAgentWait_stale_keeps`). Then the start passes (`startPasses`, each a `startPass`) start each held
start that may start: a release where its task waits for its agent there, runs and stands at a step (`invalidAgentWait`,
`agentWaitReady`): its wait ends, nothing holds its start (`NoHolds`), and its start is entered as the release of a wait
enters it (`enterReady` with `fromAgent`); or, since S3, the start of a stale step's held start at its own place, its
task idle at its merge (`rerunStarted`), whose keeping is open (`RerunStartsKeep`).
-/

namespace Workflow.ProgressAvailable

open Workflow Progress ProgressEntry ProgressSettle ProgressEvents

set_option linter.unusedSimpArgs false

/-! ## A loop over steppings -/

theorem keeps_forIn {α β : Type} {P : List (String × Int64)} (l : List α) (init : Stepping × β)
    (f : α → Stepping × β → Id (ForInStep (Stepping × β))) (h0 : ProgressEntry.Keeps P init.1)
    (hf : ∀ a ∈ l, ∀ b : Stepping × β, ProgressEntry.Keeps P b.1 → ProgressEntry.Keeps P (Id.run (f a b)).value.1) :
    ProgressEntry.Keeps P (Id.run (forIn l init f)).1 :=
  forIn_inv (fun b : Stepping × β => ProgressEntry.Keeps P b.1) h0 hf

/-! ## The withdrawal of a stale held start -/

theorem mem_drop_one {α : Type} [Inhabited α] {l : List α} {i : Nat} {w : α} (hw : w ∈ l)
    (hne : w ≠ l.getD i default) : w ∈ l.take i ++ l.drop (i + 1) := by
  by_cases hi : i < l.length
  · have hl : l = l.take i ++ l[i] :: l.drop (i + 1) := by
      rw [← List.drop_eq_getElem_cons hi, List.take_append_drop]
    rw [hl] at hw
    rcases List.mem_append.mp hw with h | h
    · exact List.mem_append_left _ h
    · rcases List.mem_cons.mp h with h | h
      · exact absurd (h.trans (getD_of_lt hi).symm) hne
      · exact List.mem_append_right _ h
  · have hle : l.length ≤ i := by omega
    rw [List.take_of_length_le hle, List.drop_of_length_le (by omega), List.append_nil]
    exact hw

theorem mem_of_drop_one {α : Type} {l : List α} {i : Nat} {w : α} (h : w ∈ l.take i ++ l.drop (i + 1)) : w ∈ l := by
  rcases List.mem_append.mp h with h | h
  · exact List.mem_of_mem_take h
  · exact List.mem_of_mem_drop h

/-- **The withdrawal of a stale held start keeps the invariant**: it was no task's held start. -/
theorem removeAgentWait_stale_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st)
    (i : Nat) (hi : invalidAgentWait st.s (st.s.agentWaiters.getD i default) ≠ "") :
    ProgressEntry.Keeps P (removeAgentWait st i) := by
  refine h.step (grows_removeAgentWait st i) fun hinv => Or.inr ?_
  obtain ⟨hc, hN, hL, hO⟩ := (invAt_iff.mp hinv).1
  obtain ⟨c1, c2, c6, c7, c8, c9, c11⟩ := hc.parts
  have hsub : ∀ w ∈ (removeAgentWait st i).s.agentWaiters, w ∈ st.s.agentWaiters := fun w hw =>
    mem_of_drop_one (l := st.s.agentWaiters) hw
  obtain ⟨n1, n2, n3, n4, n5, n6⟩ := hN
  have hheld : ∀ t, (∃ j, HeldStart st.s t j) → ∃ j, HeldStart (removeAgentWait st i).s t j := fun t hh => by
    obtain ⟨w, hw, hW⟩ := heldStart_iff.mp hh
    refine heldStart_iff.mpr ⟨w, mem_drop_one hw fun he => hi ?_, hW⟩
    rw [← he]
    exact hW.2.2.2.2.1
  refine ⟨contract0_mk c1 c2 (fun w hw => c6 w (hsub w hw)) c7 c8 c9 (noMergeWaits_sub c11 hsub) hc.rerunPlaces
      (owesFresh_of hc.owesFresh rfl rfl)
      (waitsOne_sub hc.waitsOne (by
        show (st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1)).Sublist _
        rw [← List.eraseIdx_eq_take_drop_succ]; exact List.eraseIdx_sublist _ _) rfl)
      hc.rerunsAtMerge hc.passedMergesNothing hc.reviewingIsReviewer hc.noWaitAtMerge hc.unattestingMerges,
    ⟨n1, n2, n3, n4, n5, fun w hw => n6 w (hsub w hw)⟩,
    fun t ht => ⟨(hL t ht).1, fun hr hwa => hheld t ((hL t ht).2.1 hr hwa), fun hq => ?_⟩,
    occupants_of (a := st.s) rfl rfl rfl rfl (fun w hw => Or.inl (hsub w hw)) hO⟩
  exact ProgressSettle.carried_of ((hL t ht).2.2 hq) (hheld t) rfl rfl (fun _ hic => hic)
    (fun _ _ _ hrc => rerunCarried_waiters hrc
      (fun w hw hW => mem_drop_one hw fun he => hi (by rw [← he]; exact hW.2.2.2.2.1))
      (fun w hw _ _ _ => mem_of_drop_one hw))

/-- `mootAgentWait` of a stale held start keeps the invariant. -/
theorem mootAgentWait_stale_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st)
    (i : Nat) (by_ : Core.Withdrawal) (hi : invalidAgentWait st.s (st.s.agentWaiters.getD i default) ≠ "") :
    ProgressEntry.Keeps P (mootAgentWait st i by_) := by
  unfold mootAgentWait
  exact removeAgentWait_stale_keeps (emit_keeps h _) i hi

/-! ## The first pass: the stale held starts withdrawn -/

/-- Each pass of the first loop keeps the invariant. -/
theorem moot_pass_keeps {P : List (String × Int64)} (b : Stepping × Nat) (h : ProgressEntry.Keeps P b.1) :
    ProgressEntry.Keeps P (Id.run
      (if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
        if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
          ForInStep.yield
            (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
        else ForInStep.yield (b.1, b.2 + 1)
      else ForInStep.yield (b.1, b.2 + 1))).value.1 := by
  split
  · split
    · rename_i _ hs
      exact mootAgentWait_stale_keeps h _ _ (by simpa using hs)
    · exact h
  · exact h


/-! ## What a held start that may start says of its task -/

/-- A valid held start of a task that does not hold the start of its stale step at the wait's place (`rerunWaits`;
S3, point 3, keys that held start to its own place): of the generation, its task found by its id, waiting for its
agent at the wait's place, where its line has the wait's step on the wait's claim. Restated for S3 (old form: no
`hrr`; a valid held start was always its task's wait for its agent). -/
theorem valid_wait {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hrr : rerunWaits (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place ∧
      (stepAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place).2 = true ∧
      claimOf s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = w.claim := by
  rw [← staleWait_eq] at h
  unfold staleWait at h
  split at h
  · simp [Core.RunEnd] at h
  · rename_i hg
    rw [taskWithId_eq] at h
    cases hf : (taskIndex s.tasks w.task).2
    · simp [hf, Core.TaskWithdrawn] at h
    · simp only [hf, ↓reduceIte] at h
      split at h
      · simp [Core.EntrySuperseded] at h
      · rename_i hk
        split at h
        · simp [Core.NoLongerWanted] at h
        · rename_i hw
          have hk' : KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place := by
            by_cases hc : KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place
            · exact hc
            · exact absurd hc hk
          have hw' : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
            by_cases hc : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w
            · exact hc
            · exact absurd hc hw
          have hwa := hk'.1.resolve_right fun hR => by
            have hT := (rerunWaits_iff _ _).mpr hR
            rw [hrr] at hT
            exact absurd hT (by decide)
          exact ⟨by simpa using hg, rfl, hwa.1, hwa.2, hw'.1, hw'.2.2.1⟩

/-- A held start that may start: its task is found by its id and runs. -/
theorem ready_running {s : State} {i : Nat} (h : agentWaitReady s i = true) :
    (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state = TaskRunning := by
  unfold agentWaitReady at h
  simp only [Id.run] at h
  by_cases hc : (!(taskIndex s.tasks (s.agentWaiters.getD i default).task).2 ||
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state != TaskRunning ||
      (s.agentWaiters.getD i default).childrenHeld ||
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).agentHeldByChildren) = true
  · simp only [hc, ↓reduceIte] at h
    exact absurd h (by decide)
  · simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not,
      Bool.not_eq_true] at hc
    exact ⟨by simpa using hc.1.1.1, hc.1.1.2⟩

/-! ## The second pass: the release of each held start that may start -/

/-- The held start at index `i`. -/
abbrev heldW (st : Stepping) (i : Nat) : AgentWaiter := st.s.agentWaiters.getD i default

/-- The index of the task it holds. -/
abbrev heldIdx (st : Stepping) (i : Nat) : Nat := (taskIndex st.s.tasks (heldW st i).task).1

/-- The task it holds. -/
abbrev heldT (st : Stepping) (i : Nat) : Task := st.s.tasks.getD (heldIdx st i) default

/-- The release's first writes (`Step.lean:755-760`): the start's close, its wait withdrawn, its task's wait ended. -/
def released (st : Stepping) (i : Nat) : Stepping :=
  let st1 := removeAgentWait (emit st { (default : Effect) with
    kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
               outcome := Core.Started } }).2 i
  { st1 with s.tasks := putTask st1.s.tasks (heldIdx st i) { heldT st i with wait := "" } }

/-- The hold's read of the released start (`Step.lean:761`). -/
abbrev heldHold (st : Stepping) (i : Nat) : Bool × Stepping :=
  holdsStart (released st i) { heldT st i with wait := "" } (heldW st i).start.movedBack (heldW st i).start.report
    default (heldW st i).start.reason

/-- The release where a hold holds the start (`Step.lean:763-765`). -/
abbrev releaseHeld (st : Stepping) (i : Nat) : Stepping :=
  rememberHeldRetroAgent (heldHold st i).2 { heldT st i with wait := "" }.id

/-- The release where nothing holds it: its entry from the wait, with the held start's Fresh (`Step.lean:883-885`). -/
abbrev releaseFree (st : Stepping) (i : Nat) : Stepping :=
  enterReady (heldHold st i).2 ((heldHold st i).2.s.tasks.getD (heldIdx st i) default)
    (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim (heldW st i).start.movedBack
    (heldW st i).start.report (heldW st i).start.reason default true (heldW st i).start.failed
    (heldW st i).start.fresh

theorem grows_released (st : Stepping) (i : Nat) : ProgressEntry.Grows st (released st i) :=
  ((grows_emit st _).trans (grows_removeAgentWait _ i)).trans (grows_of_eq rfl rfl)

/-- The released task: its wait ended. -/
abbrev releasedT (st : Stepping) (i : Nat) : Task := { heldT st i with wait := "" }

/-- What the invariant and a release's guard say of the released task. -/
structure ReleaseFacts (st : Stepping) (i : Nat) : Prop where
  lt : heldIdx st i < st.s.tasks.length
  mem : heldT st i ∈ st.s.tasks
  index : taskIndex st.s.tasks (heldT st i).id = (heldIdx st i, true)
  id : (heldT st i).id = (heldW st i).task
  running : (heldT st i).state = TaskRunning
  waits : (heldT st i).wait = WaitAgent
  place : (heldT st i).«at» = (heldW st i).place
  step : (stepAt (heldT st i) (heldT st i).«at»).2 = true
  claim : claimOf st.s (heldT st i) (heldT st i).«at» = (heldW st i).claim
  unheld : (heldT st i).state ≠ TaskHeld ∧ (heldT st i).state ≠ TaskHeldForChildren ∧
    (heldT st i).state ≠ TaskAwaitingChildren ∧ (heldT st i).agentHeldByChildren = false
  alone : ∀ u ∈ st.s.tasks, u.id = (heldT st i).id → u = heldT st i
  noOccupant : ∀ o ∈ st.s.runningAgents, o.task ≠ (heldT st i).id
  nonMerge : phaseAt (heldT st i) ≠ Merging

private theorem heldPhase {s : State} {t : Task} {i : Nat}
    (hN : (s.tasks.map (·.id)).Nodup) (ht : t ∈ s.tasks) (hM : NoMergeWaits s)
    (h : HeldStart s t i) : phaseAt t ≠ Merging := by
  obtain ⟨hi, hid, hplace, hg, he, hv, -⟩ := h
  obtain ⟨k, hk, hkt⟩ := List.mem_iff_getElem.mp ht
  have ht' : s.tasks.getD k default = t := (getD_of_lt hk).trans hkt
  have hx : taskIndex s.tasks (s.agentWaiters.getD i default).task = (k, true) := by
    rw [hid, ← ht']
    exact C5Frames.taskIndex_nodup hN hk
  rw [← staleWait_eq] at hv
  unfold staleWait at hv
  simp only [hg, ne_self_iff_false, ↓reduceIte, taskWithId_eq, hx, ht'] at hv
  by_cases hkeep : KeepsWaitAt t (s.agentWaiters.getD i default).place
  · by_cases hw : WantsWait s t (s.agentWaiters.getD i default)
    · have hphase := (hw.2.2.2 he).2.2.2.2.2.2
      unfold phaseAt
      rw [← hplace, ← hphase]
      exact hM _ (getD_mem hi)
    · simp [hkeep, hw, Core.NoLongerWanted] at hv
  · simp [hkeep, Core.EntrySuperseded] at hv

/-- What the invariant and a release's guard say of the released task, where the held start is no stale step's
(`rerunWaits`). Restated for S3 (old form: no `hrr`). -/
theorem releaseFacts {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hrr : rerunWaits (heldT st i) (heldW st i).place = false) : ReleaseFacts st i := by
  obtain ⟨-, hf, hw, hat, hok, hcl⟩ := valid_wait hval hrr
  obtain ⟨-, hrun⟩ := ready_running hready
  have hN : (st.s.tasks.map (·.id)).Nodup := h.1.1.1
  obtain ⟨hlt, hmem, hid⟩ := C5Frames.taskIndex_found hf
  have hti : taskIndex st.s.tasks (heldW st i).task = (heldIdx st i, true) := by
    rw [show (heldIdx st i, true) = ((taskIndex st.s.tasks (heldW st i).task).1,
      (taskIndex st.s.tasks (heldW st i).task).2) by rw [hf]]
  have hti' : taskIndex st.s.tasks (heldT st i).id = (heldIdx st i, true) := by rw [hid]; exact hti
  have halone : ∀ u ∈ st.s.tasks, u.id = (heldT st i).id → u = heldT st i := fun u hu he =>
    task_of_id hN hti' hu he
  refine ⟨hlt, hmem, hti', hid, hrun, hw, hat, by rw [hat]; exact hok, by rw [hat]; exact hcl,
    h.2.1.2.2.2.2.1 _ hmem, halone, ?_, ?_⟩
  · intro o ho he
    obtain ⟨u, hu, hu', hidle⟩ := h.2.2.2.2 o ho
    obtain rfl := halone u hu (hu'.trans he)
    rcases hidle with ⟨hi, -⟩ | ⟨-, hj, -⟩
    · exact absurd (hw.symm.trans hi.2) (by decide)
    · exact absurd (hw.symm.trans hj) (by decide)
  · obtain ⟨j, hj⟩ := Ledger.waits h.2.2.1 _ hmem hrun hw
    exact heldPhase hN hmem (invAt_iff.mp h).1.contract.noMergeWaits hj

theorem released_tasks (st : Stepping) (i : Nat) :
    (released st i).s.tasks = putTask st.s.tasks (heldIdx st i) (releasedT st i) := rfl

/-- The index of the released task, where the tasks' ids are distinct: found again by its id. -/
theorem released_index {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hlt : heldIdx st i < st.s.tasks.length) :
    taskIndex (released st i).s.tasks (releasedT st i).id = (heldIdx st i, true) := by
  rw [released_tasks]
  exact taskIndex_putTask h.1.1.1 hlt rfl

/-- The hold reads nothing under the invariant, and writes at most the released task's told holds. -/
theorem heldHold_task {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hlt : heldIdx st i < st.s.tasks.length) :
    (heldHold st i).1 = false ∧ Fr (released st i) (heldHold st i).2 ∧
      view ((heldHold st i).2.s.tasks.getD (heldIdx st i) default) = view (releasedT st i) ∧
      (heldHold st i).2.s.tasks.length = st.s.tasks.length := by
  have hget : (released st i).s.tasks.getD (heldIdx st i) default = releasedT st i := by
    rw [released_tasks]; exact getD_putTask_self hlt
  obtain ⟨h1, hF⟩ := fr_holdsStart (released st i) (releasedT st i) (heldW st i).start.movedBack
    (heldW st i).start.report default (reason := (heldW st i).start.reason) h.2.1.2.1 h.2.1.2.2.1 h.2.1.2.2.2.1
    (by rw [released_index h hlt, hget])
  refine ⟨h1, hF, ?_, ?_⟩
  · rw [view_getD hF.1.tasks, hget]
  · rw [length_of_view hF.1.tasks, released_tasks, putTask, List.length_set]

/-- **A release where a hold holds the start keeps the invariant**: under the invariant no hold holds it; on a wrapped
counter the release only adds effects. -/
theorem releaseHeld_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hrr : rerunWaits (heldT st i) (heldW st i).place = false)
    (hh : (heldHold st i).1 = true) : ProgressEntry.Keeps P (releaseHeld st i) := by
  rcases hb with hb | hi
  · refine Or.inl (hb.grows ?_)
    exact ((grows_released st i).trans
      (grows_holdsStart _ _ _ _ _ (reason := (heldW st i).start.reason))).trans
      (grows_rememberHeldRetroAgent _ _)
  · rw [(heldHold_task hi (releaseFacts hi hval hready hrr).lt).1] at hh
    exact absurd hh (by decide)

/-- The start of a stale step's held start at its own place (`startPass`'s S3 branch, LEGION 2026-12-17 23:31Z,
point 3): the held start's close, its withdrawal, then the entry of the stale step on the task as it stood there, every
task kept as it stood. -/
abbrev rerunStarted (st : Stepping) (i : Nat) : Stepping :=
  let X := removeAgentWait (emit st { (default : Effect) with
    kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
               outcome := Core.Started } }).2 i
  { enterReady X { heldT st i with «at» := (heldW st i).place } (stepAt (heldT st i) (heldW st i).place).1
      (heldW st i).claim (heldW st i).start.movedBack (heldW st i).start.report (heldW st i).start.reason default true
      (heldW st i).start.failed (heldW st i).start.fresh with s.tasks := X.s.tasks }

/-- **One start pass keeps the invariant** (`startPass`), given what a release keeps where nothing holds its start and
what the start of a stale step's held start at its own place keeps: each held start it starts is a stale step's
(`rerunWaits`), or released, where a hold holds it (`releaseHeld_keeps`) or not. -/
theorem startPass_keeps {P : List (String × Int64)} {g : Int64} {point : Option WorkPoint}
    (hfree : ∀ (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
      invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
      rerunWaits (heldT st i) (heldW st i).place = false → (heldHold st i).1 = false →
      ProgressEntry.Keeps P (releaseFree st i))
    (hrerun : ∀ (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
      invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
      rerunWaits (heldT st i) (heldW st i).place = true → ProgressEntry.Keeps P (rerunStarted st i))
    {x : Stepping} (h : ProgressEntry.Keeps P x) : ProgressEntry.Keeps P (startPass x g point) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => ProgressEntry.Keeps P b.1) h ?_
  intro _ _ b hb0
  split
  · exact hb0
  · rename_i hg
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hg
    obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, h5⟩ := hg
    have hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "" := by simpa using h3
    have hre : agentWaitReady b.1.s b.2 = true := by simpa using h5
    split
    · rename_i hrr
      dsimp only [Id.run, ForInStep.value]
      exact hrerun b.1 b.2 hb0 hv hre (by simpa [heldIdx, heldT, heldW] using hrr)
    · rename_i hrr
      have hrr' : rerunWaits (heldT b.1 b.2) (heldW b.1 b.2).place = false := by
        simpa [heldIdx, heldT, heldW] using hrr
      split
      · rename_i hh
        dsimp only [Id.run, ForInStep.value]
        exact releaseHeld_keeps hb0 hv hre hrr' hh
      · rename_i hh
        dsimp only [Id.run, ForInStep.value]
        exact hfree b.1 b.2 hb0 hv hre hrr' (Bool.eq_false_iff.mpr hh)

/-- **An agent's hand-on keeps the invariant within a fact**, given what a release keeps where nothing holds its
start and what the start of a stale step's held start at its own place keeps: the withdrawal of the stale held starts,
then the start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z), each of which keeps it (`startPass_keeps`). -/
theorem agentAvailable_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {g : Int64}
    {point : Option WorkPoint} (h : InvAt P s)
    (hfree : ∀ (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
      invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
      rerunWaits (heldT st i) (heldW st i).place = false → (heldHold st i).1 = false →
      ProgressEntry.Keeps P (releaseFree st i))
    (hrerun : ∀ (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
      invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
      rerunWaits (heldT st i) (heldW st i).place = true → ProgressEntry.Keeps P (rerunStarted st i)) :
    ∃ st : Stepping, agentAvailable s at_ g point = (st.s, st.effects) ∧ ProgressEntry.Keeps P st := by
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := at_ } := ProgressEntry.Keeps.start h
  have hmoot : ∀ (b0 : Stepping × Nat), ProgressEntry.Keeps P b0.1 →
      ProgressEntry.Keeps P (Id.run (forIn s.agentWaiters b0 fun _ b =>
        if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
          if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
            ForInStep.yield
              (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
          else ForInStep.yield (b.1, b.2 + 1)
        else ForInStep.yield (b.1, b.2 + 1))).1 := fun b0 hb0 =>
    keeps_forIn _ _ _ hb0 fun _ _ b hb => moot_pass_keeps b hb
  have hstart : ∀ (n : Nat) (x : Stepping), ProgressEntry.Keeps P x →
      ProgressEntry.Keeps P (startPasses g point n x) :=
    fun n x hx => by
      induction n generalizing x with
      | zero => exact hx
      | succ n ih =>
        unfold startPasses
        split
        · exact ih (startPass_keeps hfree hrerun hx)
        · exact startPass_keeps hfree hrerun hx
  unfold agentAvailable
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨_, rfl, h0⟩
  · split
    · split
      · exact ⟨_, rfl, hmoot _ h0⟩
      · exact ⟨_, rfl, hstart _ _ (hmoot _ h0)⟩
    · split
      · exact ⟨_, rfl, h0⟩
      · exact ⟨_, rfl, hstart _ _ h0⟩

/-! ## `AgentAvailable` and a `WorkPoint` -/

theorem step_agentAvailable {s : State} {e : Event} (hk : e.kind = EventAgentAvailable) :
    step s e = agentAvailable s e.«at» e.agentGeneration none := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable]

theorem step_workPoint {s : State} {e : Event} (hk : e.kind = EventWorkPoint) :
    step s e = if e.point.kind = "start" then agentAvailable s e.«at» s.generation (some e.point) else (s, []) := by
  by_cases hp : e.point.kind = "start"
  · simp [step, hk, hp, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
      EventSettle, EventSettleStart, EventWorkPoint]
  · simp [step, hk, hp, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
      EventSettle, EventSettleStart, EventWorkPoint, EventSignOff, EventBackward, EventRetry, EventWorkerLost]

/-- The release where nothing holds the start, of a held start that is no stale step's, keeps the invariant, for every
list of starts still owed. Restated for S3 (old form: no `rerunWaits` premise; S3's stale steps' held starts take the
start pass's other branch, `RerunStartsKeep`). -/
def ReleasesKeep : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
    invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
    rerunWaits (heldT st i) (heldW st i).place = false → (heldHold st i).1 = false →
    ProgressEntry.Keeps P (releaseFree st i)

/-- A stale-step release enters the held start at its own place, not at the task's merge. -/
def RerunStartsKeep : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
    invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
    rerunWaits (heldT st i) (heldW st i).place = true → ProgressEntry.Keeps P (rerunStarted st i)

theorem eventKeeps_agentAvailable_of (hR : ReleasesKeep) (hS : RerunStartsKeep) :
    EventKeeps step EventAgentAvailable := by
  intro e s P hk h _ hid
  rw [step_agentAvailable hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventAgentAvailable]
  rw [hpend]
  obtain ⟨st, heq, hK⟩ := agentAvailable_keeps_of (at_ := e.«at») (g := e.agentGeneration) (point := none) h
    (hR P) (hS P)
  rw [heq] at hid ⊢
  exact hK.invAt hid

theorem eventKeeps_workPoint_of (hR : ReleasesKeep) (hS : RerunStartsKeep) : EventKeeps step EventWorkPoint := by
  intro e s P hk h _ hid
  rw [step_workPoint hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventWorkPoint]
  rw [hpend]
  split
  · obtain ⟨st, heq, hK⟩ := agentAvailable_keeps_of (at_ := e.«at») (g := s.generation) (point := some e.point) h
      (hR P) (hS P)
    rename_i hp
    simp only [hp, ↓reduceIte] at hid
    rw [heq] at hid ⊢
    exact hK.invAt hid
  · exact h

/-- info: 'Workflow.ProgressAvailable.eventKeeps_agentAvailable_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_agentAvailable_of
/-- info: 'Workflow.ProgressAvailable.eventKeeps_workPoint_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_workPoint_of

end Workflow.ProgressAvailable
