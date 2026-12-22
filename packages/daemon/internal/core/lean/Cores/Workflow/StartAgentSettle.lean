import Cores.Workflow.StartAgentMove
import Cores.Workflow.SettleRules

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

open AwaitAgentRepeat StartAgent StartAgentStep StartAgentMove
open Progress (IdsPositive)

set_option linter.unusedSimpArgs false

namespace StartAgentSettle

/-! ## Changes that start nothing -/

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
  rcases hd.2.2 j with h | ⟨-, h⟩
  · have hYj : Y.tasks.getD j default = X.tasks.getD j default := hg.trans (by rw [hg] at h; exact h)
    rw [hg] at h
    rw [h] at hl ⊢
    refine ⟨_, getD_mem hjX, rfl, rfl, rfl, rfl, StartAgentMove.live_of rfl rfl rfl rfl rfl rfl rfl ho ?_ hl⟩
    rintro ⟨w, hwm, h1, h2, h3⟩
    have hjw : (taskIndex X.tasks w.task).1 = j := by rw [h1, C5Frames.taskIndex_nodup hnd hjX]
    refine ⟨w, by rw [hq]; exact hwm, h1, h2, ?_⟩
    rw [StartAgentMove.invalidAgentWait_alike hgen ha hd.2.1 w hjw (by rw [hYj]) (by rw [hYj]) (by rw [hYj])
      (by rw [hYj]) (by rw [hYj]) (by rw [hYj])]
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
    AgentInv (endOverRuns st starting).s := by
  have hLeft := (endOverRuns_withdrawn st starting).2.2.2.2.1
  have e := SettleRules.runsEnded_endOverRuns st starting
  unfold SettleRules.RunsEnded at e
  rw [e] at hLeft ⊢
  exact withdrawStarts_keeps st.s _ _ _ h hLeft (fun _ hr => (List.mem_filter.1 hr).1)

theorem grows_endOverRuns (st : Stepping) (starting : Option StartPlace) :
    ProgressEntry.Grows st (endOverRuns st starting) :=
  (endOverRuns_withdrawn st starting).2.2.2.2.2.2.2

/-! ## A move's entry from a state the invariant holds of -/

