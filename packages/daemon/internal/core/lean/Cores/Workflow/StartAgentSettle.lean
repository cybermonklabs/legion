import Cores.Workflow.StartAgentMove
import Cores.Workflow.AcceptedMark
import Cores.Workflow.SignOffRest

/-!
# The per-agent invariant through a settle

`AgentInv` (the loader's contract, the occupants of live starts apart, tasks of distinct ids) holds after every pass
of a `Settle` and of a `SettleStart`, where it held before:

- `endOverRuns` ends runs: it withdraws owed starts and writes the open runs, and moves no task.
- `releaseHeldRetro` holds a retro again (the task stays held for its children, no live start) or releases it and
  enters its place (`move_entry_keeps`, from the state before the release, where the held task is no live start).
- `joinCarried` marks a join queued: the task keeps every field a live start is read from.
- `settleAttestations` makes passed tasks done (no done task runs), asks an attester to rejoin (it waits for its join
  and owes nothing), or moves a task on (`moveOn`).
- `returnLacking` returns a task to its last implementation step (`returnInput_keeps`, a move's entry) or rejoins an
  attester (it waits for its join and owes nothing).

No pass changes the agent queue or the generation, so every held start stays held where its task keeps the fields
`invalidAgentWait` reads. Each entry takes the copy's id contract (`StartAgentMove.entry_inv`): each pass only adds
effects (`grows_*`), so the ids the settle mints above 0 keep the counter at or above 0 before each entry.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep

set_option linter.unusedSimpArgs false

namespace StartAgentSettle

/-! ## Changes that start nothing -/

/-- A live start stays live where its task keeps its state, its wait, its id, its place and its line, the
owed starts only shrink, and each held start of its earlier self stays held. -/
theorem live_of {X Y : State} {u u0 : Task} (hs : u.state = u0.state)
    (hw : u.wait = u0.wait) (hi : u.id = u0.id)
    (ha : u.«at» = u0.«at») (hl : u.line = u0.line) (ho : ∀ o ∈ Y.owed, o ∈ X.owed)
    (hW : WaitsAt X u0 → WaitsAt Y u) (h : LiveTask Y u) : LiveTask X u0 := by
  obtain ⟨h1, h3⟩ := h
  have hstep : stepAt u u.«at» = stepAt u0 u0.«at» := by unfold stepAt; rw [hl, ha]
  refine ⟨hs ▸ h1, ?_⟩
  rcases h3 with ⟨h3, h4⟩ | ⟨o, hoY, h4, h5, h6⟩
  · exact Or.inl ⟨hw ▸ h3, fun hX => h4 (hW hX)⟩
  · exact Or.inr ⟨o, ho o hoY, h4.trans hi, h5.trans ha, h6.trans (by rw [hstep])⟩

/-- A change that puts one task at index `i`, keeping its id, adds no occupant, owes nothing new and keeps the agent
queue and the generation, is calm where the task it puts is a live start only as the task it replaces was, read from
the same line, place and owner's retro. -/
theorem calm_set {X Y : State} {i : Nat} {T : Task} (ht : Y.tasks = X.tasks.set i T)
    (hid : (X.tasks.getD i default).id = T.id) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hg : Y.generation = X.generation)
    (hd : (X.tasks.map (·.id)).Nodup)
    (hT : i < X.tasks.length → LiveTask Y T → Reserves Y T → ∃ u0 ∈ X.tasks, u0.id = T.id ∧ u0.line = T.line ∧
      u0.«at» = T.«at» ∧ u0.ownersRetro = T.ownersRetro ∧ LiveTask X u0) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht]; exact SettleFrame.map_id_set hid, ?_⟩
  intro u hu hl hres
  by_cases hi : i < X.tasks.length
  · rw [ht] at hu
    rcases set_cases hd hi hu with rfl | ⟨hx, hne⟩
    · exact hT hi hl hres
    · have hv : SameValidBut X Y T.id := SameValidBut.set hg ha ht hid
      refine ⟨u, hx, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl ho ?_ hl⟩
      rintro ⟨w, hwm, h1, h2, h3⟩
      exact ⟨w, by rw [hq]; exact hwm, h1, h2,
        by rw [hv w fun e => hne ((h1.symm.trans e).trans hid.symm)]; exact h3⟩
  · have hY : Y.tasks = X.tasks := by rw [ht, List.set_eq_of_length_le (by omega)]
    rw [hY] at hu
    refine ⟨u, hu, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl ho ?_ hl⟩
    rintro ⟨w, hwm, h1, h2, h3⟩
    exact ⟨w, by rw [hq]; exact hwm, h1, h2, by rw [invalidAgentWait_congr hg hY ha]; exact h3⟩

