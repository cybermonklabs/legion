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

/-- A change that makes tasks done and keeps every other task, adds no occupant and owes nothing new, is calm: no
done task runs. -/
theorem calm_done {X Y : State} (hd : DoneEvery X.tasks Y.tasks) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed) : Calm X Y := by
  refine ⟨hk, ha, hr, hd.2.1, ?_⟩
  intro u hu hl _
  obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.1 hu
  have hjX : j < X.tasks.length := hd.1 ▸ hj
  have hg : Y.tasks.getD j default = Y.tasks[j] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  rcases hd.2.2 j with h | ⟨-, h⟩
  · rw [hg] at h
    rw [h] at hl ⊢
    exact ⟨_, getD_mem hjX, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl ho hl⟩
  · rw [hg] at h
    rw [h] at hl
    exact absurd hl.1 done_ne_running

/-! ## The run end -/

/-- `b` is `a` but for owed starts it withdrew and fields the invariant does not read. -/
def Withdrawn (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.runningAgentsKnown = a.s.runningAgentsKnown ∧ b.s.ownArchitect = a.s.ownArchitect ∧
    b.s.runningAgents = a.s.runningAgents ∧ ∀ o ∈ b.s.owed, o ∈ a.s.owed

theorem Withdrawn.refl (a : Stepping) : Withdrawn a a := ⟨rfl, rfl, rfl, rfl, fun _ h => h⟩

theorem Withdrawn.trans {a b c : Stepping} (h1 : Withdrawn a b) (h2 : Withdrawn b c) : Withdrawn a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    fun o h => h1.2.2.2.2 o (h2.2.2.2.2 o h)⟩

theorem Withdrawn.emit {a b : Stepping} (h : Withdrawn a b) (e : Effect) : Withdrawn a (Workflow.emit b e).2 := h

theorem Withdrawn.mootOwed {a b : Stepping} (h : Withdrawn a b) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    Withdrawn a (Workflow.mootOwed b m by_) := by
  rw [mootOwed_eq]
  exact h.trans ⟨rfl, rfl, rfl, rfl, fun o ho => (List.mem_filter.1 ho).1⟩

theorem Withdrawn.calm {a b : Stepping} (h : Withdrawn a b) : Calm a.s b.s :=
  calm_of_tasks h.1 h.2.1 h.2.2.1 h.2.2.2.1 h.2.2.2.2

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

/-! ## A move's entry from a state the invariant holds of -/

/-- An entry of the task at index `i`, put as `T'` with its id, from a stepping the invariant holds of, keeps the
invariant and every task's id, its start fresh or not. -/
theorem enter_keeps {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (h : AgentInv B.s)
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
    (by rw [htiX]) (by rw [hX]; exact h.2.2) fresh
  have hids := hF.1.2.2.1.trans hX
  have hB := h.but T'.id
  obtain ⟨h1, h2⟩ := move_entry_keeps hidB (by rw [hti0]) hlt mb c reason ended hB.2.2 hB.1 hB.2.1 fresh
  refine ⟨⟨h1, h2, ?_⟩, hids⟩
  unfold C5Frames.DistinctTasks
  rw [hids]
  exact h.2.2

/-- `enter_keeps` at a stepping named by an equation, so a caller matches its goal's stepping by `rfl` alone. -/
theorem enter_keeps' {X B : Stepping} {i : Nat} {T' : Task} (hX : X = { B with s.tasks := B.s.tasks.set i T' })
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h : AgentInv B.s) {M : List String} (hM : B.s.tasks.map (·.id) = M)
    {fresh : Bool} :
    AgentInv (enter X T' mb c reason ended fresh).s ∧ (enter X T' mb c reason ended fresh).s.tasks.map (·.id) = M := by
  subst hX
  obtain ⟨h1, h2⟩ := enter_keeps hidB hlt mb c reason ended h fresh
  exact ⟨h1, h2.trans hM⟩

/-! ## The release of a held retro -/

theorem holdRetro_calm (x : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice)
    (hid : (x.s.tasks.getD ti default).id = t.id) :
    Calm x.s (holdRetro x ti t hold n).s ∧ (holdRetro x ti t hold n).s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
  refine ⟨?_, (SettleFrame.frame_holdRetro x ti t hold n hid).1.2.2.1⟩
  have e := holdRetro_eq x ti t hold n
  dsimp only at e
  rw [e]
  have hq : ∀ (T' : Task) (y : Stepping), y.s.tasks = x.s.tasks.set ti T' → T'.id = t.id →
      T'.state = TaskHeldForChildren →
      y.s.runningAgentsKnown = x.s.runningAgentsKnown → y.s.ownArchitect = x.s.ownArchitect →
      y.s.runningAgents = x.s.runningAgents → y.s.owed = x.s.owed → Calm x.s y.s := by
    intro T' y ht hT hs hk ha hr ho
    refine calm_set ht (hid.trans hT.symm) hk ha hr (fun o h => by rw [ho] at h; exact h) ?_
    intro _ hl _
    exact absurd (hs ▸ hl.1) heldForChildren_ne_running
  split <;> (unfold tellEnded; split) <;> exact hq _ _ rfl rfl rfl rfl rfl rfl rfl

/-- A start held for the children (`awaitChildren`) is no live start: the task awaits its children, so it runs not. -/
theorem awaitChildren_calm (x : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (reason : String) (hid : (x.s.tasks.getD ti default).id = t.id) :
    Calm x.s (awaitChildren x ti t mb c n reason).s := by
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

theorem releaseHeldRetro_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (releaseHeldRetro st).s := by
  unfold releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine (forIn_inv (fun x : Stepping => AgentInv x.s ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id))
      ⟨h, rfl⟩ ?_).1
    intro ti hti x hx
    have hlt : ti < x.s.tasks.length := by
      rw [SettleFrame.length_of_ids hx.2]; exact range_lt hti
    try dsimp only
    split
    · exact hx
    split
    · exact hx
    split
    · -- held again: the task stays held for its children
      obtain ⟨hc, hi⟩ := holdRetro_calm x ti (x.s.tasks.getD ti default)
        (retroHoldOf x.s (x.s.tasks.getD ti default)).fst default rfl
      exact ⟨calm_keeps hc hx.1, hi.trans hx.2⟩
    · -- released: its place is entered from the state before, where it held for its children
      have hB : AgentInv ({ x with s.movedAt := x.«at» } : Stepping).s :=
        calm_keeps (calm_of_tasks rfl rfl rfl rfl (fun _ h => h)) hx.1
      dsimp only [Id.run, ForInStep.value]
      exact enter_keeps' (B := { x with s.movedAt := x.«at» }) (i := ti)
        (T' := { x.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }) rfl rfl hlt _ _ _ _
        hB hx.2

/-! ## The join of the carried joins -/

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
      refine ⟨calm_keeps (calm_set (X := x.s) (i := ti)
        (T := { x.s.tasks.getD ti default with joinUnqueued := false })
        rfl rfl rfl rfl rfl (fun _ h => h) ?_) hx.1,
        (SettleFrame.map_id_set (l := x.s.tasks) (i := ti)
          (x := { x.s.tasks.getD ti default with joinUnqueued := false }) rfl).trans hx.2⟩
      intro hi hl _
      exact ⟨_, getD_mem hi, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl (fun _ h => h) hl⟩

/-! ## The settle of the attestations -/

/-- Making passed tasks done keeps the invariant: a done task does not run. -/
theorem finishAttested_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (finishAttested st).s := by
  obtain ⟨tasks, told, L, hq⟩ := StartAgentMove.finishRounds_gate (st.s.tasks.length + 1) st
  have hq' : (finishAttested st).s = { st.s with tasks, told, lastEffect := L } := hq
  refine calm_keeps (calm_done (X := st.s) (finishAttested_tasks st) ?_ ?_ ?_ ?_) h
  · rw [hq']
  · rw [hq']
  · rw [hq']
  · intro o ho
    rw [hq'] at ho
    exact ho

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
      refine ⟨u0, hu0, rfl, rfl, rfl, rfl, ⟨hl.1, hl.2.1, ?_⟩⟩
      rcases hl.2.2 with hw | ⟨o, ho, h4, h5, h6⟩
      · have hw' : (if (u0.state == TaskPassed) = true then "" else WaitAttestation) = "" := hw
        rw [hwa] at hw'
        exact absurd hw' (by show WaitAttestation ≠ ""; decide)
      · exact Or.inr ⟨o, ho, h4, h5, h6⟩

/-- An attester asked to rejoin waits for its join, and every start owed to it is withdrawn: no live start. Its open
round, if any, is mooted (an effect only). -/
theorem rejoin_calm (x : Stepping) (ti : Nat) {c : Bool} : Calm x.s (rejoinAttester x ti c).s := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Calm.refl _
  split
  · exact waitVerifying_calm x ti
  · split
    all_goals
      simp only [clearRejoinedRound_eq, mootOwed_eq, emit_eq]
      refine calm_set rfl rfl rfl rfl rfl (fun o h => (List.mem_filter.1 h).1) ?_
      rintro - ⟨-, -, hw | ⟨o, ho, hot, -⟩⟩ -
      · exact absurd hw waitJoin_ne
      · have hf := (List.mem_filter.1 ho).2
        simp [hot] at hf

/-- One pass of the settle of the attestations keeps the invariant, where every move on keeps it. -/
theorem settlePass_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) : AgentInv (settlePass st).s := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · have hF := finishAttested_keeps st h
    refine (SettleFrame.forIn_pos (P := fun (_ : Nat) (x : Stepping) => AgentInv x.s ∧
      x.s.tasks.map (·.id) = (finishAttested st).s.tasks.map (·.id)) _ _ _ ⟨hF, rfl⟩ ?_).1
    intro n hn x hx
    have hxl : n < x.s.tasks.length := by rw [SettleFrame.length_of_ids hx.2]; exact hn
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← SettleFrame.getD_id hx.2 n]
      exact SettleFrame.taskIndex_nodup hx.1.2.2 hxl
    have hrej : ∀ c, AgentInv (rejoinAttester x n c).s ∧
        (rejoinAttester x n c).s.tasks.map (·.id) = (finishAttested st).s.tasks.map (·.id) :=
      fun c => ⟨calm_keeps (rejoin_calm x n) hx.1, (SettleFrame.rejoin_frame x n c).1.1.2.2.1.trans hx.2⟩
    have hmv : ∀ c e w, AgentInv (moveOn x n c e w).s ∧
        (moveOn x n c e w).s.tasks.map (·.id) = (finishAttested st).s.tasks.map (·.id) :=
      fun c e w => ⟨hmove x n c e w hxl hx.1,
        (SettleFrame.moveOn_frame x n c e w hxl hx.1.2.2).1.1.2.2.1.trans hx.2⟩
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, hrej _⟩
    split
    · exact ⟨_, rfl, hx⟩
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact hx
      | with_reducible exact hrej _
      | with_reducible exact hmv _ _ _
      | (rw [acceptedMove_s]; exact hmv _ _ _)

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

/-- The settle of the attestations, its round (the sign-off pass, then the attestation pass) repeated, keeps the
invariant, where every move on keeps it. -/
theorem settleAttestations_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) : AgentInv (settleAttestations st).s :=
  SettleRepeat.settle_inv_of (fun x => AgentInv x.s) (fun x hx => settlePass_keeps_of hmove x hx)
    (fun x hx => settleSignOffs_keeps_of hmove x hx) st h

/-! ## The return pass -/

theorem lastImplementation_default : lastImplementation (default : Task) = 0 := by decide

/-- A task the return pass returns stands at an index of the list: past the list, the default task has no
implementing place. -/
theorem index_lt_of_implementation {l : List Task} {i : Nat} (h : lastImplementation (l.getD i default) ≠ 0) :
    i < l.length := by
  refine Classical.byContradiction fun hge => h ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  exact lastImplementation_default

/-- The settle's last pass keeps the invariant: each task it returns is entered at its last implementation step as a
failed input's return enters it (`returnInput_keeps`), and each attester it rejoins waits for its join, owed nothing. -/
theorem returnLacking_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (returnLacking st).s := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine C5Reach.forIn_keep (fun q : Stepping => AgentInv q.s) h ?_
    intro t _ q hq
    show AgentInv (lackingStep st.s t q).s
    unfold lackingStep
    split
    · rename_i hc
      split
      · exact calm_keeps (waitVerifying_calm q _) hq
      · have hi : lastImplementation (lackingTask q t) ≠ 0 := by
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
          exact hc.2
        rw [← returnInput_moved]
        exact returnInput_keeps _ _ _ _ _ (index_lt_of_implementation hi) hq
    · split
      · exact calm_keeps (rejoin_calm q _) hq
      · split
        · exact readForward_of (P := fun x => AgentInv x.s) hq (fun f _ => StartAgentMove.keeps_emit f hq) _ _
        · exact hq

/-- A whole `Settle` keeps the invariant, where every move on keeps it: release of verifying waits, the attestations'
settle, the run end, release of held retros, the join of carried joins, the start of carried reruns and the return
pass, in that order. -/
theorem settle_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → AgentInv (moveOn x ti c n w).s)
    (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (settle s at_).1 := by
  show AgentInv (returnLacking (oweCarriedReruns (joinCarried (releaseHeldRetro (endOverRuns
    (settleAttestations (releaseVerifying { s, effects := [], «at» := at_ })) none))))).s
  exact returnLacking_keeps _ (Rows.oweCarriedReruns_induct (P := fun x => AgentInv x.s) _
    (joinCarried_keeps _ (releaseHeldRetro_keeps _ (endOverRuns_keeps _ _
      (settleAttestations_keeps_of hmove _ (calm_keeps (releaseVerifying_calm _) h)))))
    (fun x ti why hx => oweRerun_keeps x ti why hx))

end StartAgentSettle

open StartAgentSettle

/-- The settle of the attestations keeps the per-agent invariant: it makes passed tasks done, asks attesters to rejoin
(each waits for its join, owed nothing), and moves tasks on (`moveOn_keeps`). -/
theorem settleAttestations_keeps (st : Stepping) (h : AgentInv st.s) : AgentInv (settleAttestations st).s :=
  settleAttestations_keeps_of (fun x ti c n w hti hx => moveOn_keeps x ti c n w hti hx) st h

/-- A `Settle` keeps the per-agent invariant. -/
theorem settle_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (settle s at_).1 :=
  settle_keeps_of (fun x ti c n w hti hx => moveOn_keeps x ti c n w hti hx) s at_ h

/-- A `SettleStart`, the run end before a start, keeps the per-agent invariant. -/
theorem settleStart_keeps (s : State) (at_ : Core.Time) (p : StartPlace) (h : AgentInv s) :
    AgentInv (settleStart s at_ p).1 := by
  show AgentInv (endOverRuns { s, effects := [], «at» := at_ } (some p)).s
  exact endOverRuns_keeps _ _ h

/-- The owner's sign-off keeps the per-agent invariant: a refusal changes no task and no occupant; otherwise the
acceptance's row is written, which no reserve reads, and the settle of the attestations runs, each of whose rounds runs
the sign-off pass (`settleAttestations_keeps_of`, `moveOn_keeps`). -/
theorem signOff_keeps (s : State) (at_ : Core.Time) (task : String) (h : AgentInv s) :
    AgentInv (signOff s at_ task).1 := by
  unfold signOff
  dsimp only
  split
  · exact StartAgentMove.keeps_refuse _ _ _ _ h
  · refine settleAttestations_keeps_of (fun x ti c n w hti hx => moveOn_keeps x ti c n w hti hx) _ ?_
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