/-- An entry of the task at index `i`, put as `T'` with its id, from a stepping the invariant holds of, keeps the
invariant and every task's id, under the copy's id contract. -/
theorem enter_keeps {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (h : AgentInv B.s)
    (h0 : 0 ≤ B.s.lastEffect.toInt)
    (hready : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false → FreeEntryReady B T')
    (hretroReady : (retroHoldOf B.s T').2 = true → EntryFreeOfChildren B T')
    (hchildrenWait : (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = true →
      T'.wait = WaitAgent → grouped T' = false)
    (hLine : (B.s.tasks.getD i default).line = T'.line)
    (hids : IdsPositive (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).effects) :
    AgentInv (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s ∧
      (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended).s.tasks.map (·.id) =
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
  exact ⟨StartAgentMove.move_entry_inv B i T' hlt hidB (h.but _) mb c reason ended h0 hready hretroReady
    hchildrenWait (move_entry_retroPlaces_of h.1.retroPlaces (List.Sublist.refl _) (getD_mem hlt) hidB hLine) hids,
    hF.1.2.2.1.trans hX⟩

/-! ## The release of a held retro -/

private theorem holdRetro_keeps (x : Stepping) (ti : Nat) (hold : RetroHold)
    (hi : ti < x.s.tasks.length) (hHeld : (x.s.tasks.getD ti default).state = TaskHeldForChildren)
    (h : AgentInv x.s) : AgentInv (holdRetro x ti (x.s.tasks.getD ti default) hold default).s := by
  let t := x.s.tasks.getD ti default
  let fresh := !t.retroHeldTold.contains hold.code
  let next : Task := { t with
    state := TaskHeldForChildren, wait := "",
    retroHeldTold := if fresh = true then sortStrings (t.retroHeldTold ++ [hold.code]) else t.retroHeldTold }
  let base : Stepping := { x with s.tasks := x.s.tasks.set ti next }
  have hBase : AgentInv base.s := by
    by_cases hw : t.wait = ""
    · exact keeps_likeAll (Fixed.refl x.s)
        (likeAll_set x.s.tasks ti (t := next) ⟨rfl, rfl, rfl, rfl, hHeld.symm, rfl, hw.symm, rfl⟩) h
    · have hf : taskWithId x.s t.id = some t := by
        rw [taskWithId_eq, C5Frames.taskIndex_nodup h.2.2 hi] <;> rfl
      have hNo (a : AgentOccupant) (ha : a ∈ base.s.runningAgents) (hid : a.task = t.id) : False :=
        hw (h.1.members.2.2.2.2.1 a ha t (by rw [hid, hf]; simp))
      obtain ⟨hFlag, hOwner⟩ := child_entry_facts h (getD_mem hi)
        (fun he => (by decide : TaskHeldForChildren ≠ TaskAwaitingChildren) (hHeld.symm.trans he))
      have F : EntryFrame x.s base.s ti t.id next :=
        ⟨h.2.2, hi, rfl, rfl, rfl, rfl, rfl, fun _ _ => Iff.rfl,
          SameWaitsBut.of_eq rfl _, SameValidBut.set rfl rfl rfl rfl⟩
      have FR := F.rowFrame rfl (fun _ _ => Iff.rfl) (fun _ _ => Iff.rfl) (fun _ _ he => he)
      have hEA := entryAgents_self x.s.runningAgents t.id
      have hSnap := snapshotBut_of h.1 [t.id]
      have hMembers := inactive_entry_member_clauses F FR hEA hSnap
        (fun p => by simp [next, memberStanding, TaskHeldForChildren, TaskRunning, TaskHeld])
        (fun p => by simp [next, memberStanding, TaskHeldForChildren, TaskRunning, TaskHeld])
        h.1.members.2.2.1 (no_waitAgent_of_empty rfl) (Or.inl rfl)
        (fun he => (Bool.false_ne_true (hFlag.symm.trans he)).elim)
        (fun hn he => (hOwner hn he).elim) (Or.inl rfl)
      have hNoLive (p : Int64) (hl : LiveKey base.s next p) : False := by
        rcases hl with ⟨_, hl⟩ | hm
        · exact heldForChildren_ne_running hl.1
        · exact (memberStanding_parts hm.2.1).1.elim heldForChildren_ne_running
            (by decide : TaskHeldForChildren ≠ TaskHeld)
      obtain ⟨h1, h2⟩ := entered_keeps F FR hEA hSnap (apartBut_of' h.2.1 _)
        (fun p hl _ => (hNoLive p hl).elim) (fun a ha he => (hNo a ha he).elim)
        (fun a ha he => (hNo a ha he).elim) h.1.owned hMembers (retroPlaces_set h hi rfl rfl rfl fun _ hr => hr)
        (fun a ha he => (hNo a ha he).elim)
      exact ⟨h1, h2, by unfold C5Frames.DistinctTasks; rw [F.tasks, C5Frames.map_id_set rfl]; exact h.2.2⟩
  rw [holdRetro_eq]
  dsimp only
  split
  · exact keeps_emit _ ((fixed_tellEnded _ _).keeps hBase)
  · exact (fixed_tellEnded _ _).keeps hBase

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
      rename_i hNotSkip
      split
      · intro _
        exact ⟨hxi, hx⟩
      have hHeld : (x.s.tasks.getD ti default).state = TaskHeldForChildren := by
        by_cases he : (x.s.tasks.getD ti default).state = TaskHeldForChildren
        · exact he
        · exact (hNotSkip (by simp [he])).elim
      split
      · -- held again: the task stays held for its children
        intro _
        let hold := (retroHoldOf x.s (x.s.tasks.getD ti default)).fst
        have hIds := (SettleFrame.frame_holdRetro x ti (x.s.tasks.getD ti default) hold default rfl).1.2.2.1
        exact ⟨hIds.trans hxi, holdRetro_keeps x ti hold hlt hHeld hx⟩
      · -- released: its place is entered from the state before, where it held for its children
        intro hxids
        obtain ⟨hFlag, hOwner⟩ := child_entry_facts hx (getD_mem hlt)
          (fun he => (by decide : TaskHeldForChildren ≠ TaskAwaitingChildren) (hHeld.symm.trans he))
        have hB : AgentInv ({ x with s.movedAt := x.«at» } : Stepping).s :=
          Fixed.keeps ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ hx
        let next := { x.s.tasks.getD ti default with state := TaskRunning, wait := "" }
        obtain ⟨h1, h2⟩ := enter_keeps (B := { x with s.movedAt := x.«at» }) (i := ti)
          (T' := next) rfl hlt false (lastReport x.s next) "" default hB hx0
          (fun _ _ => ⟨rfl, rfl, hFlag, hOwner⟩) (fun _ => ⟨hFlag, hOwner⟩)
          (fun _ _ => no_waitAgent_of_empty rfl) rfl hxids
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
      refine ⟨StartAgentMove.keeps_likeAll (X := x.s) ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
        (StartAgentMove.likeAll_set x.s.tasks ti (t := { x.s.tasks.getD ti default with joinUnqueued := false })
          (StartAgentMove.Like.refl _)) hx.1,
        (SettleFrame.map_id_set (l := x.s.tasks) (i := ti)
          (x := { x.s.tasks.getD ti default with joinUnqueued := false }) rfl).trans hx.2⟩

/-! ## The settle of the attestations -/

private theorem lookup_membership {s : State} (hd : C5Frames.DistinctTasks s) {t : Task}
    (ht : t ∈ s.tasks) : t ∈ (taskWithId s t.id).toList := by
  obtain ⟨j, hj, he⟩ := List.mem_iff_getElem.1 ht
  have hGet : s.tasks.getD j default = t := by rw [getD_eq_getElem hj, he]
  rw [taskWithId_eq, ← hGet, C5Frames.taskIndex_nodup hd hj]
  simp

/-- A task-only update preserves recorded rows when every row still has the same task. -/
private theorem passiveTasks_keeps (s : State) (ts : List Task) (h : AgentInv s)
    (hc : Calm s { s with tasks := ts })
    (hRows : ∀ a ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = a.task → t ∈ ts)
    (hMember : ∀ t ∈ ts, ∀ p, memberStanding t p = true → t ∈ s.tasks)
    (hOrdinaryWait : ∀ t ∈ ts, t.wait = WaitAgent → t ∈ s.tasks)
    (hValid : ∀ w, invalidAgentWait { s with tasks := ts } w = invalidAgentWait s w)
    (hDormant : ∀ w, HeldRelease.RevivableAfterTaskWaitClear { s with tasks := ts } w →
      HeldRelease.RevivableAfterTaskWaitClear s w)
    (hChildren : ∀ t ∈ ts, ∃ u ∈ s.tasks, u.id = t.id ∧ u.line = t.line ∧
      u.agentHeldByChildren = t.agentHeldByChildren ∧
      (u.state = TaskAwaitingChildren → t.state = TaskAwaitingChildren)) :
    AgentInv { s with tasks := ts } := by
  let y := { s with tasks := ts }
  have hy : C5Frames.DistinctTasks y := by unfold C5Frames.DistinctTasks; rw [hc.ids]; exact h.2.2
  have hAt (t : Task) (p : Int64) :
      (∃ w ∈ y.agentWaiters, w.task = t.id ∧ w.place = p ∧ invalidAgentWait y w = "") ↔
        ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = p ∧ invalidAgentWait s w = "" := by
    simp only [show y.agentWaiters = s.agentWaiters from rfl, hValid]
  have hKey (t : Task) (p : Int64) : LiveKey y t p ↔ LiveKey s t p := by
    simp only [LiveKey, LiveTask, MemberWaitsAt, MemberLive, hAt, show y.openRuns = s.openRuns from rfl,
      show y.owed = s.owed from rfl, show y.generation = s.generation from rfl]
  have hMembers : SnapshotMemberClauses y := by
    obtain ⟨ha, ⟨hu, hd⟩, hU, hn, hW, hChild, hOwner⟩ := h.1.members
    refine ⟨?_, ⟨?_, ?_⟩, hU, ?_, ?_, ?_, ?_⟩
    · intro a hm t ht hs
      obtain ⟨hts, hid⟩ := taskWithId_mem ht
      exact ha a hm t (by rw [← hid]; exact lookup_membership h.2.2 (hMember t hts a.place hs)) hs
    · intro w hm hv t ht hs
      obtain ⟨hts, hid⟩ := taskWithId_mem ht
      exact hu w hm ((hValid w).symm.trans hv) t
        (by rw [← hid]; exact lookup_membership h.2.2 (hMember t hts w.place hs)) hs
    · exact fun w hm hr => hd w hm (hDormant w hr)
    · exact fun t ht hw => hn t (hOrdinaryWait t ht hw) hw
    · intro a hm t ht
      obtain ⟨_, u, ht', hid, _⟩ := h.1.rows a hm
      obtain ⟨hts, he⟩ := taskWithId_mem ht
      have hEq := C5Frames.eq_of_ids_nodup hy hts (hRows a hm u ht' hid) (he.trans hid.symm)
      subst t
      exact hW a hm _ (by rw [← hid]; exact lookup_membership h.2.2 ht')
    · intro t ht hf
      obtain ⟨u, hu, _, _, he, hs⟩ := hChildren t ht
      exact hs (hChild u hu (he.trans hf))
    · intro t ht hn hid
      obtain ⟨u, hu, he, _, _, hs⟩ := hChildren t ht
      exact hs (hOwner u hu hn (hid.trans he.symm))
  have hRetro : HeldRelease.RetroOpenOffStepPlaces y := by
    refine retroPlaces_frame h.1.retroPlaces (fun _ hr => hr) ?_
    intro t ht
    obtain ⟨u, hu, hi, hl, _, _⟩ := hChildren t ht
    exact ⟨u, hu, hi, hl⟩
  refine calm_keeps ⟨hc.but [], ?_, ?_, ?_, fun hw => hw⟩ h hMembers hRetro
  · intro u hu _ p hm _
    exact ⟨u, hMember u hu p hm.2.1, rfl, rfl, rfl, hm⟩
  · intro a ha _ hr
    obtain ⟨hHeld, t, ht, hid, own, hRow⟩ := hr
    refine ⟨hHeld, t, hRows a ha t ht hid, hid, own, ?_⟩
    simpa only [hKey, StandingMemberRow, hAt, AcceptanceRow] using hRow
  · intro a ha _ hs
    obtain ⟨t, ht, hid, hStand⟩ := hs
    exact ⟨t, hRows a ha t ht hid, hid, by simpa only [hAt] using hStand⟩

/-- Making passed tasks done keeps the invariant: a done task does not run. -/
theorem finishAttested_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (finishAttested st).s := by
  obtain ⟨tasks, told, L, hq⟩ := StartAgentMove.finishRounds_gate (st.s.tasks.length + 1) st
  have hq' : (finishAttested st).s = { st.s with tasks, told, lastEffect := L } := hq
  let y := { st.s with tasks }
  have hD : DoneEvery st.s.tasks y.tasks := by
    have hR := finishAttested_tasks st
    rwa [hq'] at hR
  have hC : Calm st.s y := calm_done hD rfl rfl rfl (fun _ hm => hm) rfl rfl h.2.2
  have oldMem {j : Nat} (hj : j < y.tasks.length) : st.s.tasks.getD j default ∈ st.s.tasks :=
    getD_mem (hD.1 ▸ hj)
  have hRows (a : AgentOccupant) (ha : a ∈ st.s.runningAgents) (t : Task) (ht : t ∈ st.s.tasks)
      (hid : t.id = a.task) : t ∈ y.tasks := by
    obtain ⟨j, hj, hEq⟩ := List.mem_iff_getElem.1 ht
    have hOld : st.s.tasks.getD j default = t := by rw [getD_eq_getElem hj, hEq]
    have hj' : j < y.tasks.length := hD.1.symm ▸ hj
    rcases hD.2.2 j with he | ⟨hp, _⟩
    · exact (he.trans hOld) ▸ getD_mem hj'
    · obtain ⟨_, u, hu, hId, _, hRow⟩ := h.1.rows a ha
      have huEq := C5Frames.eq_of_ids_nodup h.2.2 hu ht (hId.trans hid.symm)
      subst u
      rw [hOld] at hp
      unfold LiveKey LiveTask MemberLive OwnerRow MergeRow UnclaimedRetroRow HeldRow HeldRetroRow
        PlaceZeroRow StandingMemberRow AcceptanceRow RowStands memberStanding at hRow
      simp [hp, TaskPassed, TaskRunning, TaskHeld, TaskHeldForChildren] at hRow
  have hRead (w : AgentWaiter) : invalidAgentWait y w = invalidAgentWait st.s w := by
    rw [← staleWait_eq, ← staleWait_eq]
    unfold staleWait
    rw [show y.generation = st.s.generation from rfl]
    by_cases hg : w.generation = st.s.generation
    · have hn : ¬ (w.generation ≠ st.s.generation) := fun hne => hne hg
      rw [if_neg hn, if_neg hn]
      rw [taskWithId_eq y, taskWithId_eq st.s, C5Frames.taskIndex_ids hD.2.1]
      by_cases hf : (taskIndex st.s.tasks w.task).2 = true
      · rw [if_pos hf, if_pos hf]
        let j := (taskIndex st.s.tasks w.task).1
        rcases hD.2.2 j with he | ⟨hp, he⟩
        · rw [he] <;> rfl
        · rw [he]
          simp [hp, KeepsWaitAt, memberStanding, TaskPassed, TaskDone, TaskRunning, TaskHeld,
            TaskHeldForChildren, TaskAwaitingChildren, WaitAgent]
      · rw [if_neg hf, if_neg hf]
    · rw [if_pos hg, if_pos hg]
  have hDormant (w : AgentWaiter) (hr : HeldRelease.RevivableAfterTaskWaitClear y w) :
      HeldRelease.RevivableAfterTaskWaitClear st.s w := by
    have hw := hr
    obtain ⟨_, _, t, hT, _, _⟩ := hw
    have hf : taskWithId y w.task = some t := by
      cases he : taskWithId y w.task with
      | none => simp [he] at hT
      | some u =>
        have ht : t = u := by simpa [he] using hT
        exact congrArg some ht.symm
    obtain ⟨ht, hid⟩ := taskWithId_mem hT
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
    rw [← getD_eq_getElem hj] at hid hf
    rcases hD.2.2 j with he | ⟨_, he⟩
    · rw [he] at hid hf
      have hOld : taskWithId st.s w.task = some (st.s.tasks.getD j default) := by
        rw [← hid, taskWithId_eq, C5Frames.taskIndex_nodup h.2.2 (hD.1 ▸ hj)]
        rfl
      exact (HeldRelease.revivableAfterTaskWaitClear_iff hOld).2
        ((HeldRelease.revivableAfterTaskWaitClear_iff hf).1 hr)
    · have hs := (HeldRelease.revivableAfterTaskWaitClear_iff hf).1 hr
      rw [he] at hs
      exact (hs.2.2.1 rfl).elim
  have hy : AgentInv y := by
    refine passiveTasks_keeps st.s tasks h hC hRows ?_ ?_ hRead hDormant ?_
    · intro t ht p hp
      obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
      rw [← getD_eq_getElem hj] at hp ⊢
      rcases hD.2.2 j with he | ⟨_, he⟩
      · exact he.symm ▸ oldMem hj
      · rw [he] at hp
        rcases (memberStanding_parts hp).1 with hRun | hHeld <;> contradiction
    · intro t ht hw
      obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
      rw [← getD_eq_getElem hj] at hw ⊢
      rcases hD.2.2 j with he | ⟨_, he⟩
      · exact he.symm ▸ oldMem hj
      · rw [he] at hw
        exact ((by decide : "" ≠ WaitAgent) hw).elim
    · intro t ht
      obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 ht
      rw [← getD_eq_getElem hj]
      refine ⟨_, oldMem hj, ?_⟩
      rcases hD.2.2 j with he | ⟨hp, he⟩
      · rw [he]; exact ⟨rfl, rfl, rfl, id⟩
      · rw [he]
        exact ⟨rfl, rfl, rfl, fun hs => ((by decide : TaskPassed ≠ TaskAwaitingChildren) (hp.symm.trans hs)).elim⟩
  rw [hq']
  exact Fixed.keeps (X := y) ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ hy


/-- The end of the waits for a verifying starts nothing: each task keeps its state, its hold and every start owed to
it, and a released task that is a live start runs, so it waits for its attestation again, which is no empty wait. -/
theorem releaseVerifying_calm (x : Stepping) : Calm x.s (releaseVerifying x).s := by
  rw [releaseVerifying_eq]
  split
  · exact Calm.refl _
  refine ⟨rfl, rfl, rfl, ?_, ?_⟩
  · show ((x.s.tasks.map releasedTask).map (·.id)) = x.s.tasks.map (·.id)
    rw [List.map_map]
    congr 1
    funext t
    obtain ⟨w, hw⟩ := releasedTask_eq t
    show (releasedTask t).id = t.id
    rw [hw]
  · intro u hu hl _
    obtain ⟨u0, hu0, rfl⟩ := List.mem_map.mp hu
    by_cases hv : (u0.wait != WaitVerifying) = true
    · have he : releasedTask u0 = u0 := by unfold releasedTask; rw [if_pos hv]
      rw [he] at hl ⊢
      exact ⟨u0, hu0, rfl, rfl, rfl, rfl, hl⟩
    · have he : releasedTask u0 =
          { u0 with wait := if (u0.state == TaskPassed) = true then "" else WaitAttestation } := by
        unfold releasedTask
        rw [if_neg hv]
      rw [he] at hl ⊢
      have hwa : (if (u0.state == TaskPassed) = true then "" else WaitAttestation) = WaitAttestation := by
        rw [if_neg (by rw [(hl.1 : u0.state = TaskRunning)]; decide)]
      refine ⟨u0, hu0, rfl, rfl, rfl, rfl, ⟨hl.1, hl.2.1, hl.2.2.1, ?_⟩⟩
      rcases hl.2.2.2 with ⟨hw, _⟩ | ⟨o, ho, h4, h5, h6⟩
      · have hw' : (if (u0.state == TaskPassed) = true then "" else WaitAttestation) = "" := hw
        rw [hwa] at hw'
        exact absurd hw' (by show WaitAttestation ≠ ""; decide)
      · exact Or.inr ⟨o, ho, h4, h5, h6⟩

private theorem releaseVerifying_keeps (x : Stepping) (h : AgentInv x.s) :
    AgentInv (releaseVerifying x).s := by
  have hC := releaseVerifying_calm x
  rw [releaseVerifying_eq] at hC ⊢
  split
  · exact h
  let y := { x.s with tasks := x.s.tasks.map releasedTask }
  have hGet (j : Nat) : y.tasks.getD j default = releasedTask (x.s.tasks.getD j default) := by
    change (x.s.tasks.map releasedTask).getD j default = _
    simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
    cases x.s.tasks[j]? <;> rfl
  have hChange {t : Task} (hW : ¬ (t.wait != WaitVerifying) = true) :
      t.wait = WaitVerifying ∧ releasedTask t =
        { t with wait := if t.state == TaskPassed then "" else WaitAttestation } := by
    exact ⟨Decidable.not_not.mp (fun hn => hW (bne_iff_ne.2 hn)), by unfold releasedTask; rw [if_neg hW]⟩
  have hRead (w : AgentWaiter) : invalidAgentWait y w = invalidAgentWait x.s w := by
    rw [← staleWait_eq, ← staleWait_eq]
    unfold staleWait
    rw [show y.generation = x.s.generation from rfl]
    by_cases hg : w.generation = x.s.generation
    · have hn : ¬ (w.generation ≠ x.s.generation) := fun hne => hne hg
      rw [if_neg hn, if_neg hn]
      rw [taskWithId_eq y, taskWithId_eq x.s, C5Frames.taskIndex_ids hC.ids]
      by_cases hf : (taskIndex x.s.tasks w.task).2 = true
      · rw [if_pos hf, if_pos hf, hGet]
        let t := x.s.tasks.getD (taskIndex x.s.tasks w.task).1 default
        by_cases hw : (t.wait != WaitVerifying) = true
        · rw [show releasedTask t = t by unfold releasedTask; rw [if_pos hw]]
          rfl
        · obtain ⟨hWait, he⟩ := hChange hw
          rw [he]
          by_cases hp : t.state = TaskPassed
          · simp [hp, hWait, KeepsWaitAt, memberStanding, TaskPassed, TaskRunning, TaskHeld,
              TaskHeldForChildren, TaskAwaitingChildren, WaitAgent, WaitVerifying]
          · simp [hp, hWait, KeepsWaitAt, memberStanding, WaitAgent, WaitVerifying, WaitAttestation]
      · rw [if_neg hf, if_neg hf]
    · rw [if_pos hg, if_pos hg]
  have hDormant (w : AgentWaiter) (hr : HeldRelease.RevivableAfterTaskWaitClear y w) :
      HeldRelease.RevivableAfterTaskWaitClear x.s w := by
    let j := (taskIndex x.s.tasks w.task).1
    let t := x.s.tasks.getD j default
    by_cases hf : (taskIndex x.s.tasks w.task).2 = true
    · have hNew : taskWithId y w.task = some (releasedTask t) := by
        rw [taskWithId_eq, C5Frames.taskIndex_ids hC.ids, if_pos hf, hGet]
      have hOld : taskWithId x.s w.task = some t := by rw [taskWithId_eq, if_pos hf]
      have hs := (HeldRelease.revivableAfterTaskWaitClear_iff hNew).1 hr
      apply (HeldRelease.revivableAfterTaskWaitClear_iff hOld).2
      by_cases hw : (t.wait != WaitVerifying) = true
      · have he : releasedTask t = t := by unfold releasedTask; rw [if_pos hw]
        rwa [he] at hs
      · obtain ⟨hWait, he⟩ := hChange hw
        rw [he] at hs
        exact ⟨hs.1, hs.2.1, by rw [hWait]; decide, hs.2.2.2⟩
    · have hNew : taskWithId y w.task = none := by
        rw [taskWithId_eq, C5Frames.taskIndex_ids hC.ids, if_neg hf]
      obtain ⟨_, _, t, ht, _⟩ := hr
      simp [hNew] at ht
  refine passiveTasks_keeps x.s _ h hC ?_ ?_ ?_ hRead hDormant ?_
  · intro a ha t ht hid
    have hMem := h.1.members
    have hWait := hMem.2.2.2.2.1 a ha t (hid ▸ lookup_membership h.2.2 ht)
    refine List.mem_map.2 ⟨t, ht, ?_⟩
    unfold releasedTask
    rw [if_pos (by rw [hWait]; decide)]
  · intro t ht p hp
    obtain ⟨u, hu, rfl⟩ := List.mem_map.1 ht
    by_cases hw : (u.wait != WaitVerifying) = true
    · have he : releasedTask u = u := by unfold releasedTask; rw [if_pos hw]
      rwa [he]
    · obtain ⟨_, he⟩ := hChange hw
      rw [he] at hp
      by_cases hs : u.state = TaskPassed
      · rcases (memberStanding_parts hp).1 with hRun | hHeld
        · exact ((by decide : TaskPassed ≠ TaskRunning) (hs.symm.trans hRun)).elim
        · exact ((by decide : TaskPassed ≠ TaskHeld) (hs.symm.trans hHeld)).elim
      · have hm := (memberStanding_parts hp).2.1
        simp [hs, WaitAttestation] at hm
  · intro t ht hw
    obtain ⟨u, hu, rfl⟩ := List.mem_map.1 ht
    by_cases hW : (u.wait != WaitVerifying) = true
    · have he : releasedTask u = u := by unfold releasedTask; rw [if_pos hW]
      rwa [he]
    · obtain ⟨_, he⟩ := hChange hW
      rw [he] at hw
      by_cases hs : u.state = TaskPassed <;> simp [hs, WaitAttestation, WaitAgent] at hw
  · intro t ht
    obtain ⟨u, hu, rfl⟩ := List.mem_map.1 ht
    obtain ⟨w, he⟩ := releasedTask_eq u
    exact ⟨u, hu, by rw [he]; exact ⟨rfl, rfl, rfl, id⟩⟩

private theorem no_live_rejoined {s : State} {t : Task} (hw : t.wait = WaitJoin)
    (hn : ∀ o ∈ s.owed, o.task ≠ t.id) : ¬ LiveTask s t := by
  rintro ⟨-, -, -, ⟨hwait, -⟩ | ⟨o, ho, hid, -⟩⟩
  · exact waitJoin_ne (hw.symm.trans hwait)
  · exact hn o ho hid

/-- The verifying hold and an actual rejoin release the selected task's occupants (`attest.go:1268`, `Step.lean:711`). -/
theorem rejoin_calm (x : Stepping) (ti : Nat) (hd : (x.s.tasks.map (·.id)).Nodup) {c : Bool} :
    let a := x.s.tasks.getD ti default
    let r := rejoinAttester x ti c
    Calm x.s { r.s with runningAgents := x.s.runningAgents } ∧
    r.s.runningAgents =
      if (implements a || !(stepAt a (firstAttesting a)).2) ||
        (aTaskVerifies x.s.tasks && skipWaitVerifying a) then x.s.runningAgents
      else (forgetRunningAgent x a.id).s.runningAgents := by
  dsimp only
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  by_cases hc : (implements (x.s.tasks.getD ti default) ||
      !(stepAt (x.s.tasks.getD ti default) (firstAttesting (x.s.tasks.getD ti default))).2) = true
  · simp only [hc, Bool.true_or, ↓reduceIte]
    exact ⟨Calm.refl _, True.intro⟩
  have hcf := Bool.eq_false_iff.2 hc
  by_cases hv : aTaskVerifies x.s.tasks = true
  · simp only [hcf, hv, Bool.false_or, Bool.false_eq_true, Bool.true_and, ↓reduceIte]
    refine ⟨waitVerifying_calm x ti, ?_⟩
    unfold waitVerifying
    split <;> rfl
  · have hvf := Bool.eq_false_iff.2 hv
    simp only [hcf, hvf, Bool.false_or, Bool.false_and, Bool.false_eq_true, ↓reduceIte,
      clearRejoinedRound_eq, mootOwed_eq]
    constructor
    · refine StartAgentMove.calm_set rfl rfl rfl rfl rfl (fun o h => (List.mem_filter.1 h).1) rfl rfl hd ?_
      intro _ hLive _
      refine (no_live_rejoined rfl ?_ hLive).elim
      intro o ho ht
      have hf := (List.mem_filter.1 ho).2
      simp [ht] at hf
    · by_cases ha : (x.s.runningAgents.any fun o => o.task == (x.s.tasks.getD ti default).id) = true <;>
        cases hk : x.s.runningAgentsKnown <;>
        simp only [emit, forgetRunningAgent, hk, ha, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]

/-- info: 'Workflow.StartAgentSettle.rejoin_calm' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_calm

namespace RejoinOccupants

private def tester : LineStep :=
  { (default : LineStep) with
    phase := Testing, role := Tester, agent := "tester", claim := "I/tester", attests := true }

private def reviewer : LineStep :=
  { (default : LineStep) with
    phase := Reviewing, role := Reviewer, agent := "reviewer", claim := "I/reviewer", together := true }

private def attester : Task :=
  { (default : Task) with id := "a", «at» := 1, state := TaskPassed, line := [tester, reviewer], needs := ["b"] }

private def occupant : AgentOccupant :=
  { (default : AgentOccupant) with task := "a", place := 2, agent := "reviewer", claimAgent := "I/reviewer" }

private def before (a : Task) (verifies : Bool) : Stepping :=
  let input : Task := { (default : Task) with id := "b", «at» := 2, state := TaskDone, passedHead := "hb" }
  let verifier : Task := { (default : Task) with id := "v", state := TaskVerifying }
  { s := { (default : State) with
      issue := "I", generation := 3, lastEffect := 2, attests := true, runningAgentsKnown := true
      tasks := if verifies then [a, input, verifier] else [a, input]
      runningAgents := [occupant]
      owed := [{ (default : Owed) with task := "a", place := 2, role := Reviewer, claim := "I/reviewer", effect := 2 }] }
    effects := [], «at» := 4 }

theorem declined_rejoin :
    let x := before { attester with line := [{ tester with implements := true }, reviewer] } true
    rejoinAttester x 0 = x := by
  rfl

theorem fresh_hold :
    let x := before attester true
    let out := rejoinAttester x 0
    (out.s.tasks.getD 0 default).wait = WaitVerifying ∧
    out.s.runningAgents = [] ∧ out.s.owed = x.s.owed ∧ out.effects = x.effects := by
  exact ⟨rfl, rfl, rfl, rfl⟩

theorem actual_rejoin :
    let out := rejoinAttester (before attester false) 0
    (out.s.tasks.getD 0 default).wait = WaitJoin ∧ out.s.runningAgents = [] ∧
    out.s.owed = [] ∧ out.effects.map (·.kind) = [EffectMoot, EffectJoin] := by
  exact ⟨rfl, rfl, rfl, rfl⟩

theorem already_held :
    let x := before { attester with wait := WaitVerifying } true
    rejoinAttester x 0 = x := by
  rfl

/-- info: 'Workflow.StartAgentSettle.RejoinOccupants.declined_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms declined_rejoin
/-- info: 'Workflow.StartAgentSettle.RejoinOccupants.fresh_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_hold
/-- info: 'Workflow.StartAgentSettle.RejoinOccupants.actual_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms actual_rejoin
/-- info: 'Workflow.StartAgentSettle.RejoinOccupants.already_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms already_held

end RejoinOccupants

private theorem rejoinTask_keeps {s : State} {i : Nat} {next : Task} (hi : i < s.tasks.length)
    (hid : next.id = (s.tasks.getD i default).id)
    (hLine : next.line = (s.tasks.getD i default).line) (hw : next.wait = WaitJoin)
    (hFlag : next.agentHeldByChildren = false)
    (hOwner : s.childrenWait.owner ≠ "" → s.childrenWait.owner ≠ next.id) (h : AgentInv s) :
    AgentInv { s with
      tasks := s.tasks.set i next
      owed := s.owed.filter (fun o => o.task != next.id)
      runningAgents := forgotten s.runningAgents next.id } := by
  let out := { s with
    tasks := s.tasks.set i next
    owed := s.owed.filter (fun o => o.task != next.id)
    runningAgents := forgotten s.runningAgents next.id }
  change AgentInv out
  have hValid : SameValidBut s out next.id := SameValidBut.set rfl rfl rfl hid.symm
  have hWait {u : Task} (hne : u.id ≠ next.id) (p : Int64) :
      (∃ w ∈ out.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait out w = "") ↔
        ∃ w ∈ s.agentWaiters, w.task = u.id ∧ w.place = p ∧ invalidAgentWait s w = "" := by
    constructor
    · rintro ⟨w, hm, ht, hp, hv⟩
      exact ⟨w, hm, ht, hp, (hValid w (ht ▸ hne)).symm.trans hv⟩
    · rintro ⟨w, hm, ht, hp, hv⟩
      exact ⟨w, hm, ht, hp, (hValid w (ht ▸ hne)).trans hv⟩
  have hOwe {u : Task} (hne : u.id ≠ next.id) (p : Int64) (P : Owed → Prop) :
      (∃ o ∈ out.owed, o.task = u.id ∧ o.place = p ∧ P o) ↔
        ∃ o ∈ s.owed, o.task = u.id ∧ o.place = p ∧ P o := by
    constructor
    · rintro ⟨o, hm, ht, hp, hP⟩
      exact ⟨o, (List.mem_filter.1 hm).1, ht, hp, hP⟩
    · rintro ⟨o, hm, ht, hp, hP⟩
      exact ⟨o, List.mem_filter.2 ⟨hm, bne_iff_ne.2 (ht ▸ hne)⟩, ht, hp, hP⟩
  have hKey {u : Task} (hne : u.id ≠ next.id) (p : Int64) :
      LiveKey out u p ↔ LiveKey s u p := by
    have hHead : LiveTask out u ↔ LiveTask s u := by
      unfold LiveTask MemberWaitsAt
      rw [hWait hne, hOwe hne]
    have hSibling : MemberLive out u p ↔ MemberLive s u p := by
      have he := hOwe hne p (fun _ => True)
      simp only [and_true] at he
      unfold MemberLive
      rw [he]
    unfold LiveKey
    rw [hHead, hSibling]
  have hOther {u : Task} {p : Int64} (hu : u ∈ out.tasks) (hl : LiveKey out u p) :
      u ∈ s.tasks ∧ u.id ≠ next.id := by
    rcases set_cases h.2.2 hi hu with rfl | ⟨hu', hne⟩
    · exfalso
      rcases hl with ⟨_, hl⟩ | hm
      · refine no_live_rejoined hw ?_ hl
        intro o ho he
        exact (bne_iff_ne.1 (List.mem_filter.1 ho).2) he
      · exact waitJoin_ne (hw.symm.trans (memberStanding_parts hm.2.1).2.1)
    · exact ⟨hu', hid ▸ hne⟩
  have hAgent {u : Task} (hne : u.id ≠ next.id) (p : Int64) :
      startIdentity out (memberView u p) (stepAt u p).1 (claimOf out u p) =
        startIdentity s (memberView u p) (stepAt u p).1 (claimOf s u p) := by
    change startIdentity { s with runningAgents := forgotten s.runningAgents next.id }
      (memberView u p) (stepAt u p).1 (claimOf s u p) = _
    unfold startIdentity
    dsimp only
    rw [find?_forgotten]
    intro a ha
    have he : (a.task == u.id) = false := by rw [ha]; exact beq_eq_false_iff_ne.2 hne.symm
    simp only [memberView, he, Bool.false_and]
  have hNotOwn {a : AgentOccupant} (ha : a ∈ out.runningAgents) : a.task ≠ next.id :=
    bne_iff_ne.1 (List.mem_filter.1 ha).2
  have hMasked := (h.but next.id).1.2.2.2.2.2.2
  have hTasks : (snapshotWithout out [next.id]).tasks = (snapshotWithout s [next.id]).tasks :=
    congrArg State.tasks (snapshotWithout_setTask s i next hid)
  have hAgents : (snapshotWithout out [next.id]).runningAgents =
      (snapshotWithout s [next.id]).runningAgents := by
    simp only [out, snapshotWithout, forgotten, List.filter_filter]
    apply List.filter_congr
    intro a _
    by_cases he : a.task = next.id <;> simp [he]
  have hPartial : SnapshotMemberClauses (snapshotWithout out [next.id]) :=
    memberClauses_sublist hMasked hTasks rfl rfl rfl (fun a ha => hAgents ▸ ha)
      (List.Sublist.refl _) (fun _ he => (List.mem_filter.1 he).1)
  have hAtKey {t : Task} (ht : t ∈ out.tasks) (he : t.id = next.id) : t = next := by
    rcases set_cases h.2.2 hi ht with hEq | ⟨_, hNe⟩
    · exact hEq
    · exact (hNe (he.trans hid)).elim
  have hMembers : SnapshotMemberClauses out :=
    memberClauses_restoreInactiveTask hPartial
      (fun t ht hT p => by
        rw [hAtKey ht hT]
        apply Bool.eq_false_iff.2
        exact fun he => waitJoin_ne (hw.symm.trans (memberStanding_parts he).2.1))
      (fun _ _ _ _ _ ho he => ((bne_iff_ne.1 (List.mem_filter.1 ho).2) he).elim)
      (fun t ht hT => by
        rw [hAtKey ht hT]
        refine ⟨?_, ?_, ?_, fun hn he => (hOwner hn he).elim⟩
        · intro hA
          exact ((by decide : WaitJoin ≠ WaitAgent) (hw.symm.trans hA)).elim
        · rintro ⟨a, ha, he⟩
          exact (hNotOwn ha he).elim
        · intro he
          cases hFlag.symm.trans he)
  refine ⟨RunningSnapshot.of_parts h.1.1 (h.1.2.1.sublist (forgotten_sublist _ _)) ?_ ?_ ?_ h.1.owned
    hMembers (retroPlaces_set h hi rfl hid hLine fun _ hr => hr), ?_, ?_⟩
  · intro u hu p hl hr
    obtain ⟨hu', hne⟩ := hOther hu hl
    obtain ⟨a, ha, ht, hp, hc, hI⟩ := h.1.2.2.1 u hu' p ((hKey hne p).1 hl) hr
    exact ⟨a, mem_forgotten_of_ne ha (ht ▸ hne), ht, hp, hc, by rw [hAgent hne]; exact hI⟩
  · intro a ha
    obtain ⟨hc, u, hu, ht, hUnheld, hrow⟩ := RunningSnapshot.rows h.1 a (mem_forgotten ha)
    have hne : u.id ≠ next.id := ht ▸ hNotOwn ha
    refine ⟨hc, u, ProgressEntry.mem_set_other hu (hid ▸ hne), ht, hUnheld, ?_⟩
    simpa only [hKey hne, StandingMemberRow, AcceptanceRow, hWait hne] using hrow
  · intro a ha
    obtain ⟨u, hu, ht, hrow⟩ := RunningSnapshot.stands h.1 a (mem_forgotten ha)
    have hne : u.id ≠ next.id := ht ▸ hNotOwn ha
    refine ⟨u, ProgressEntry.mem_set_other hu (hid ▸ hne), ht, ?_⟩
    simpa only [hWait hne] using hrow
  · have back : ∀ id p, LiveKeyId out id p → LiveKeyId s id p := by
      rintro id p ⟨u, hu, ht, hl, hr⟩
      obtain ⟨hu', hne⟩ := hOther hu hl
      exact ⟨u, hu', ht, (hKey hne p).1 hl, hr⟩
    intro a ha b hb hab hca hcb hla hlb
    exact h.2.1 a (mem_forgotten ha) b (mem_forgotten hb) hab hca hcb (back _ _ hla) (back _ _ hlb)
  · unfold C5Frames.DistinctTasks
    change ((s.tasks.set i next).map (·.id)).Nodup
    rw [C5Frames.map_id_set hid.symm]
    exact h.2.2

private theorem rejoin_keeps (x : Stepping) (ti : Nat) (c : Bool) (h : AgentInv x.s)
    (hNotAwaiting : (x.s.tasks.getD ti default).state ≠ TaskAwaitingChildren) :
    AgentInv (rejoinAttester x ti c).s := by
  let a := x.s.tasks.getD ti default
  let r := rejoinAttester x ti c
  by_cases hc : (implements a || !(stepAt a (firstAttesting a)).2) = true
  · unfold rejoinAttester
    simp only [Id.run, pure, bind]
    rw [if_pos hc]
    exact h
  · by_cases hv : aTaskVerifies x.s.tasks = true
    · unfold rejoinAttester
      simp only [Id.run, pure, bind, Bool.eq_false_iff.2 hc, hv, Bool.false_eq_true, ↓reduceIte]
      exact waitVerifying_keeps x ti h
    have hAgents := forget_runningAgents x a.id h.1.1
    let next := { a with
      «at» := firstAttesting a, state := TaskRunning, wait := WaitJoin,
      pass := a.pass + 1, joinAttempt := a.joinAttempt + 1 }
    have hi : ti < x.s.tasks.length := by
      refine Classical.byContradiction fun hge => hc ?_
      have ha : a = default := by
        unfold a
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hge), Option.getD_none]
      rw [ha]
      decide +kernel
    let normalized := { x.s with
      tasks := x.s.tasks.set ti next
      owed := x.s.owed.filter (fun o => o.task != a.id)
      runningAgents := forgotten x.s.runningAgents a.id }
    have hFrame : StartAgentMove.Fixed normalized r.s := by
      unfold r rejoinAttester
      dsimp only [Id.run, pure, bind]
      simp only [Bool.eq_false_iff.2 hc, Bool.eq_false_iff.2 hv, Bool.false_eq_true, ↓reduceIte,
        clearRejoinedRound_eq, mootOwed_eq]
      exact ⟨rfl, rfl, rfl, hAgents, rfl, rfl, rfl, rfl, rfl⟩
    obtain ⟨hFlag, hOwner⟩ := child_entry_facts h (getD_mem_of_lt hi) hNotAwaiting
    exact hFrame.keeps (rejoinTask_keeps hi rfl rfl rfl hFlag hOwner h)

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
      | exact hx.trans (ProgressEntry.grows_rejoinAttester _ _ _)
      | exact hx.trans (ProgressEntry.grows_moveOn _ _ _ _ _)

/-- Carry a fact about the unvisited suffix; a visited task no longer needs that fact. -/
private theorem loop_keeps_tail {α : Type} (f : α → Stepping → Id (ForInStep Stepping))
    (Q : List α → Stepping → Prop)
    (hg : ∀ a b, ProgressEntry.Grows b (ForInStep.run (f a b)))
    (hk : ∀ a l b, Q (a :: l) b → AgentInv b.s → 0 ≤ b.s.lastEffect.toInt →
      IdsPositive (ForInStep.run (f a b)).effects →
        Q l (ForInStep.run (f a b)) ∧ AgentInv (ForInStep.run (f a b)).s) :
    ∀ l b, Q l b → AgentInv b.s → 0 ≤ b.s.lastEffect.toInt →
      IdsPositive (forIn l b f).effects → AgentInv (forIn l b f).s
  | [], _, _, h, _, _ => h
  | a :: l, b, hq, h, h0, hids => by
    have hstep := hk a l b hq h h0
    have hgr := hg a b
    rw [List.forIn_cons] at hids ⊢
    cases hf : f a b with
    | done step =>
      simp only [hf, ForInStep.run, Id.run_bind, Id.run_pure, id_pure, id_run] at hids hstep ⊢
      exact (hstep hids).2
    | yield step =>
      simp only [hf, ForInStep.run, Id.run_bind, Id.run_pure, id_pure, id_run] at hids hstep hgr ⊢
      have hs := idsPositive_of_grows (loop_grows f hg l step) hids
      exact loop_keeps_tail f Q hg hk l step (hstep hs).1 (hstep hs).2 (counter hgr h0 hs) hids

private abbrev RunningMoveKeeps : Prop :=
  ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    ti < x.s.tasks.length → (x.s.tasks.getD ti default).state = TaskRunning →
    AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
      AgentInv (moveOn x ti c n w).s

private def Unvisited (seed todo : List Task) (x : Stepping) : Prop :=
  x.s.tasks.map (·.id) = seed.map (·.id) ∧ (todo.map (·.id)).Nodup ∧ todo ⊆ seed ∧
    ∀ t ∈ todo, SettleFrame.DoneOrSame t (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default)

private theorem unvisited_start (x : Stepping) (h : C5Frames.DistinctTasks x.s) :
    Unvisited x.s.tasks x.s.tasks x := by
  refine ⟨rfl, h, fun _ ht => ht, ?_⟩
  intro t ht
  obtain ⟨_, hi, hid⟩ := ProofsReturn.taskIndex_found (List.mem_map_of_mem ht)
  exact Or.inl (C5Frames.eq_of_ids_nodup h (getD_mem hi) ht hid)

private theorem Unvisited.found {seed : List Task} {x : Stepping} {todo : List Task}
    (h : Unvisited seed todo x) {t : Task} (ht : t ∈ todo) :
    t.id ∈ x.s.tasks.map (·.id) := by
  rw [h.1]
  exact List.mem_map_of_mem (h.2.2.1 ht)

private theorem Unvisited.after {seed l : List Task} {t : Task} {x y : Stepping}
    (h : Unvisited seed (t :: l) x) (hIds : y.s.tasks.map (·.id) = x.s.tasks.map (·.id))
    (hOther : ∀ j, j ≠ (taskIndex x.s.tasks t.id).1 →
      SettleFrame.DoneOrSame (x.s.tasks.getD j default) (y.s.tasks.getD j default)) :
    Unvisited seed l y := by
  obtain ⟨hDistinct, hTail⟩ := List.nodup_cons.1 h.2.1
  obtain ⟨_, _, htId⟩ := ProofsReturn.taskIndex_found (h.found List.mem_cons_self)
  refine ⟨hIds.trans h.1, hTail, fun _ hu => h.2.2.1 (List.mem_cons_of_mem _ hu), ?_⟩
  intro u hu
  have hm := List.mem_cons_of_mem t hu
  obtain ⟨_, _, huId⟩ := ProofsReturn.taskIndex_found (h.found hm)
  have hAway : (taskIndex x.s.tasks u.id).1 ≠ (taskIndex x.s.tasks t.id).1 := by
    intro he
    rw [he] at huId
    exact hDistinct ((htId.symm.trans huId).symm ▸ List.mem_map_of_mem hu)
  rw [C5Frames.taskIndex_ids hIds]
  exact (h.2.2.2 u hm).trans (hOther _ hAway)

private theorem doneOrSame_notAwaiting {a b : Task} (h : SettleFrame.DoneOrSame a b)
    (hne : a.state ≠ TaskAwaitingChildren) : b.state ≠ TaskAwaitingChildren := by
  rcases h with rfl | ⟨_, rfl⟩
  · exact hne
  · decide

private theorem selected_notAwaiting {t : Task} (h : t.state = TaskPassed ∨ t.state = TaskRunning) :
    t.state ≠ TaskAwaitingChildren := by
  rcases h with h | h <;> rw [h] <;> decide

/-- Every selected move keeps the invariant, using the state of the task at the time of its move. -/
theorem settlePass_keeps_of
    (hmove : RunningMoveKeeps)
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
    let seed := (finishAttested st).s.tasks
    let Q := Unvisited seed
    refine loop_keeps_tail _ Q ?hg ?hk _ _ ?hq hF ?hc hids
    case hg =>
      intro t x
      try dsimp only
      repeat' split
      all_goals first
        | exact ProgressEntry.Grows.refl _
        | exact ProgressEntry.grows_rejoinAttester _ _ _
        | exact ProgressEntry.grows_moveOn _ _ _ _ _
    case hq =>
      exact unvisited_start _ hF.2.2
    case hc =>
      exact StartAgentMove.counter hgF h0 (StartAgentMove.idsPositive_of_grows
        (StartAgentMove.loop_grows _ ?hg _ _) hids)
    case hk =>
      intro t l x hq hx hx0 hxids
      let j := (taskIndex x.s.tasks t.id).1
      obtain ⟨_, hxl, _⟩ := ProofsReturn.taskIndex_found (hq.found List.mem_cons_self)
      have hCurrent := hq.2.2.2 t List.mem_cons_self
      have hNext {y : Stepping} (hFrame : SettleFrame.Frame j x y) : Q l y :=
        hq.after hFrame.1.2.2.1 hFrame.2
      have hrej (c : Bool) (hr : t.state = TaskPassed ∨ t.state = TaskRunning) :
          Q l (rejoinAttester x j c) ∧ AgentInv (rejoinAttester x j c).s :=
        ⟨hNext (SettleFrame.rejoin_frame x j c).1,
          rejoin_keeps x j c hx (doneOrSame_notAwaiting hCurrent (selected_notAwaiting hr))⟩
      have hmv (c : Handoff) (n : Notice) (w : StepRecord) (hr : t.state = TaskRunning)
          (hm : IdsPositive (moveOn x j c n w).effects) : Q l (moveOn x j c n w) ∧ AgentInv (moveOn x j c n w).s := by
        have hs : (x.s.tasks.getD j default).state = TaskRunning := by
          rw [hCurrent.of_ne (by rw [hr]; decide)]
          exact hr
        exact ⟨hNext (SettleFrame.moveOn_frame x j c n w hxl hx.2.2).1, hmove x j c n w hxl hs hx hx0 hm⟩
      revert hxids
      try dsimp only
      repeat' split
      all_goals intro hm
      all_goals first
        | exact ⟨hNext (SettleFrame.Frame.refl j x), hx⟩
        | refine hrej _ ?_
          by_cases hp : t.state = TaskPassed
          · exact Or.inl hp
          · apply Or.inr
            by_contra hn
            simp_all only [beq_iff_eq, bne_iff_ne, Bool.and_eq_true, Bool.or_eq_true, not_true_eq_false]
        | refine hmv _ _ _ ?_ hm
          by_contra hn
          have hBad : (t.state != TaskRunning) = true := by simpa only [bne_iff_ne] using hn
          simp_all only [hBad, Bool.true_or, not_true_eq_false]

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
    (hmove : RunningMoveKeeps)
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
    · split
      · exact hq.trans (ProgressEntry.grows_waitVerifying _ _)
      · rw [← returnInput_moved]
        exact hq.trans (ProgressEntry.grows_returnInput _ _ _ _ _)
    · split
      · exact hq.trans (ProgressEntry.grows_rejoinAttester _ _ _)
      · exact hq

private theorem lackingReturn_tasks (st : Stepping) (id : String) (why : FailedInput)
    (hFound : id ∈ st.s.tasks.map (·.id)) :
    let i := (taskIndex st.s.tasks id).1
    let out := returnInput st id (lastImplementation (st.s.tasks.getD i default)) why default
    out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ j, j ≠ i → out.s.tasks.getD j default = st.s.tasks.getD j default := by
  let i := (taskIndex st.s.tasks id).1
  let place := lastImplementation (st.s.tasks.getD i default)
  let b := leftFrom st (st.s.tasks.getD i default) place
  let next := returnedTask b id place
  have ht : b.s.tasks = st.s.tasks := C5Reach.leftFrom_tasks _ _ _
  have hPlace : next.«at» = lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks id).1 default) := by
    change place = _
    rw [ht]
  have hFound' : id ∈ b.s.tasks.map (·.id) := ht.symm ▸ hFound
  obtain ⟨_, _, _, t, hTasks, hid, _, _⟩ :=
    ProofsReturn.returnStep_shape hFound' next default why (place := place) rfl hPlace rfl
  have he : (returnInput st id place why default).s.tasks = st.s.tasks.set i t := by
    rw [returnInput_unfold]
    exact hTasks.trans (by rw [ht])
  dsimp only
  change (returnInput st id place why default).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ _
  rw [he]
  refine ⟨C5Frames.map_id_set ((ProofsReturn.taskIndex_found hFound).2.2.trans hid.symm), ?_⟩
  intro j hj
  exact getD_set_ne_proof hj

private theorem returnsLacking_notAwaiting {s : State} {t : Task} (h : returnsLacking s t = true) :
    t.state ≠ TaskAwaitingChildren := by
  intro he
  simp [returnsLacking, he, TaskAwaitingChildren, TaskPassed, TaskRunning] at h

private theorem rejoinsUnread_notAwaiting {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    t.state ≠ TaskAwaitingChildren := by
  intro he
  simp [rejoinsUnread, he, TaskAwaitingChildren, TaskPassed, TaskRunning] at h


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
    refine loop_keeps_tail _ (Unvisited st.s.tasks) ?_ ?_ _ st (unvisited_start st h.2.2) h h0 hids
    · intro t q
      show ProgressEntry.Grows q (lackingStep st.s t q)
      unfold lackingStep
      split
      · split
        · exact ProgressEntry.grows_waitVerifying _ _
        · rw [← returnInput_moved]
          exact ProgressEntry.grows_returnInput _ _ _ _ _
      · split
        · exact ProgressEntry.grows_rejoinAttester _ _ _
        · exact ProgressEntry.Grows.refl _
    · intro t l q hU hq hq0 hqids
      let j := (taskIndex q.s.tasks t.id).1
      have hFound := hU.found List.mem_cons_self
      have hCurrent := hU.2.2.2 t List.mem_cons_self
      change IdsPositive (lackingStep st.s t q).effects at hqids
      show Unvisited st.s.tasks l (lackingStep st.s t q) ∧ AgentInv (lackingStep st.s t q).s
      revert hqids
      unfold lackingStep
      split
      · rename_i hc
        split
        · intro _
          have hf := SettleFrame.waitVerifying_frame q j
          exact ⟨hU.after hf.1.2.2.1 hf.2, waitVerifying_keeps q j hq⟩
        · intro hqids
          have hs := ((Bool.and_eq_true _ _).mp hc).1
          have hN := doneOrSame_notAwaiting hCurrent (returnsLacking_notAwaiting hs)
          rw [← returnInput_moved] at hqids ⊢
          have hf := lackingReturn_tasks q t.id (lackingWhy st.s t (lackingTask q t)) hFound
          exact ⟨hU.after hf.1 (fun _ he => Or.inl (hf.2 _ he)),
            returnInput_keeps _ _ _ _ _ (ProofsReturn.taskIndex_found hFound).2.1 hN hq hq0 hqids⟩
      · split
        · rename_i hR
          intro _
          have hf := (SettleFrame.rejoin_frame q j false).1
          exact ⟨hU.after hf.1.2.2.1 hf.2, rejoin_keeps q j false hq
            (doneOrSame_notAwaiting hCurrent (rejoinsUnread_notAwaiting hR))⟩
        · intro _
          exact ⟨hU.after rfl (fun j _ => SettleFrame.DoneOrSame.refl _), hq⟩

/-- A whole `Settle` keeps the invariant, where every move on keeps it: the attestations' settle, the run end, the
release of held retros, the join of the carried joins and the return pass, in that order. Each pass only adds
effects, so the ids the settle mints above 0 hand each pass its id contract. -/
theorem settle_keeps_of
    (hmove : RunningMoveKeeps)
    (s : State) (at_ : Core.Time) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (settle s at_).2) :
    AgentInv (settle s at_).1 := by
  let A0 := releaseVerifying { s, effects := [], «at» := at_ }
  have k0 : AgentInv A0.s := releaseVerifying_keeps _ h
  have c0 : 0 ≤ A0.s.lastEffect.toInt := by
    dsimp only [A0]
    rw [releaseVerifying_eq]
    split <;> exact h0
  let A1 := settleAttestations A0
  let A2 := endOverRuns A1 none
  let A3 := releaseHeldRetro A2
  let A4 := joinCarried A3
  have h5 : IdsPositive (returnLacking A4).effects := hids
  have h4 := StartAgentMove.idsPositive_of_grows (grows_returnLacking A4) h5
  have h3 := StartAgentMove.idsPositive_of_grows (grows_joinCarried A3) h4
  have h2 := StartAgentMove.idsPositive_of_grows (grows_releaseHeldRetro A2) h3
  have h1 := StartAgentMove.idsPositive_of_grows (grows_endOverRuns A1 none) h2
  have c1 : 0 ≤ A1.s.lastEffect.toInt := StartAgentMove.counter (grows_settleAttestations A0) c0 h1
  have c2 : 0 ≤ A2.s.lastEffect.toInt := StartAgentMove.counter (grows_endOverRuns A1 none) c1 h2
  have c3 : 0 ≤ A3.s.lastEffect.toInt := StartAgentMove.counter (grows_releaseHeldRetro A2) c2 h3
  have c4 : 0 ≤ A4.s.lastEffect.toInt := StartAgentMove.counter (grows_joinCarried A3) c3 h4
  have k1 : AgentInv A1.s := settleAttestations_keeps_of hmove A0 k0 c0 h1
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
  settleAttestations_keeps_of moveOn_keeps st h h0 hids

/-- A `Settle` keeps the per-agent invariant. -/
theorem settle_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive (settle s at_).2) : AgentInv (settle s at_).1 :=
  settle_keeps_of moveOn_keeps s at_ h h0 hids

/-- A `SettleStart`, the run end before a start, keeps the per-agent invariant. -/
theorem settleStart_keeps (s : State) (at_ : Core.Time) (p : StartPlace) (h : AgentInv s) :
    AgentInv (settleStart s at_ p).1 := by
  show AgentInv (endOverRuns { s, effects := [], «at» := at_ } (some p)).s
  exact endOverRuns_keeps _ _ h

/-- info: 'Workflow.settleAttestations_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps
/-- info: 'Workflow.settle_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps
/-- info: 'Workflow.settleStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_keeps

end Workflow
