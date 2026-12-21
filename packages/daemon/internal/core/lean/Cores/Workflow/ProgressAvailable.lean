import Cores.Workflow.ProgressEvents
set_option maxErrors 100000

/-!
# An agent's hand-on keeps the invariant within a fact

INFRA-6532. `agentAvailable` (`Step.lean:729-768`), the core's `AgentAvailable` and its `WorkPoint` of a start, runs two
passes over the held starts. The first (for `AgentAvailable` alone) withdraws each held start that is stale
(`invalidAgentWait`); a stale start is no task's held start (`HeldStart` reads a valid one), so the withdrawal keeps the
invariant (`removeAgentWait_stale_keeps`). The second releases each held start that may start: its task waits for its
agent there, runs and stands at a step (`invalidAgentWait`, `agentWaitReady`); its wait ends, nothing holds its start
(`NoHolds`), and its start is entered as the release of a wait enters it (`enterReady` with `fromAgent`).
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
  obtain ⟨n1, n2, n3, n4, n5, n6, n7⟩ := hN
  have hheld : ∀ t, (∃ j, HeldStart st.s t j) → ∃ j, HeldStart (removeAgentWait st i).s t j := fun t hh => by
    obtain ⟨w, hw, hW⟩ := heldStart_iff.mp hh
    refine heldStart_iff.mpr ⟨w, mem_drop_one hw fun he => hi ?_, hW⟩
    rw [← he]
    exact hW.2.2.2.2.1
  refine ⟨contract0_mk c1 c2 (fun w hw => c6 w (hsub w hw)) c7 c8 c9 (noMergeWaits_sub c11 hsub),
    ⟨n1, n2, n3, n4, n5, fun w hw => n6 w (hsub w hw), n7⟩,
    fun t ht => ⟨(hL t ht).1, fun hr hwa => hheld t ((hL t ht).2.1 hr hwa), fun hq => ?_⟩, hO⟩
  exact ProgressSettle.carried_of ((hL t ht).2.2 hq) (hheld t) rfl rfl fun _ hic => hic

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