theorem getD_mem {l : List Task} {i : Nat} (hi : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  exact List.getElem_mem hi

theorem done_ne_running : TaskDone ≠ TaskRunning := by unfold TaskDone TaskRunning; decide

theorem waitJoin_ne : WaitJoin ≠ "" := by unfold WaitJoin; decide

/-- A change that makes tasks done and keeps every other task, adds no occupant, owes nothing new and keeps the agent
queue and the generation, is calm: no done task runs, and a task kept holds the held starts it held. -/
theorem calm_done {X Y : State} (hd : DoneEvery X.tasks Y.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (hq : Y.agentWaiters = X.agentWaiters) (hgen : Y.generation = X.generation)
    (hnd : (X.tasks.map (·.id)).Nodup) : Calm X Y := by
  refine ⟨hk, ha, hr, hd.2.1, ?_⟩
  intro u hu hl _
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
  have hjX : j < X.tasks.length := hd.1 ▸ hj
  have hg : Y.tasks.getD j default = Y.tasks[j] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  rcases hd.2.2 j with h | h
  · have hYj : Y.tasks.getD j default = X.tasks.getD j default := hg.trans (by rw [hg] at h; exact h)
    rw [hg] at h
    rw [h] at hl ⊢
    refine ⟨_, getD_mem hjX, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl ho ?_ hl⟩
    rintro ⟨w, hwm, h1, h2, h3⟩
    have hjw : (taskIndex X.tasks w.task).1 = j := by rw [h1, C5Frames.taskIndex_nodup hnd hjX]
    refine ⟨w, by rw [hq]; exact hwm, h1, h2, ?_⟩
    rw [StartAgentMove.invalidAgentWait_alike hgen ha hd.2.1 w hjw (by rw [hYj]) (by rw [hYj]) (by rw [hYj])
      (by rw [hYj]) (by rw [hYj])]
    exact h3
  · rw [hg] at h
    rw [h] at hl
    exact absurd hl.1 done_ne_running

/-! ## The run end -/

/-- `b` is `a` but for owed starts it withdrew, effects it added and fields the invariant does not read. -/
def Withdrawn (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.runningAgentsKnown = a.s.runningAgentsKnown ∧ b.s.ownArchitect = a.s.ownArchitect ∧
    b.s.runningAgents = a.s.runningAgents ∧ (∀ o ∈ b.s.owed, o ∈ a.s.owed) ∧ b.s.agentWaiters = a.s.agentWaiters ∧
    b.s.generation = a.s.generation ∧ ProgressEntry.Grows a b

theorem Withdrawn.refl (a : Stepping) : Withdrawn a a :=
  ⟨rfl, rfl, rfl, rfl, fun _ h => h, rfl, rfl, ProgressEntry.Grows.refl a⟩

theorem Withdrawn.trans {a b c : Stepping} (h1 : Withdrawn a b) (h2 : Withdrawn b c) : Withdrawn a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    fun o h => h1.2.2.2.2.1 o (h2.2.2.2.2.1 o h), h2.2.2.2.2.2.1.trans h1.2.2.2.2.2.1,
    h2.2.2.2.2.2.2.1.trans h1.2.2.2.2.2.2.1, h1.2.2.2.2.2.2.2.trans h2.2.2.2.2.2.2.2⟩

theorem Withdrawn.emit {a b : Stepping} (h : Withdrawn a b) (e : Effect) : Withdrawn a (Workflow.emit b e).2 :=
  ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2.1, h.2.2.2.2.2.1, h.2.2.2.2.2.2.1,
    h.2.2.2.2.2.2.2.trans (ProgressEntry.grows_emit b e)⟩

theorem Withdrawn.mootOwed {a b : Stepping} (h : Withdrawn a b) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    Withdrawn a (Workflow.mootOwed b m by_) := by
  have g := ProgressEntry.grows_mootOwed b m by_
  rw [mootOwed_eq] at g ⊢
  exact h.trans ⟨rfl, rfl, rfl, rfl, fun o ho => (List.mem_filter.1 ho).1, rfl, rfl, g⟩

theorem Withdrawn.calm {a b : Stepping} (h : Withdrawn a b) : Calm a.s b.s :=
  calm_of_tasks h.1 h.2.1 h.2.2.1 h.2.2.2.1 h.2.2.2.2.1 (waits_of_eq h.2.2.2.2.2.1 h.2.2.2.2.2.2.1 h.1 h.2.2.1)

theorem endOverRuns_withdrawn (st : Stepping) (starting : Option StartPlace) :
    Withdrawn st (endOverRuns st starting) := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, Withdrawn st b0.1 →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, Withdrawn st b.1 → Withdrawn st (Id.run (f r b)).value.1) →
      Withdrawn st (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => Withdrawn st b.1) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine hloop _ _ _ (Withdrawn.refl _) fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact (hb.mootOwed _ _).emit _
    · exact hb.emit _
  · refine hloop _ _ _ (Withdrawn.refl _) fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact (hb.mootOwed _ _).emit _
    · exact hb.emit _

theorem endOverRuns_keeps (st : Stepping) (starting : Option StartPlace) (h : AgentInv st.s) :
    AgentInv (endOverRuns st starting).s :=
  calm_keeps (endOverRuns_withdrawn st starting).calm h

theorem grows_endOverRuns (st : Stepping) (starting : Option StartPlace) :
    ProgressEntry.Grows st (endOverRuns st starting) :=
  (endOverRuns_withdrawn st starting).2.2.2.2.2.2.2

/-! ## A move's entry from a state the invariant holds of -/

/-- An entry of the task at index `i`, put as `T'` with its id, from a stepping the invariant holds of, keeps the
invariant and every task's id, its start fresh or not, under the copy's id contract. -/
theorem enter_keeps {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (h : AgentInv B.s)
    (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hids : IdsPositive (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects)
    (fresh : Bool := false) :
    AgentInv (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended fresh).s ∧
      (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended fresh).s.tasks.map (·.id) =
        B.s.tasks.map (·.id) := by
  have hti0 : taskIndex B.s.tasks T'.id = (i, true) := by
    rw [← hidB]; exact SettleFrame.taskIndex_nodup h.2.2 hlt
  have hX : ({ B with s.tasks := B.s.tasks.set i T' } : Stepping).s.tasks.map (·.id) = B.s.tasks.map (·.id) :=
    SettleFrame.map_id_set hidB
  have htiX : taskIndex ({ B with s.tasks := B.s.tasks.set i T' } : Stepping).s.tasks T'.id = (i, true) := by
    show taskIndex (B.s.tasks.set i T') T'.id = _
    rw [taskIndex_set hidB, hti0]
  have hF := SettleFrame.frame_enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended
    (by rw [htiX]) (by rw [hX]; exact h.2.2)
  exact ⟨StartAgentMove.move_entry_inv B i T' hlt hidB (h.but _) mb c reason ended h0 hids, hF.1.2.2.1.trans hX⟩

/-! ## The release of a held retro -/

theorem holdRetro_calm (x : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice)
    (hid : (x.s.tasks.getD ti default).id = t.id) (hd : (x.s.tasks.map (·.id)).Nodup) :
    Calm x.s (holdRetro x ti t hold n).s ∧ (holdRetro x ti t hold n).s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
  refine ⟨?_, (SettleFrame.frame_holdRetro x ti t hold n hid).1.2.2.1⟩
  have e := holdRetro_eq x ti t hold n
  dsimp only at e
  rw [e]
  have hq : ∀ (T' : Task) (y : Stepping), y.s.tasks = x.s.tasks.set ti T' → T'.id = t.id →
      T'.state = TaskHeldForChildren →
      y.s.runningAgentsKnown = x.s.runningAgentsKnown → y.s.ownArchitect = x.s.ownArchitect →
      y.s.runningAgents = x.s.runningAgents → y.s.owed = x.s.owed → y.s.agentWaiters = x.s.agentWaiters →
      y.s.generation = x.s.generation → Calm x.s y.s := by
    intro T' y ht hT hs hk ha hr ho hw hg
    refine calm_set ht (hid.trans hT.symm) hk ha hr (fun o h => by rw [ho] at h; exact h) hw hg hd ?_
    intro _ hl _
    exact absurd (hs ▸ hl.1) heldForChildren_ne_running
  split <;> (unfold tellEnded; split) <;> exact hq _ _ rfl rfl rfl rfl rfl rfl rfl rfl rfl

/-- A start held for the children (`awaitChildren`) is no live start: the task awaits its children, so it runs not. -/
theorem awaitChildren_calm (x : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (reason : String) (hid : (x.s.tasks.getD ti default).id = t.id) :
    Calm x.s (awaitChildren x ti t mb c reason n).s := by
  have hq : ∀ y : Stepping, y.s.tasks = x.s.tasks.set ti { t with state := TaskAwaitingChildren } →
      y.s.runningAgentsKnown = x.s.runningAgentsKnown → y.s.ownArchitect = x.s.ownArchitect →
      y.s.runningAgents = x.s.runningAgents → y.s.owed = x.s.owed → Calm x.s y.s := by
    intro y ht hk ha hr ho
    refine calm_set ht hid hk ha hr (fun o h => by rw [ho] at h; exact h) ?_
    intro _ hl _
    exact absurd hl.1 awaitingChildren_ne_running
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact hq _ rfl rfl rfl rfl rfl

theorem range_lt {ti n : Nat} (h : ti ∈ List.range' [0:n].start [0:n].size [0:n].step) : ti < n := by
  simp [Std.Legacy.Range.size, List.mem_range'] at h
  omega

/-- The release of the held retros only adds effects. -/
theorem grows_releaseHeldRetro (st : Stepping) : ProgressEntry.Grows st (releaseHeldRetro st) := by
  unfold releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · exact ProgressEntry.Grows.refl _
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_invariant _ _ _ (fun x : Stepping => ProgressEntry.Grows st x) (ProgressEntry.Grows.refl _) ?_
    intro ti x hx
    try dsimp only
    split
    · exact hx
    split
    · exact hx
    split
    · exact hx.trans (ProgressEntry.grows_holdRetro _ _ _ _ _)
    · exact hx.trans (ProgressEntry.Grows.trans (ProgressEntry.grows_of_eq rfl rfl)
        (ProgressEntry.grows_enter _ _ _ _ _ _))

theorem releaseHeldRetro_keeps (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (releaseHeldRetro st).effects) : AgentInv (releaseHeldRetro st).s := by
  revert hids
  unfold releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · intro _
    exact h
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    intro hids
    refine (StartAgentMove.loop_keeps_with _ (fun ti => ti < st.s.tasks.length)
      (fun x : Stepping => x.s.tasks.map (·.id) = st.s.tasks.map (·.id)) ?_ ?_ _ st (fun ti hti => range_lt hti)
      rfl h h0 hids).2
    · intro ti x
      try dsimp only
      split
      · exact ProgressEntry.Grows.refl _
      split
      · exact ProgressEntry.Grows.refl _
      split
      · exact ProgressEntry.grows_holdRetro _ _ _ _ _
      · exact ProgressEntry.Grows.trans (ProgressEntry.grows_of_eq rfl rfl) (ProgressEntry.grows_enter _ _ _ _ _ _)
    · intro ti x hti hxi hx hx0 hxids
      have hlt : ti < x.s.tasks.length := by
        rw [SettleFrame.length_of_ids hxi]; exact hti
      revert hxids
      try dsimp only
      split
      · intro _
        exact ⟨hxi, hx⟩
      split
      · intro _
        exact ⟨hxi, hx⟩
      split
      · -- held again: the task stays held for its children
        intro _
        obtain ⟨hc, hi⟩ := holdRetro_calm x ti (x.s.tasks.getD ti default)
          (retroHoldOf x.s (x.s.tasks.getD ti default)).fst default rfl hx.2.2
        exact ⟨hi.trans hxi, calm_keeps hc hx⟩
      · -- released: its place is entered from the state before, where it held for its children
        intro hxids
        have hB : AgentInv ({ x with s.movedAt := x.«at» } : Stepping).s :=
          calm_keeps (calm_of_tasks rfl rfl rfl rfl (fun _ h => h) (waits_of_eq rfl rfl rfl rfl)) hx
        obtain ⟨h1, h2⟩ := enter_keeps (B := { x with s.movedAt := x.«at» }) (i := ti)
          (T' := { x.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }) rfl hlt false
          (lastReport x.s { x.s.tasks.getD ti default with state := TaskRunning }) "" default
        hB hx0 hxids
        exact ⟨h2.trans hxi, h1⟩

/-! ## The join of the carried joins -/

theorem grows_joinCarried (st : Stepping) : ProgressEntry.Grows st (joinCarried st) := by
  unfold joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · exact ProgressEntry.Grows.refl _
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_invariant _ _ _ (fun x : Stepping => ProgressEntry.Grows st x) (ProgressEntry.Grows.refl _) ?_
    intro ti x hx
    try dsimp only
    split
    · exact hx
    · exact hx.trans (ProgressEntry.Grows.trans (ProgressEntry.grows_putTask _ _ _) (ProgressEntry.grows_emit _ _))

theorem joinCarried_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (joinCarried st).s := by
  unfold joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine (forIn_inv (fun x : Stepping => AgentInv x.s ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id))
      ⟨h, rfl⟩ ?_).1
    intro ti hti x hx
    try dsimp only
    split
    · exact hx
    · -- the join is marked queued: the task keeps every field its start is read from
      dsimp only [Id.run, ForInStep.value]
      refine ⟨StartAgentMove.keeps_alikeAll (X := x.s) rfl rfl rfl (fun _ h => h) rfl rfl
        (StartAgentMove.alikeAll_set x.s.tasks ti (x := { x.s.tasks.getD ti default with joinUnqueued := false })
          ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩⟩) hx.1,
        (SettleFrame.map_id_set (l := x.s.tasks) (i := ti)
          (x := { x.s.tasks.getD ti default with joinUnqueued := false }) rfl).trans hx.2⟩

/-! ## The settle of the attestations -/

/-- Making passed tasks done keeps the invariant: a done task does not run. -/
theorem finishAttested_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (finishAttested st).s := by
  obtain ⟨tasks, told, L, hq⟩ := StartAgentMove.finishRounds_gate (st.s.tasks.length + 1) st
  have hq' : (finishAttested st).s = { st.s with tasks, told, lastEffect := L } := hq
  refine calm_keeps (calm_done (X := st.s) (finishAttested_tasks st) ?_ ?_ ?_ ?_ ?_ ?_ h.2.2) h
  · rw [hq']
  · rw [hq']
  · rw [hq']
  · intro o ho
    rw [hq'] at ho
    exact ho
  · rw [hq']
  · rw [hq']

/-- An attester asked to rejoin waits for its join, and every start owed to it is withdrawn: no live start. -/
theorem rejoin_calm (x : Stepping) (ti : Nat) (hd : (x.s.tasks.map (·.id)).Nodup) :
    Calm x.s (rejoinAttester x ti).s := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Calm.refl _
  · rw [clearRejoinedRound_eq, mootOwed_eq]
    refine calm_set rfl rfl rfl rfl rfl (fun o h => (List.mem_filter.1 h).1) rfl rfl hd ?_
    rintro - ⟨-, -, ⟨hw, -⟩ | ⟨o, ho, hot, -⟩⟩ -
    · exact absurd hw waitJoin_ne
    · have hf := (List.mem_filter.1 ho).2
      simp [hot] at hf

/-- One pass of the settle only adds effects. -/
theorem grows_settlePass (st : Stepping) : ProgressEntry.Grows st (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact ProgressEntry.Grows.refl _
  · refine forIn_invariant _ _ _ (fun x : Stepping => ProgressEntry.Grows st x)
      (ProgressEntry.grows_finishAttested st) ?_
    intro t x hx
    try dsimp only
    repeat' split
    all_goals first
      | exact hx
      | exact hx.trans (ProgressEntry.grows_rejoinAttester _ _)
      | exact hx.trans (ProgressEntry.grows_moveOn _ _ _ _ _)
      | (rw [acceptedMove_s]; exact hx.trans (ProgressEntry.grows_moveOn _ _ _ _ _))

/-! ## The sign-off pass -/

/-- A task the sign-off pass reads signed off stands at an index of the list: past the list, the default task stands at
no step. -/
theorem index_lt_of_signedOff {s : State} {l : List Task} {i : Nat} (h : signedOff s (l.getD i default) = true) :
    i < l.length := by
  refine Classical.byContradiction fun hge => ?_
  have hd : l.getD i default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  rw [hd] at h
  unfold signedOff at h
  rw [show (stepAt (default : Task) (default : Task).«at») = ((stepAt (default : Task) (default : Task).«at»).1, false)
    from Prod.ext rfl (stepAt_nil rfl)] at h
  simp at h

/-- The sign-off pass keeps the invariant, where every move on keeps it: each task signed off at its acceptance moves
on (`moveOn`), and the pass changes nothing else (INFRA-6532 S4). -/
theorem settleSignOffs_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) : AgentInv (settleSignOffs st).s :=
  SignOffRest.settleSignOffs_signed (fun b => AgentInv b.s)
    (fun b ti t hb hlt _ _ _ => by rw [acceptedMove_s]; exact hmove b ti _ _ _ hlt hb) st h.2.2 h

/-- One pass of the settle keeps the invariant, where every move on keeps it. -/
theorem settlePass_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settlePass st).effects) : AgentInv (settlePass st).s := by
  have hgF := ProgressEntry.grows_finishAttested st
  revert hids
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · intro _
    exact h
  · intro hids
    have hF := finishAttested_keeps st h
    refine (StartAgentMove.loop_keeps_with _ (fun t => t ∈ (finishAttested st).s.tasks)
      (fun x : Stepping => x.s.tasks.map (·.id) = (finishAttested st).s.tasks.map (·.id)) ?hg ?hk _ _
      (fun _ ht => ht) rfl hF ?h0 hids).2
    case hg =>
      intro t x
      try dsimp only
      repeat' split
      all_goals first
        | exact ProgressEntry.Grows.refl _
        | exact ProgressEntry.grows_rejoinAttester _ _
        | exact ProgressEntry.grows_moveOn _ _ _ _ _
    case h0 =>
      exact StartAgentMove.counter hgF h0 (StartAgentMove.idsPositive_of_grows
        (StartAgentMove.loop_grows _ ?hg _ _) hids)
    case hk =>
      intro t x ht hxi hx hx0 hxids
      have hmem : t.id ∈ x.s.tasks.map (·.id) := by rw [hxi]; exact List.mem_map_of_mem ht
      obtain ⟨hf, hxl, -⟩ := ProofsReturn.taskIndex_found hmem
      have hrej : AgentInv (rejoinAttester x (taskIndex x.s.tasks t.id).1).s ∧
          (rejoinAttester x (taskIndex x.s.tasks t.id).1).s.tasks.map (·.id) =
            (finishAttested st).s.tasks.map (·.id) :=
        ⟨calm_keeps (rejoin_calm x _ hx.2.2) hx,
          (SettleFrame.rejoin_frame x (taskIndex x.s.tasks t.id).1).1.1.2.2.1.trans hxi⟩
      have hmv : ∀ c e w, IdsPositive (moveOn x (taskIndex x.s.tasks t.id).1 c e w).effects →
          (moveOn x (taskIndex x.s.tasks t.id).1 c e w).s.tasks.map (·.id) =
            (finishAttested st).s.tasks.map (·.id) ∧ AgentInv (moveOn x (taskIndex x.s.tasks t.id).1 c e w).s :=
        fun c e w hm => ⟨(SettleFrame.moveOn_frame x _ c e w hxl hx.2.2).1.1.2.2.1.trans hxi,
          hmove x _ c e w hxl hx hx0 hm⟩
      revert hxids
      try dsimp only
      repeat' split
      all_goals intro hm
      all_goals first
        | exact ⟨hxi, hx⟩
        | exact ⟨hrej.2, hrej.1⟩
        | exact hmv _ _ _ hm

theorem grows_settleRounds (n : Nat) (st : Stepping) : ProgressEntry.Grows st (settleRounds n st) := by
  induction n generalizing st with
  | zero => exact ProgressEntry.Grows.refl _
  | succ n ih =>
    unfold settleRounds
    dsimp only
    split
    · exact grows_settlePass st
    · exact (grows_settlePass st).trans (ih (settlePass st))

/-- The settle of the attestations only adds effects. -/
theorem grows_settleAttestations (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) :=
  grows_settleRounds _ st

/-- Repeating the pass keeps the invariant and passes each move the allocator's bounds. -/
theorem settleAttestations_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleAttestations st).effects) : AgentInv (settleAttestations st).s := by
  have walk (n : Nat) (x : Stepping) (hx : AgentInv x.s) (hx0 : 0 ≤ x.s.lastEffect.toInt)
      (hi : IdsPositive (settleRounds n x).effects) : AgentInv (settleRounds n x).s := by
    induction n generalizing x with
    | zero => exact hx
    | succ n ih =>
      unfold settleRounds at hi ⊢
      dsimp only at hi ⊢
      by_cases hq : ((settlePass x).effects.length == x.effects.length &&
          doneTasks (settlePass x).s.tasks == doneTasks x.s.tasks) = true
      · rw [if_pos hq] at hi ⊢
        exact settlePass_keeps_of hmove x hx hx0 hi
      · rw [if_neg hq] at hi ⊢
        have hp := StartAgentMove.idsPositive_of_grows (grows_settleRounds n (settlePass x)) hi
        exact ih _ (settlePass_keeps_of hmove x hx hx0 hp)
          (StartAgentMove.counter (grows_settlePass x) hx0 hp) hi
  exact walk _ st h h0 hids

/-! ## The return pass -/

theorem lastImplementation_default : lastImplementation (default : Task) = 0 := by decide

/-- A task the return pass returns stands at an index of the list: past the list, the default task has no
implementing place. -/
theorem index_lt_of_implementation {l : List Task} {i : Nat} (h : lastImplementation (l.getD i default) ≠ 0) :
    i < l.length := by
  refine Classical.byContradiction fun hge => h ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  exact lastImplementation_default

/-- The return pass only adds effects. -/
theorem grows_returnLacking (st : Stepping) : ProgressEntry.Grows st (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact ProgressEntry.Grows.refl _
  · refine forIn_invariant _ _ _ (fun x : Stepping => ProgressEntry.Grows st x) (ProgressEntry.Grows.refl _) ?_
    intro t q hq
    show ProgressEntry.Grows st (lackingStep st.s t q)
    unfold lackingStep
    split
    · rw [← returnInput_moved]
      exact hq.trans (ProgressEntry.grows_returnInput _ _ _ _ _)
    · split
      · exact hq.trans (ProgressEntry.grows_rejoinAttester _ _)
      · exact hq

/-- The settle's last pass keeps the invariant: each task it returns is entered at its last implementation step as a
failed input's return enters it (`returnInput_keeps`), and each attester it rejoins waits for its join, owed nothing. -/
theorem returnLacking_keeps (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (returnLacking st).effects) : AgentInv (returnLacking st).s := by
  rw [returnLacking_eq] at hids ⊢
  revert hids
  split
  · intro _
    exact h
  · intro hids
    refine StartAgentMove.loop_keeps _ ?_ ?_ _ st h h0 hids
    · intro t q
      show ProgressEntry.Grows q (lackingStep st.s t q)
      unfold lackingStep
      split
      · rw [← returnInput_moved]
        exact ProgressEntry.grows_returnInput _ _ _ _ _
      · split
        · exact ProgressEntry.grows_rejoinAttester _ _
        · exact ProgressEntry.Grows.refl _
    · intro t q hq hq0 hqids
      change IdsPositive (lackingStep st.s t q).effects at hqids
      show AgentInv (lackingStep st.s t q).s
      revert hqids
      unfold lackingStep
      split
      · rename_i hc
        intro hqids
        have hi : lastImplementation (lackingTask q t) ≠ 0 := by
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
          exact hc.2
        rw [← returnInput_moved] at hqids ⊢
        exact returnInput_keeps _ _ _ _ _ (index_lt_of_implementation hi) hq hq0 hqids
      · split
        · intro _
          exact calm_keeps (rejoin_calm q _ hq.2.2) hq
        · intro _
          exact hq

/-- A whole `Settle` keeps the invariant, where every move on keeps it: the attestations' settle, the owner's
sign-offs, the run end, the release of held retros, the join of the carried joins and the return pass, in that
order. Each pass only adds
effects, so the ids the settle mints above 0 hand each pass its id contract. -/
theorem settle_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (s : State) (at_ : Core.Time) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (settle s at_).2) :
    AgentInv (settle s at_).1 := by
  let A0 : Stepping := { s, effects := [], «at» := at_ }
  let A1 := settleAttestations A0
  let A2 := endOverRuns A1 none
  let A3 := releaseHeldRetro A2
  let A4 := joinCarried A3
  have h5 : IdsPositive (returnLacking A4).effects := hids
  have h4 := StartAgentMove.idsPositive_of_grows (grows_returnLacking A4) h5
  have h3 := StartAgentMove.idsPositive_of_grows (grows_joinCarried A3) h4
  have h2 := StartAgentMove.idsPositive_of_grows (grows_releaseHeldRetro A2) h3
  have h1 := StartAgentMove.idsPositive_of_grows (grows_endOverRuns A1 none) h2
  have c1 : 0 ≤ A1.s.lastEffect.toInt := StartAgentMove.counter (grows_settleAttestations A0) h0 h1
  have c2 : 0 ≤ A2.s.lastEffect.toInt := StartAgentMove.counter (grows_endOverRuns A1 none) c1 h2
  have c3 : 0 ≤ A3.s.lastEffect.toInt := StartAgentMove.counter (grows_releaseHeldRetro A2) c2 h3
  have c4 : 0 ≤ A4.s.lastEffect.toInt := StartAgentMove.counter (grows_joinCarried A3) c3 h4
  have k1 : AgentInv A1.s := settleAttestations_keeps_of hmove A0 h h0 h1
  have k2 : AgentInv A2.s := endOverRuns_keeps A1 none k1
  have k3 : AgentInv A3.s := releaseHeldRetro_keeps A2 k2 c2 h3
  have k4 : AgentInv A4.s := joinCarried_keeps A3 k3
  exact returnLacking_keeps A4 k4 c4 h5

end StartAgentSettle

open StartAgentSettle

/-- The settle of the attestations keeps the per-agent invariant: it makes passed tasks done, asks attesters to rejoin
(each waits for its join, owed nothing), and moves tasks on (`moveOn_keeps`). -/
theorem settleAttestations_keeps (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleAttestations st).effects) : AgentInv (settleAttestations st).s :=
  settleAttestations_keeps_of (fun x ti c n w hti hx hx0 hm => moveOn_keeps x ti c n w hti hx hx0 hm) st h h0 hids

/-- A `Settle` keeps the per-agent invariant. -/
theorem settle_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive (settle s at_).2) : AgentInv (settle s at_).1 :=
  settle_keeps_of (fun x ti c n w hti hx hx0 hm => moveOn_keeps x ti c n w hti hx hx0 hm) s at_ h h0 hids

/-- A `SettleStart`, the run end before a start, keeps the per-agent invariant. -/
theorem settleStart_keeps (s : State) (at_ : Core.Time) (p : StartPlace) (h : AgentInv s) :
    AgentInv (settleStart s at_ p).1 := by
  show AgentInv (endOverRuns { s, effects := [], «at» := at_ } (some p)).s
  exact endOverRuns_keeps _ _ h

/-- The owner's sign-off keeps the per-agent invariant: a refusal changes no task and no occupant; otherwise the
acceptance's row is written, which no reserve reads, and the settle's sign-off pass runs to rest (`settleSignOffsToRest_keeps_of`,
`moveOn_keeps`). -/
theorem signOff_keeps (s : State) (at_ : Core.Time) (task : String) (h : AgentInv s) :
    AgentInv (signOff s at_ task).1 := by
  unfold signOff
  dsimp only
  split
  · exact StartAgentMove.keeps_refuse _ _ _ _ h
  · refine settleSignOffsToRest_keeps_of (fun x ti c n w hti hx => moveOn_keeps x ti c n w hti hx) _ ?_
    exact calm_keeps (calm_of_tasks rfl rfl rfl rfl fun o ho => ho) h

/-- info: 'Workflow.settleAttestations_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps
/-- info: 'Workflow.settle_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps
/-- info: 'Workflow.settleStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_keeps
/-- info: 'Workflow.signOff_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_keeps

end Workflow
