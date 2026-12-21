import Cores.Workflow.StartAgentMove
import Cores.Workflow.AcceptedMark
import Cores.Workflow.SignOffRest
import Cores.Workflow.ProgressAttestPass

/-!
# The per-agent invariant through a settle

`AgentInv` (the loader's contract, the occupants of live starts apart, tasks of distinct ids) holds after every pass
of a `Settle` and of a `SettleStart`, where it held before:

- `endOverRuns` ends runs: it withdraws owed starts and writes the open runs, and moves no task.
- `joinCarried` marks a join queued: the task keeps every field a live start is read from.
- `releaseVerifying` clears a passed task's verifying wait or puts it back at its attestation wait.
- `settleAttestations` makes passed tasks done (no done task runs), asks an attester to rejoin (it waits for its join
  and owes nothing), or moves a task on (`moveOn`).
- `returnLacking` returns a task to its last implementation step (`returnInput_keeps`, a move's entry) or rejoins an
  attester (it waits for its join and owes nothing).

The passes that do not enter a task keep the queue and generation. Each entry takes the copy's effect-id contract
(`StartAgentMove.move_entry_inv`): each pass only adds effects, so positive effect ids keep the counter nonnegative.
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
    (h0 : 0 ≤ B.s.lastEffect.toInt) (fresh : Bool := false)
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
  have hids' := hF.1.2.2.1.trans hX
  obtain ⟨hsnap, hap⟩ := move_entry_keeps hidB (congrArg Prod.fst hti0) hlt mb c reason ended
    h.2.2 (h.but T'.id).1 (h.but T'.id).2.1 h0 (fun e he => hids e (List.mem_of_mem_drop he)) fresh
  exact ⟨⟨hsnap, hap, by unfold C5Frames.DistinctTasks; rw [hids']; exact h.2.2⟩, hids'⟩

/-- A native child wait adds no occupant. With distinct task ids, it also keeps the waits of the other tasks valid. -/
theorem awaitChildren_calm (x : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (reason : String) (hid : (x.s.tasks.getD ti default).id = t.id)
    (hd : (x.s.tasks.map (·.id)).Nodup) (kids : List OpenChild := x.s.openChildren) :
    Calm x.s (awaitChildren x ti t mb c reason n kids).s := by
  have hq : ∀ y : Stepping, y.s.tasks = x.s.tasks.set ti { t with state := TaskAwaitingChildren } →
      y.s.runningAgentsKnown = x.s.runningAgentsKnown → y.s.ownArchitect = x.s.ownArchitect →
      y.s.runningAgents = x.s.runningAgents → y.s.owed = x.s.owed → y.s.agentWaiters = x.s.agentWaiters →
      y.s.generation = x.s.generation → Calm x.s y.s := by
    intro y ht hk ha hr ho hq hg
    refine calm_set ht hid hk ha hr (fun o h => by rw [ho] at h; exact h) hq hg hd ?_
    intro _ hl _
    exact absurd hl.1 awaitingChildren_ne_running
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact hq _ rfl rfl rfl rfl rfl rfl rfl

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
          ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩⟩) hx.1,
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


/-- Releasing verifying waits starts nothing. A running task with a changed wait still waits for attestation, and
every valid agent wait reads a task whose wait did not change. -/
theorem releaseVerifying_calm (x : Stepping) : Calm x.s (releaseVerifying x).s := by
  rw [releaseVerifying_eq]
  split
  · exact Calm.refl _
  let Y : State := { x.s with tasks := x.s.tasks.map releasedTask }
  have hids : Y.tasks.map (·.id) = x.s.tasks.map (·.id) := by
    show ((x.s.tasks.map releasedTask).map (·.id)) = x.s.tasks.map (·.id)
    rw [List.map_map]
    congr 1
    funext t
    obtain ⟨w, hw⟩ := releasedTask_eq t
    show (releasedTask t).id = t.id
    rw [hw]
  refine ⟨rfl, rfl, rfl, hids, ?_⟩
  · intro u hu hl _
    obtain ⟨u0, hu0, rfl⟩ := List.mem_map.mp hu
    by_cases hv : (u0.wait != WaitVerifying) = true
    · have he : releasedTask u0 = u0 := by unfold releasedTask; rw [if_pos hv]
      rw [he] at hl ⊢
      refine ⟨u0, hu0, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl (fun _ h => h) ?_ hl⟩
      rintro ⟨w, hw, htask, hplace, hvalid⟩
      have hi := (C5Frames.taskIndex_found (invalidAgentWait_found hvalid)).1
      let j := (taskIndex x.s.tasks w.task).1
      let T := x.s.tasks.getD j default
      have hwait : T.wait ≠ WaitVerifying := by
        cases hms : memberStanding T w.place with
        | false =>
          have eq : T.wait = WaitAgent := invalidAgentWait_waits hvalid hms
          rw [eq]
          decide
        | true =>
          rw [(memberStanding_parts hms).2.1]
          decide
      have hget : Y.tasks.getD j default = T := by
        have hi' : j < Y.tasks.length := by simpa [Y] using hi
        rw [StartAgentMove.getD_eq_getElem hi', StartAgentMove.getD_eq_getElem hi]
        change (x.s.tasks.map releasedTask)[j] = x.s.tasks[j]
        rw [List.getElem_map]
        unfold releasedTask
        rw [if_pos (by simpa [T, StartAgentMove.getD_eq_getElem hi] using hwait)]
      refine ⟨w, hw, htask, hplace, ?_⟩
      rw [StartAgentMove.invalidAgentWait_alike (a := x.s) (b := Y) rfl rfl hids w (j := j) rfl
        (by rw [hget]) (by rw [hget]) (by rw [hget]) (by rw [hget]) (by rw [hget])]
      exact hvalid
    · have he : releasedTask u0 =
          { u0 with wait := if (u0.state == TaskPassed) = true then "" else WaitAttestation } := by
        unfold releasedTask
        rw [if_neg hv]
      rw [he] at hl ⊢
      have hwa : (if (u0.state == TaskPassed) = true then "" else WaitAttestation) = WaitAttestation := by
        rw [if_neg (by rw [(hl.1 : u0.state = TaskRunning)]; decide)]
      refine ⟨u0, hu0, rfl, rfl, rfl, rfl, ⟨hl.1, ?_⟩⟩
      rcases hl.2 with ⟨hw, -⟩ | ⟨o, ho, h4, h5, h6⟩
      · have hw' : (if (u0.state == TaskPassed) = true then "" else WaitAttestation) = "" := hw
        rw [hwa] at hw'
        exact absurd hw' (by show WaitAttestation ≠ ""; decide)
      · exact Or.inr ⟨o, ho, h4, h5, h6⟩

/-- An attester asked to rejoin waits for its join, and every start owed to it is withdrawn: no live start. -/
theorem rejoin_calm (x : Stepping) (ti : Nat) (hd : (x.s.tasks.map (·.id)).Nodup) :
    Calm x.s (rejoinAttester x ti).s := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Calm.refl _
  split
  · exact waitVerifying_calm x ti
  · rw [clearRejoinedRound_eq, mootOwed_eq]
    refine calm_set rfl rfl rfl rfl rfl (fun o h => (List.mem_filter.1 h).1) rfl rfl hd ?_
    rintro - ⟨-, ⟨hw, -⟩ | ⟨o, ho, hot, -⟩⟩ -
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
      | exact hx.trans ((ProgressEntry.grows_moveOn _ _ _ _ _).trans (ProgressReport.grows_acceptedMove _ _ _ _))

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

private theorem grows_settleSignOffs (st : Stepping) : ProgressEntry.Grows st (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact ProgressEntry.Grows.refl _
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine StartAgentMove.loop_grows _ ?_ _ _
    intro ti x
    try dsimp only
    split
    · exact ProgressEntry.Grows.refl _
    · exact (ProgressEntry.grows_moveOn _ _ _ _ _).trans (ProgressReport.grows_acceptedMove _ _ _ _)

private theorem settleSignOffs_keeps_bounded
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleSignOffs st).effects) : AgentInv (settleSignOffs st).s := by
  revert hids
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact fun _ => h
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    intro hids
    refine StartAgentMove.loop_keeps _ ?_ ?_ _ st h h0 hids
    · intro ti x
      try dsimp only
      split
      · exact ProgressEntry.Grows.refl _
      · exact (ProgressEntry.grows_moveOn _ _ _ _ _).trans (ProgressReport.grows_acceptedMove _ _ _ _)
    · intro ti x hx hx0 hix
      revert hix
      try dsimp only
      split
      · exact fun _ => hx
      · rename_i hn
        intro hm
        have hs : signedOff x.s (x.s.tasks.getD ti default) = true := by
          cases hb : signedOff x.s (x.s.tasks.getD ti default) <;> simp_all
        rw [acceptedMove_s]
        exact hmove x ti _ _ _ (index_lt_of_signedOff hs) hx hx0
          (StartAgentMove.idsPositive_of_grows (ProgressReport.grows_acceptedMove _ _ _ _) hm)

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
        | exact (ProgressEntry.grows_moveOn _ _ _ _ _).trans (ProgressReport.grows_acceptedMove _ _ _ _)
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
        | (rw [acceptedMove_s]; exact hmv _ _ _
            (StartAgentMove.idsPositive_of_grows (ProgressReport.grows_acceptedMove _ _ _ _) hm))

private theorem grows_attestRound (st : Stepping) : ProgressEntry.Grows st (attestRound st) :=
  (grows_settleSignOffs st).trans (grows_settlePass (settleSignOffs st))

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

/-- The settle of the attestations, its round (the sign-off pass, then the attestation pass) repeated, keeps the
invariant and passes each move the allocator's bounds. -/
theorem settleAttestations_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleAttestations st).effects) : AgentInv (settleAttestations st).s := by
  have round (x : Stepping) (hx : AgentInv x.s) (hx0 : 0 ≤ x.s.lastEffect.toInt)
      (hi : IdsPositive (attestRound x).effects) : AgentInv (attestRound x).s := by
    let y := settleSignOffs x
    have hy := StartAgentMove.idsPositive_of_grows (grows_settlePass y) hi
    exact settlePass_keeps_of hmove y (settleSignOffs_keeps_bounded hmove x hx hx0 hy)
      (StartAgentMove.counter (grows_settleSignOffs x) hx0 hy) hi
  have walk (n : Nat) (x : Stepping) (hx : AgentInv x.s) (hx0 : 0 ≤ x.s.lastEffect.toInt)
      (hi : IdsPositive (settleRounds n x).effects) : AgentInv (settleRounds n x).s := by
    induction n generalizing x with
    | zero => exact hx
    | succ n ih =>
      revert hi
      unfold settleRounds
      dsimp only
      split
      · intro hi
        exact round x hx hx0 hi
      · intro hi
        have hp := StartAgentMove.idsPositive_of_grows (grows_settleRounds n (attestRound x)) hi
        exact ih _ (round x hx hx0 hp) (StartAgentMove.counter (grows_attestRound x) hx0 hp) hi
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
    · rename_i hc
      split
      · exact hq.trans (ProgressEntry.grows_waitVerifying _ _)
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
      · split
        · exact ProgressEntry.grows_waitVerifying _ _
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
        revert hqids
        split
        · intro _
          exact calm_keeps (waitVerifying_calm q _) hq
        · intro hqids
          rw [← returnInput_moved] at hqids ⊢
          exact returnInput_keeps _ _ _ _ _ (index_lt_of_implementation hi) hq hq0 hqids
      · split
        · intro _
          exact calm_keeps (rejoin_calm q _ hq.2.2) hq
        · intro _
          exact hq

/-- A whole `Settle` keeps the invariant, where every move on keeps it: release of verifying waits, the
attestation settle (whose rounds include sign-offs), the run end, the join of the carried joins and the return
pass. Each pass only adds effects, so positive ids at the end supply each pass its allocator bounds. -/
theorem settle_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → 0 ≤ x.s.lastEffect.toInt → IdsPositive (moveOn x ti c n w).effects →
        AgentInv (moveOn x ti c n w).s)
    (s : State) (at_ : Core.Time) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (settle s at_).2) :
    AgentInv (settle s at_).1 := by
  let A0 : Stepping := releaseVerifying { s, effects := [], «at» := at_ }
  let A1 := settleAttestations A0
  let A2 := endOverRuns A1 none
  let A3 := joinCarried A2
  have h4 : IdsPositive (returnLacking A3).effects := hids
  have h3 := StartAgentMove.idsPositive_of_grows (grows_returnLacking A3) h4
  have h2 := StartAgentMove.idsPositive_of_grows (grows_joinCarried A2) h3
  have h1 := StartAgentMove.idsPositive_of_grows (grows_endOverRuns A1 none) h2
  have c0 : 0 ≤ A0.s.lastEffect.toInt := by
    dsimp only [A0]
    rw [releaseVerifying_eq]
    split <;> exact h0
  have c1 : 0 ≤ A1.s.lastEffect.toInt := StartAgentMove.counter (grows_settleAttestations A0) c0 h1
  have c2 : 0 ≤ A2.s.lastEffect.toInt := StartAgentMove.counter (grows_endOverRuns A1 none) c1 h2
  have c3 : 0 ≤ A3.s.lastEffect.toInt := StartAgentMove.counter (grows_joinCarried A2) c2 h3
  have k1 : AgentInv A1.s := settleAttestations_keeps_of hmove A0 (calm_keeps (releaseVerifying_calm _) h) c0 h1
  have k2 : AgentInv A2.s := endOverRuns_keeps A1 none k1
  have k3 : AgentInv A3.s := joinCarried_keeps A2 k2
  exact returnLacking_keeps A3 k3 c3 h4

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
    (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (signOff s at_ task).2) :
    AgentInv (signOff s at_ task).1 := by
  revert hids
  unfold signOff
  dsimp only
  split
  · intro _
    exact StartAgentMove.keeps_refuse _ _ _ _ h
  · intro hids
    refine settleAttestations_keeps _ ?_ h0 hids
    exact calm_keeps (calm_of_tasks rfl rfl rfl rfl (fun _ ho => ho) (waits_of_eq rfl rfl rfl rfl)) h

/-- info: 'Workflow.settleAttestations_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps
/-- info: 'Workflow.settle_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps
/-- info: 'Workflow.settleStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_keeps
/-- info: 'Workflow.signOff_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_keeps

end Workflow