/-- A valid held start: of the generation, its task found by its id, waiting for its agent at the wait's place, where
its line has the wait's step on the wait's claim. -/
theorem valid_wait {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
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
            · exact False.elim (hk (by simp [hc, hm]))
          have hw' : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
            by_cases hc : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w
            · exact hc
            · exact absurd hc hw
          exact ⟨by simpa using hg, rfl, hk'.1, hk'.2.1, hw'.1, hw'.2.2.1⟩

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
    (heldW st i).start.reason default

/-- The release where a hold holds the start (`Step.lean:763-765`). -/
abbrev releaseHeld (st : Stepping) (i : Nat) : Stepping :=
  rememberHeldRetroAgent (heldHold st i).2 { heldT st i with wait := "" }.id

/-- The release where nothing holds it: its entry from the wait (`Step.lean:766-767`). -/
abbrev releaseFree (st : Stepping) (i : Nat) : Stepping :=
  let q := (heldHold st i).2
  { (enterReady { q with carry := (heldW st i).start.groupReports } (q.s.tasks.getD (heldIdx st i) default)
      (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim (heldW st i).start.movedBack
      (heldW st i).start.report (heldW st i).start.reason default true (heldW st i).start.failed) with carry := [] }

theorem grows_released (st : Stepping) (i : Nat) : ProgressEntry.Grows st (released st i) :=
  ⟨[st.s.lastEffect + 1], by simp [released, emit, removeAgentWait], Or.inr (by simp [released, emit, removeAgentWait])⟩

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

theorem releaseFacts {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hm : memberStanding (heldT st i) (heldW st i).place = false) : ReleaseFacts st i := by
  obtain ⟨-, hf, hw, hat, hok, hcl⟩ := valid_wait hval hm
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
    h.2.1.2.2.2.2.1 _ hmem, halone, fun o ho he => ?_⟩
  obtain ⟨u, hu, hu', hidle⟩ := h.2.2.2.2 o ho
  obtain rfl := halone u hu (hu'.trans he)
  rcases hidle with ⟨hi, -⟩ | ⟨-, hj⟩
  · exact absurd (hw.symm.trans hi.2) (by decide)
  · exact absurd (hw.symm.trans hj) (by decide)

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
    rw [released_tasks]; exact getD_putTask_self hlt _
  obtain ⟨h1, hF⟩ := fr_holdsStart (released st i) (releasedT st i) (heldW st i).start.movedBack
    (heldW st i).start.report (heldW st i).start.reason default h.2.1.2.1 h.2.1.2.2.1 h.2.1.2.2.2.1
    (by rw [released_index h hlt, hget])
  refine ⟨h1, hF, ?_, ?_⟩
  · rw [view_getD hF.1.tasks, hget]
  · rw [length_of_view hF.1.tasks, released_tasks, putTask, List.length_set]

/-- **A release where a hold holds the start keeps the invariant**: under the invariant no hold holds it; on a wrapped
counter the release only adds effects. -/
theorem releaseHeld_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hh : (heldHold st i).1 = true) : ProgressEntry.Keeps P (releaseHeld st i) := by
  rcases hb with hb | hi
  · refine Or.inl (hb.grows ?_)
    exact ((grows_released st i).trans (grows_holdsStart _ _ _ _ _ _)).trans (grows_rememberHeldRetroAgent _ _)
  · rw [(heldHold_task hi (SettleFrame.taskIndex_bound (ready_running hready).1)).1] at hh
    exact absurd hh (by decide)

/-- A member release closes its wait and starts that member, leaving the task at the group's own place. -/
theorem startMemberWait_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat}
    (h : ProgressEntry.Keeps P st) (hr : agentWaitReady st.s i = true)
    (hm : memberStanding (heldT st i) (heldW st i).place = true) :
    ProgressEntry.Keeps P (startMemberWait st (heldIdx st i) i) := by
  let t := heldT st i
  let w := heldW st i
  let f : Effect := { (default : Effect) with kind := EffectClose,
    close := { kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode,
      outcome := Core.Started } }
  let b : Stepping := { removeAgentWait (emit st f).2 i with carry := w.start.groupReports }
  obtain ⟨hf, hrun⟩ := ready_running hr
  obtain ⟨_, ht, hid⟩ := C5Frames.taskIndex_found hf
  obtain ⟨-, hw, hg, hp⟩ := C5Frames.memberStanding_parts hm
  have hplace := C5Frames.isStepPlace_of_grouped hg
  have hn := (isStepPlace_eq_true (mem_groupOf_isStepPlace hplace hp)).2.2
  have hb : ProgressEntry.Keeps P b := by
    rcases h with hbad | hi
    · exact Or.inl (hbad.grows ((grows_emit st f).trans (grows_removeAgentWait (emit st f).2 i)))
    · refine removeAgentWait_keeps (emit_keeps (Or.inr hi) f) i ?_
      intro u hu he _
      have hu' : u = t := C5Frames.eq_of_ids_nodup hi.1.1.1 hu ht (he.trans hid.symm)
      rw [hu', hw]
      decide
  exact enterReady_member_keeps hb ht ⟨hrun, hw⟩ (isStepPlace_eq_true hplace).1 w.place
    (stepAt t w.place).1 hn w.claim w.start.movedBack w.start.report w.start.reason w.start.failed

/--
info: 'Workflow.ProgressAvailable.startMemberWait_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms startMemberWait_keeps

/-- **An agent's hand-on keeps the invariant within a fact**, given what a release keeps where nothing holds its
start. -/
theorem agentAvailable_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {g : Int64}
    {point : Option WorkPoint} (h : InvAt P s)
    (hfree : ∀ (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
      invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
      memberStanding (heldT st i) (heldW st i).place = false → (heldHold st i).1 = false →
      ProgressEntry.Keeps P (releaseFree st i)) :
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
  have hstart : ∀ (l : List AgentWaiter) (b0 : Stepping × Nat), ProgressEntry.Keeps P b0.1 →
      ProgressEntry.Keeps P (Id.run (forIn l b0 fun _ b =>
        if ((b.1.s.agentWaiters.getD b.2 default).episode == 0 || (b.1.s.agentWaiters.getD b.2 default).generation != g ||
            invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "" ||
            point.any (fun p => p.episode != (b.1.s.agentWaiters.getD b.2 default).episode ||
              p.subject != agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) ||
            !agentWaitReady b.1.s b.2) = true then
          ForInStep.yield (b.1, b.2 + 1)
        else if memberStanding (heldT b.1 b.2) (heldW b.1 b.2).place then
          ForInStep.yield (startMemberWait b.1 (heldIdx b.1 b.2) b.2, b.2)
        else if (heldHold b.1 b.2).1 = true then ForInStep.yield (releaseHeld b.1 b.2, b.2)
        else ForInStep.yield (releaseFree b.1 b.2, b.2))).1 := by
    intro l b0 hb0
    refine keeps_forIn _ _ _ hb0 fun _ _ b hb => ?_
    split
    · exact hb
    · rename_i hg
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not,
        Bool.not_eq_false] at hg
      split
      · exact startMemberWait_keeps hb hg.2 (by assumption)
      · rename_i hm
        split
        · rename_i hh
          exact releaseHeld_keeps hb hg.1.1.2 hg.2 hh
        · rename_i hh
          exact hfree b.1 b.2 hb hg.1.1.2 hg.2 (by simpa using hm) (by simpa using hh)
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
      EventSettle, EventSettleStart, EventWorkPoint]

/-- The release where nothing holds the start keeps the invariant, for every list of starts still owed. -/
def ReleasesKeep : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
    invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true →
    memberStanding (heldT st i) (heldW st i).place = false → (heldHold st i).1 = false →
    ProgressEntry.Keeps P (releaseFree st i)

theorem eventKeeps_agentAvailable_of (hR : ReleasesKeep) : EventKeeps step EventAgentAvailable := by
  intro e s P hk h _ hid
  rw [step_agentAvailable hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventAgentAvailable]
  rw [hpend]
  obtain ⟨st, heq, hK⟩ := agentAvailable_keeps_of (at_ := e.«at») (g := e.agentGeneration) (point := none) h
    (hR P)
  rw [heq] at hid ⊢
  exact hK.invAt hid

theorem eventKeeps_workPoint_of (hR : ReleasesKeep) : EventKeeps step EventWorkPoint := by
  intro e s P hk h _ hid
  rw [step_workPoint hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventWorkPoint]
  rw [hpend]
  split
  · obtain ⟨st, heq, hK⟩ := agentAvailable_keeps_of (at_ := e.«at») (g := s.generation) (point := some e.point) h
      (hR P)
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
