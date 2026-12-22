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
- `settleAttestations` runs the sign-off pass first in each round, then finishes passed tasks, rejoins attesters or
  moves tasks on from their attestation wait.
- `returnLacking` returns a task to its last implementation step (`returnInput_keeps`, a move's entry) or rejoins an
  attester (it waits for its join and owes nothing).

Where a pass keeps the agent queue and the fields `invalidAgentWait` reads, it keeps those held starts.
Each pass keeps the effect ids it finds, so the output's positive ids bound the counter before each entry.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep StartAgentMove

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

theorem endOverRuns_withdrawn_scoped (st : Stepping) (starting : Option StartPlace) (scope : OpenRun → Bool) :
    Withdrawn st (endOverRuns st starting scope) := by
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

theorem endOverRuns_withdrawn (st : Stepping) (starting : Option StartPlace) :
    Withdrawn st (endOverRuns st starting) :=
  endOverRuns_withdrawn_scoped st starting _

theorem endOverRuns_keeps (st : Stepping) (starting : Option StartPlace) (h : AgentInv st.s) :
    AgentInv (endOverRuns st starting).s :=
  calm_keeps (endOverRuns_withdrawn st starting).calm h

theorem grows_endOverRuns (st : Stepping) (starting : Option StartPlace) :
    ProgressEntry.Grows st (endOverRuns st starting) :=
  (endOverRuns_withdrawn st starting).2.2.2.2.2.2.2

/-! ## A move's entry from a state the invariant holds of -/

/-- An entry of the task at index `i`, put as `T'` with its id, from a stepping the invariant holds of, keeps the
invariant and every task's id, under the copy's id contract, whether the start is fresh or not. -/
theorem enter_keeps {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (h : AgentInv B.s)
    (h0 : 0 ≤ B.s.lastEffect.toInt) {fresh : Bool}
    (hids : IdsPositive (enter { B with s.tasks := B.s.tasks.set i T' } T' mb c reason ended fresh).effects) :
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
    (by rw [htiX]) (by rw [hX]; exact h.2.2) fresh
  exact ⟨StartAgentMove.move_entry_inv B i T' hlt hidB (h.but _) mb c reason ended h0 hids, hF.1.2.2.1.trans hX⟩

/-- `enter_keeps` at a stepping named by an equation. -/
theorem enter_keeps' {X B : Stepping} {i : Nat} {T' : Task} (hX : X = { B with s.tasks := B.s.tasks.set i T' })
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h : AgentInv B.s) {M : List String} (hM : B.s.tasks.map (·.id) = M)
    (h0 : 0 ≤ B.s.lastEffect.toInt) {fresh : Bool} (hids : IdsPositive (enter X T' mb c reason ended fresh).effects) :
    AgentInv (enter X T' mb c reason ended fresh).s ∧ (enter X T' mb c reason ended fresh).s.tasks.map (·.id) = M := by
  subst hX
  obtain ⟨h1, h2⟩ := enter_keeps hidB hlt mb c reason ended h h0 hids
  exact ⟨h1, h2.trans hM⟩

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
    refine StartAgentMove.calm_set ht (hid.trans hT.symm) hk ha hr (fun o h => by rw [ho] at h; exact h) hw hg hd ?_
    intro _ hl _
    exact absurd (hs ▸ hl.1) heldForChildren_ne_running
  split <;> (unfold tellEnded; split) <;> exact hq _ _ rfl rfl rfl rfl rfl rfl rfl rfl rfl

/-- A start held for the children (`awaitChildren`) is no live start: the task awaits its children, so it runs not. -/
theorem awaitChildren_calm (x : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (reason : String) (hid : (x.s.tasks.getD ti default).id = t.id) (hd : C5Frames.DistinctTasks x.s) :
    Calm x.s (awaitChildren x ti t mb c reason n).s := by
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine StartAgentMove.calm_set rfl hid rfl rfl rfl (fun _ ho => ho) rfl rfl hd ?_
    intro _ hl _
    exact absurd hl.1 awaitingChildren_ne_running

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
          (T' := { x.s.tasks.getD ti default with state := TaskRunning, wait := "", retroHeldMovedBack := false })
          rfl hlt false
          (lastReport x.s { x.s.tasks.getD ti default with
            state := TaskRunning, wait := "", retroHeldMovedBack := false }) "" default hB hx0 hxids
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
          ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, rfl⟩⟩) hx.1,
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
      rcases hl.2.2.2 with ⟨hw, -⟩ | ⟨o, ho, h4, h5, h6⟩
      · have hw' : (if (u0.state == TaskPassed) = true then "" else WaitAttestation) = "" := hw
        rw [hwa] at hw'
        exact absurd hw' (by show WaitAttestation ≠ ""; decide)
      · exact Or.inr ⟨o, ho, h4, h5, h6⟩

private theorem no_live_rejoined {s : State} {t : Task} (hw : t.wait = WaitJoin)
    (hn : ∀ o ∈ s.owed, o.task ≠ t.id) : ¬ LiveTask s t := by
  rintro ⟨-, -, -, ⟨hwait, -⟩ | ⟨o, ho, hid, -⟩⟩
  · exact waitJoin_ne (hw.symm.trans hwait)
  · exact hn o ho hid

/-- Rejoining can drop occupants of the rejoined task; the rest of the change starts nothing. -/
theorem rejoin_calm (x : Stepping) (ti : Nat) (hd : (x.s.tasks.map (·.id)).Nodup) {c : Bool} :
    let a := x.s.tasks.getD ti default
    let r := rejoinAttester x ti c
    Calm x.s { r.s with runningAgents := x.s.runningAgents } ∧
    r.s.runningAgents =
      if (implements a || !(stepAt a (firstAttesting a)).2) || aTaskVerifies x.s.tasks then x.s.runningAgents
      else (forgetRunningAgent x a.id).s.runningAgents := by
  dsimp only
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  by_cases hc : (implements (x.s.tasks.getD ti default) ||
      !(stepAt (x.s.tasks.getD ti default) (firstAttesting (x.s.tasks.getD ti default))).2) = true
  · simp only [hc, Bool.true_or, ↓reduceIte]
    exact ⟨Calm.refl _, rfl⟩
  have hcf := Bool.eq_false_iff.2 hc
  by_cases hv : aTaskVerifies x.s.tasks = true
  · simp only [hcf, hv, Bool.false_or, Bool.false_eq_true, ↓reduceIte]
    have hAgents : (waitVerifying x ti).s.runningAgents = x.s.runningAgents := by
      rcases waitVerifying_cases x ti with he | ⟨_, he⟩ <;> rw [he]
    exact ⟨by rw [← hAgents]; exact waitVerifying_calm x ti, hAgents⟩
  · simp only [hcf, Bool.eq_false_iff.2 hv, Bool.false_or, Bool.false_eq_true, ↓reduceIte,
      clearRejoinedRound_eq, mootOwed_eq]
    refine ⟨?_, rfl⟩
    refine StartAgentMove.calm_set rfl rfl rfl rfl rfl (fun o h => (List.mem_filter.1 h).1) rfl rfl hd ?_
    intro _ hLive _
    refine (no_live_rejoined rfl ?_ hLive).elim
    intro o ho ht
    have hf := (List.mem_filter.1 ho).2
    simp [ht] at hf

private theorem rejoin_keeps (x : Stepping) (ti : Nat) (c : Bool) (h : AgentInv x.s) :
    AgentInv (rejoinAttester x ti c).s := by
  let a := x.s.tasks.getD ti default
  by_cases hc : (implements a || !(stepAt a (firstAttesting a)).2) = true
  · unfold rejoinAttester
    simp only [Id.run, pure, bind, hc, ↓reduceIte]
    exact h
  by_cases hv : aTaskVerifies x.s.tasks = true
  · unfold rejoinAttester
    simp only [Id.run, pure, bind, Bool.eq_false_iff.2 hc, hv, Bool.false_eq_true, ↓reduceIte]
    exact calm_keeps (waitVerifying_calm x ti) h
  have hti : ti < x.s.tasks.length := by
    by_contra hlt
    have ha : a = default := by
      simp only [a, List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hlt), Option.getD_none]
    rw [ha] at hc
    exact hc (by decide)
  let S := (rejoinAttester x ti c).s
  let next := { a with «at» := firstAttesting a, state := TaskRunning, wait := WaitJoin,
    pass := a.pass + 1, joinAttempt := a.joinAttempt + 1 }
  have hf : S.tasks = x.s.tasks.set ti next ∧ S.runningAgentsKnown = x.s.runningAgentsKnown ∧
      S.ownArchitect = x.s.ownArchitect ∧ S.generation = x.s.generation ∧ S.agentWaiters = x.s.agentWaiters ∧
      S.owed = x.s.owed.filter (fun o => !(o.task == a.id)) := by
    dsimp only [S]
    unfold rejoinAttester
    simp only [Id.run, pure, bind, Bool.eq_false_iff.2 hc, Bool.eq_false_iff.2 hv, Bool.false_eq_true, ↓reduceIte,
      clearRejoinedRound_eq, mootOwed_eq]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  obtain ⟨ht, hk, ha, hg, hq, ho⟩ := hf
  have F : EntryFrame x.s S ti a.id next :=
    ⟨h.2.2, hti, rfl, rfl, ht, hk, ha, StartAgentMove.owedAt_filter (fun o he => beq_iff_eq.1 he) ho,
      SameWaitsBut.of_eq hq _, SameValidBut.set hg ha ht rfl⟩
  have hr : S.runningAgents = forgotten x.s.runningAgents a.id := by
    have hr := (rejoin_calm x ti h.2.2 (c := c)).2
    simpa only [S, a, Bool.eq_false_iff.2 hc, Bool.eq_false_iff.2 hv, Bool.false_or, Bool.false_eq_true,
      ↓reduceIte, forget_runningAgents x a.id h.1.1] using hr
  have hn : ¬ (LiveTask S next ∧ Reserves S next) := by
    intro hl
    refine no_live_rejoined rfl ?_ hl.1
    intro o hm hid
    rw [ho, List.mem_filter] at hm
    simp [show o.task = a.id from hid] at hm
  obtain ⟨h1, h2⟩ := entered_quiet F (StartAgentMove.entryAgents_forgot hr)
    (snapshotBut_of h.1 _) (apartBut_of' h.2.1 _) hn
  refine ⟨h1, h2, ?_⟩
  unfold C5Frames.DistinctTasks
  rw [ht, SettleFrame.map_id_set (show (x.s.tasks.getD ti default).id = next.id from rfl)]
  exact h.2.2

private theorem grows_acceptedMove (p : Phase) (t : Task) (n : Nat) (x : Stepping) :
    ProgressEntry.Grows x (acceptedMove p t n x) :=
  ⟨[], (acceptedMove_map (·.id) (fun _ => rfl) p t n x).trans (List.append_nil _).symm,
    Or.inl (congrArg (·.lastEffect) (acceptedMove_s p t n x))⟩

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
      | exact (hx.trans (ProgressEntry.grows_moveOn _ _ _ _ _)).trans (grows_acceptedMove _ _ _ _)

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
      (fun _ ht => ht) rfl hF
      (StartAgentMove.counter hgF h0 (StartAgentMove.idsPositive_of_grows
        (StartAgentMove.loop_grows _ ?hg _ _) hids)) hids).2
    case hg =>
      intro t x
      try dsimp only
      repeat' split
      all_goals first
        | exact ProgressEntry.Grows.refl _
        | exact ProgressEntry.grows_rejoinAttester _ _ _
        | exact (ProgressEntry.grows_moveOn _ _ _ _ _).trans (grows_acceptedMove _ _ _ _)
    case hk =>
      intro t x ht hxi hx hx0 hxids
      have hmem : t.id ∈ x.s.tasks.map (·.id) := by rw [hxi]; exact List.mem_map_of_mem ht
      obtain ⟨hf, hxl, -⟩ := ProofsReturn.taskIndex_found hmem
      have hrej : ∀ c, AgentInv (rejoinAttester x (taskIndex x.s.tasks t.id).1 c).s ∧
          (rejoinAttester x (taskIndex x.s.tasks t.id).1 c).s.tasks.map (·.id) =
            (finishAttested st).s.tasks.map (·.id) :=
        fun c => ⟨rejoin_keeps x _ c hx,
          (SettleFrame.rejoin_frame x (taskIndex x.s.tasks t.id).1 c).1.1.2.2.1.trans hxi⟩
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
        | exact ⟨(hrej _).2, (hrej _).1⟩
        | (rw [acceptedMove_s]; exact hmv _ _ _
            (StartAgentMove.idsPositive_of_grows (grows_acceptedMove _ _ _ _) hm))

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

private theorem grows_settleSignOffs (st : Stepping) : ProgressEntry.Grows st (settleSignOffs st) :=
  SignOffRest.settleSignOffs_of (ProgressEntry.Grows st)
    (fun x ti c n w p t k hx =>
      (hx.trans (ProgressEntry.grows_moveOn x ti c n w)).trans (grows_acceptedMove p t k _))
    st (ProgressEntry.Grows.refl st)

/-- The sign-off pass keeps the invariant, where each signed-off task's move keeps it under the
effect-counter premises of `step_keeps_inv`: a nonnegative counter and positive output IDs. -/
theorem settleSignOffs_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect)
    (hids : IdsPositive (settleSignOffs st).effects) : AgentInv (settleSignOffs st).s := by
  revert hids
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · intro _
    exact h
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    intro hids
    refine StartAgentMove.loop_keeps _ ?_ ?_ _ st h h0 hids
    · intro ti x
      try dsimp only
      split
      · exact ProgressEntry.Grows.refl _
      · exact (ProgressEntry.grows_moveOn _ _ _ _ _).trans (grows_acceptedMove _ _ _ _)
    · intro ti x hx hx0 hxids
      revert hxids
      try dsimp only
      split
      · intro _
        exact hx
      · rename_i hs
        intro hp
        have hSigned : signedOff x.s (x.s.tasks.getD ti default) = true := by simpa using hs
        rw [acceptedMove_s]
        exact hmove _ _ _ _ _ (index_lt_of_signedOff hSigned) hx hx0
          (StartAgentMove.idsPositive_of_grows (grows_acceptedMove _ _ _ _) hp)

private theorem grows_attestRound (st : Stepping) : ProgressEntry.Grows st (attestRound st) :=
  (grows_settleSignOffs st).trans (grows_settlePass _)

theorem grows_settleRounds (n : Nat) (st : Stepping) : ProgressEntry.Grows st (settleRounds n st) := by
  induction n generalizing st with
  | zero => exact ProgressEntry.Grows.refl _
  | succ n ih =>
    unfold settleRounds
    dsimp only
    split
    · exact grows_attestRound st
    · exact (grows_attestRound st).trans (ih (attestRound st))

/-- The settle of the attestations only adds effects. -/
theorem grows_settleAttestations (st : Stepping) : ProgressEntry.Grows st (settleAttestations st) :=
  grows_settleRounds _ st

/-- Each round keeps the invariant and passes the allocator's bounds from the sign-off pass to the attestation pass. -/
theorem settleAttestations_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleAttestations st).effects) : AgentInv (settleAttestations st).s := by
  have keepRound (x : Stepping) (hx : AgentInv x.s) (hx0 : 0 ≤ x.s.lastEffect.toInt)
      (hi : IdsPositive (attestRound x).effects) : AgentInv (attestRound x).s := by
    rw [SettleRepeat.attestRound_eq] at hi ⊢
    have hp := StartAgentMove.idsPositive_of_grows (grows_settlePass (settleSignOffs x)) hi
    exact settlePass_keeps_of hmove _ (settleSignOffs_keeps_of hmove x hx hx0 hp)
      (StartAgentMove.counter (grows_settleSignOffs x) hx0 hp) hi
  have walk (n : Nat) (x : Stepping) (hx : AgentInv x.s) (hx0 : 0 ≤ x.s.lastEffect.toInt)
      (hi : IdsPositive (settleRounds n x).effects) : AgentInv (settleRounds n x).s := by
    induction n generalizing x with
    | zero => exact hx
    | succ n ih =>
      unfold settleRounds at hi ⊢
      dsimp only at hi ⊢
      split
      · rename_i hq
        rw [if_pos hq] at hi
        exact keepRound x hx hx0 hi
      · rename_i hq
        rw [if_neg hq] at hi
        have hp := StartAgentMove.idsPositive_of_grows (grows_settleRounds n (attestRound x)) hi
        exact ih _ (keepRound x hx hx0 hp) (StartAgentMove.counter (grows_attestRound x) hx0 hp) hi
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

private theorem grows_readForward (st : Stepping) (t : Task) (head : String) :
    ProgressEntry.Grows st (readForward st t head) :=
  readForward_of (P := ProgressEntry.Grows st) (ProgressEntry.Grows.refl _)
    (fun f _ => ProgressEntry.grows_emit st f) t head

private theorem grows_lackingStep (s : State) (t : Task) (st : Stepping) :
    ProgressEntry.Grows st (lackingStep s t st) := by
  unfold lackingStep
  split
  · split
    · exact ProgressEntry.grows_waitVerifying _ _
    · rw [← returnInput_moved]
      exact ProgressEntry.grows_returnInput _ _ _ _ _
  · split
    · exact ProgressEntry.grows_rejoinAttester _ _ _
    · split
      · exact grows_readForward _ _ _
      · exact ProgressEntry.Grows.refl _

/-- The return pass only adds effects. -/
theorem grows_returnLacking (st : Stepping) : ProgressEntry.Grows st (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact ProgressEntry.Grows.refl _
  · refine forIn_invariant _ _ _ (fun x : Stepping => ProgressEntry.Grows st x) (ProgressEntry.Grows.refl _) ?_
    intro t q hq
    exact hq.trans (grows_lackingStep st.s t q)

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
    · exact grows_lackingStep st.s
    · intro t q hq hq0 hqids
      change IdsPositive (lackingStep st.s t q).effects at hqids
      show AgentInv (lackingStep st.s t q).s
      revert hqids
      unfold lackingStep
      split
      · rename_i hc
        split
        · intro _
          exact calm_keeps (waitVerifying_calm q _) hq
        · intro hqids
          have hi : lastImplementation (lackingTask q t) ≠ 0 := by
            simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
            exact hc.2
          rw [← returnInput_moved] at hqids ⊢
          exact returnInput_keeps _ _ _ _ _ (index_lt_of_implementation hi) hq hq0 hqids
      · split
        · intro _
          exact rejoin_keeps q _ false hq
        · split
          · intro _
            exact readForward_of (P := fun x => AgentInv x.s) hq
              (fun f _ => StartAgentMove.keeps_emit f hq) _ _
          · intro _
            exact hq

/-- A whole `Settle` runs the sign-off and attestation rounds before ending runs, releasing retros, queuing carried
joins and returning inputs. The effects each pass adds supply the id bounds for the next pass. -/
theorem settle_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (s : State) (at_ : Core.Time) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (settle s at_).2) :
    AgentInv (settle s at_).1 := by
  let A0 := releaseVerifying { s, effects := [], «at» := at_ }
  have k0 : AgentInv A0.s := calm_keeps (releaseVerifying_calm _) h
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
acceptance's row is written, which no reserve reads, and the settle of the attestations runs, each of whose rounds runs
the sign-off pass (`settleAttestations_keeps_of`, `moveOn_keeps`). -/
theorem signOff_keeps (s : State) (at_ : Core.Time) (task : String) (h : AgentInv s)
    (h0 : 0 ≤ s.lastEffect) (hids : IdsPositive (signOff s at_ task).2) :
    AgentInv (signOff s at_ task).1 := by
  revert hids
  unfold signOff
  dsimp only
  split
  · intro _
    exact StartAgentMove.keeps_refuse _ _ _ _ h
  · intro hids
    exact settleAttestations_keeps _ ((show Fixed s _ from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h) h0 hids

/-- info: 'Workflow.settleAttestations_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps
/-- info: 'Workflow.settle_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps
/-- info: 'Workflow.settleStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_keeps
/-- info: 'Workflow.signOff_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_keeps

end Workflow
