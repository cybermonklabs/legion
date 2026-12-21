import Cores.Workflow.StartAgentMove

/-!
# The per-agent invariant through a settle

`AgentInv` (the loader's contract, the occupants of live starts apart, tasks of distinct ids) holds after every pass
of a `Settle` and of a `SettleStart`, where it held before:

- `endOverRuns` ends runs: it withdraws owed starts and writes the open runs, and moves no task.
- `releaseHeldRetro` holds a retro again (the task stays held for its children, no live start) or releases it and
  enters its place (`move_entry_keeps`, from the state before the release, where the held task is no live start).
- `joinCarried` marks a join queued: the task keeps every field a live start is read from.
- `settleAttestations` makes passed tasks done (no done task runs), asks an attester to rejoin (it waits for its join
  and owes nothing), asks the read of a task's head at its run or tells a stall at a merge's gate (an effect and a
  told record alone), or moves a task on (`moveOn`).
- `returnLacking` returns a task to its last implementation step (`returnInput_keeps`, a move's entry), rejoins an
  attester (it waits for its join and owes nothing), or tells the stall of a task at its merge's gate (a told record
  and a notice alone).
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep

set_option linter.unusedSimpArgs false

namespace StartAgentSettle

/-! ## Changes that start nothing -/

/-- A live start stays live where its task keeps its state, its hold, its wait, its id, its place and its line, and
the owed starts only shrink. -/
theorem live_of {X Y : State} {u u0 : Task} (hs : u.state = u0.state)
    (hh : u.agentHeldByChildren = u0.agentHeldByChildren) (hw : u.wait = u0.wait) (hi : u.id = u0.id)
    (ha : u.«at» = u0.«at») (hl : u.line = u0.line) (ho : ∀ o ∈ Y.owed, o ∈ X.owed) (h : LiveTask Y u) :
    LiveTask X u0 := by
  obtain ⟨h1, h2, h3⟩ := h
  have hstep : stepAt u u.«at» = stepAt u0 u0.«at» := by unfold stepAt; rw [hl, ha]
  refine ⟨hs ▸ h1, hh ▸ h2, ?_⟩
  rcases h3 with h3 | ⟨o, hoY, h4, h5, h6⟩
  · exact Or.inl (hw ▸ h3)
  · exact Or.inr ⟨o, ho o hoY, h4.trans hi, h5.trans ha, h6.trans (by rw [hstep])⟩

/-- A change that puts one task at index `i`, keeping its id, adds no occupant and owes nothing new, is calm where the
task it puts is a live start only as the task it replaces was, read from the same line, place and owner's retro. -/
theorem calm_set {X Y : State} {i : Nat} {T : Task} (ht : Y.tasks = X.tasks.set i T)
    (hid : (X.tasks.getD i default).id = T.id) (hk : Y.runningAgentsKnown = X.runningAgentsKnown)
    (ha : Y.ownArchitect = X.ownArchitect) (hr : Y.runningAgents = X.runningAgents)
    (ho : ∀ o ∈ Y.owed, o ∈ X.owed)
    (hT : i < X.tasks.length → LiveTask Y T → Reserves Y T → ∃ u0 ∈ X.tasks, u0.id = T.id ∧ u0.line = T.line ∧
      u0.«at» = T.«at» ∧ u0.ownersRetro = T.ownersRetro ∧ LiveTask X u0) : Calm X Y := by
  refine ⟨hk, ha, hr, by rw [ht]; exact SettleFrame.map_id_set hid, ?_⟩
  intro u hu hl hres
  have keep : u ∈ X.tasks → ∃ u0 ∈ X.tasks, u0.id = u.id ∧ u0.line = u.line ∧ u0.«at» = u.«at» ∧
      u0.ownersRetro = u.ownersRetro ∧ LiveTask X u0 :=
    fun hx => ⟨u, hx, rfl, rfl, rfl, rfl, live_of rfl rfl rfl rfl rfl rfl ho hl⟩
  by_cases hi : i < X.tasks.length
  · rw [ht] at hu
    rcases List.mem_or_eq_of_mem_set hu with hx | rfl
    · exact keep hx
    · exact hT hi hl hres
  · rw [ht, List.set_eq_of_length_le (by omega)] at hu
    exact keep hu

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
  rcases hd.2.2 j with h | h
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
invariant and every task's id. -/
theorem enter_keeps {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (h : AgentInv B.s) :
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
  exact ⟨StartAgentMove.move_entry_inv B i T' hlt hidB (h.but _) mb c reason ended, hF.1.2.2.1.trans hX⟩

/-- `enter_keeps` at a stepping named by an equation, so a caller matches its goal's stepping by `rfl` alone. -/
theorem enter_keeps' {X B : Stepping} {i : Nat} {T' : Task} (hX : X = { B with s.tasks := B.s.tasks.set i T' })
    (hidB : (B.s.tasks.getD i default).id = T'.id) (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h : AgentInv B.s) {M : List String} (hM : B.s.tasks.map (·.id) = M) :
    AgentInv (enter X T' mb c reason ended).s ∧ (enter X T' mb c reason ended).s.tasks.map (·.id) = M := by
  subst hX
  obtain ⟨h1, h2⟩ := enter_keeps hidB hlt mb c reason ended h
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
        (T' := { x.s.tasks.getD ti default with state := TaskRunning }) rfl rfl hlt _ _ _ _ hB hx.2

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

/-- An attester asked to rejoin waits for its join, and every start owed to it is withdrawn: no live start. -/
theorem rejoin_calm (x : Stepping) (ti : Nat) : Calm x.s (rejoinAttester x ti).s := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Calm.refl _
  · rw [clearRejoinedRound_eq, mootOwed_eq]
    refine calm_set rfl rfl rfl rfl rfl (fun o h => (List.mem_filter.1 h).1) ?_
    rintro - ⟨-, -, hw | ⟨o, ho, hot, -⟩⟩ -
    · exact absurd hw waitJoin_ne
    · have hf := (List.mem_filter.1 ho).2
      simp [hot] at hf

/-- The tell of a stall at the merge's gate (`tellGateStalled`, INFRA-6532) writes a told record and emits the
architect's notice, or changes nothing where that record stands: no task, owed start or occupant changes. -/
theorem tellGateStalled_calm (x : Stepping) (t : Task) : Calm x.s (tellGateStalled x t).s := by
  unfold Workflow.tellGateStalled
  dsimp only [Id.run, pure, bind]
  split
  · exact Calm.refl _
  · exact calm_of_tasks rfl rfl rfl rfl (fun _ h => h)

/-- The tell of the work a blocked join lacks (`tellGateWorkStalled`, INFRA-6532) writes a told record and emits the
architect's notice, or changes nothing where that record stands: no task, owed start or occupant changes. -/
theorem tellGateWorkStalled_calm (x : Stepping) (t : Task) : Calm x.s (tellGateWorkStalled x t).s := by
  unfold Workflow.tellGateWorkStalled
  dsimp only [Id.run, pure, bind]
  split
  · exact Calm.refl _
  · exact calm_of_tasks rfl rfl rfl rfl (fun _ h => h)

/-- The settle's read of a task's head at its run (`queueAttestationReadAtRun`) emits that read at most: no task, owed
start or occupant changes. -/
theorem queueAttestationReadAtRun_calm (x : Stepping) (s : State) (t : Task) :
    Calm x.s (queueAttestationReadAtRun x s t).1.s := by
  unfold Workflow.queueAttestationReadAtRun
  generalize latestRunAt s.runs t.id t.«at» = p
  obtain ⟨run, ok⟩ := p
  cases ok
  · exact Calm.refl _
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · exact Calm.refl _
    · exact calm_of_tasks rfl rfl rfl rfl (fun _ h => h)

/-- A calm change carries what the settle's loop holds: the invariant and the tasks' ids. -/
theorem calm_carry {x y : Stepping} {M : List String} (hc : Calm x.s y.s)
    (hx : AgentInv x.s ∧ x.s.tasks.map (·.id) = M) : AgentInv y.s ∧ y.s.tasks.map (·.id) = M :=
  ⟨calm_keeps hc hx.1, hc.ids.trans hx.2⟩

/-- The stepping `queueAttestationReadAtRun` answers, named by the pair it answers, carries what the settle's loop
holds. -/
theorem atRun_carry {x y : Stepping} {s : State} {t : Task} {q : Bool} {M : List String}
    (heq : queueAttestationReadAtRun x s t = (y, q)) (hx : AgentInv x.s ∧ x.s.tasks.map (·.id) = M) :
    AgentInv y.s ∧ y.s.tasks.map (·.id) = M := by
  have hy : (queueAttestationReadAtRun x s t).1 = y := congrArg Prod.fst heq
  rw [← hy]
  exact calm_carry (queueAttestationReadAtRun_calm x s t) hx

open Lean Elab Tactic Meta in
/-- Closes one goal of the settle's loop, `AgentInv y.s ∧ y.s.tasks.map (·.id) = M`, by the head of the stepping `y`:
the loop's stepping `x` (`hx`), a rejoin (`hrej`), a move on (`hmv`), a tell of a stall at a merge's gate, or the read
the settle asks at a task's run, named by its projection or by the pair it answers. It applies the one lemma of that
head, so no goal is unified against another case's lemma. -/
elab "settle_carry " x:ident hx:ident hrej:ident hmv:ident : tactic => withMainContext do
  let tgt ← whnfR (← instantiateMVars (← getMainTarget))
  let some (lhs, _) := tgt.and? | throwError "settle_carry: expected a conjunction{indentExpr tgt}"
  let ys := lhs.appArg!.consumeMData
  let y := (match ys with
    | .proj _ _ e => e
    | e => e.appArg!).consumeMData
  let xv ← elabTerm x none
  let t ← (match y with
    | .fvar _ => do
      if y == xv then `(tactic| exact $hx)
      else
        let found ← (← getLCtx).findDeclM? fun d => do
          let some (_, l, r) := (← instantiateMVars d.type).eq? | return none
          if l.isAppOf ``Workflow.queueAttestationReadAtRun && r.isAppOf ``Prod.mk && r.appFn!.appArg! == y then
            return some (d.toExpr, false)
          if r.isAppOf ``Workflow.queueAttestationReadAtRun && l.isAppOf ``Prod.mk && l.appFn!.appArg! == y then
            return some (d.toExpr, true)
          return none
        let some (h, symm) := found | throwError "settle_carry: no pair names{indentExpr y}"
        let hs ← Term.exprToSyntax h
        if symm then `(tactic| exact atRun_carry (Eq.symm $hs) $hx) else `(tactic| exact atRun_carry $hs $hx)
    | .proj ``Prod 0 _ => `(tactic| exact calm_carry (queueAttestationReadAtRun_calm _ _ _) $hx)
    | _ =>
      match y.getAppFn.constName? with
      | some ``Prod.fst => `(tactic| exact calm_carry (queueAttestationReadAtRun_calm _ _ _) $hx)
      | some ``Workflow.rejoinAttester => `(tactic| exact $hrej)
      | some ``Workflow.moveOn => `(tactic| exact $hmv _ _ _)
      | some ``Workflow.tellGateStalled => `(tactic| exact calm_carry (tellGateStalled_calm _ _) $hx)
      | some ``Workflow.tellGateWorkStalled => `(tactic| exact calm_carry (tellGateWorkStalled_calm _ _) $hx)
      | _ => throwError "settle_carry: no case for{indentExpr y}" : TacticM (TSyntax `tactic))
  evalTactic t

/-- The settle of the attestations keeps the invariant, where every move on keeps it: a rejoin waits for its join,
owed nothing, and the read of a task's head at its run and the tells of a stall at a merge's gate write no task. -/
theorem settleAttestations_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → AgentInv (moveOn x ti c n w).s)
    (st : Stepping) (h : AgentInv st.s) : AgentInv (settleAttestations st).s := by
  unfold settleAttestations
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
    have hrej : AgentInv (rejoinAttester x n).s ∧
        (rejoinAttester x n).s.tasks.map (·.id) = (finishAttested st).s.tasks.map (·.id) :=
      ⟨calm_keeps (rejoin_calm x n) hx.1, (SettleFrame.rejoin_frame x n).1.1.2.2.1.trans hx.2⟩
    have hmv : ∀ c e w, AgentInv (moveOn x n c e w).s ∧
        (moveOn x n c e w).s.tasks.map (·.id) = (finishAttested st).s.tasks.map (·.id) :=
      fun c e w => ⟨hmove x n c e w hxl hx.1,
        (SettleFrame.moveOn_frame x n c e w hxl hx.1.2.2).1.1.2.2.1.trans hx.2⟩
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, hrej⟩
    split
    · exact ⟨_, rfl, hx⟩
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals settle_carry x hx hrej hmv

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
failed input's return enters it (`returnInput_keeps`), each attester it rejoins waits for its join, owed nothing, and
each stall at a merge's gate it tells writes no task (`tellGateStalled_calm`). -/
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
      have hi : lastImplementation (lackingTask q t) ≠ 0 := by
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
        exact hc.2
      rw [← returnInput_moved]
      exact returnInput_keeps _ _ _ _ _ (index_lt_of_implementation hi) hq
    · split
      · split
        · exact calm_keeps (tellGateStalled_calm q t) hq
        · exact calm_keeps (rejoin_calm q _) hq
      · exact hq

/-- A whole `Settle` keeps the invariant, where every move on keeps it: the attestations' settle, the run end, the
release of held retros, the join of the carried joins and the return pass, in that order. -/
theorem settle_keeps_of
    (hmove : ∀ (x : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ti < x.s.tasks.length → AgentInv x.s → AgentInv (moveOn x ti c n w).s)
    (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (settle s at_).1 := by
  show AgentInv (returnLacking
    (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations { s, effects := [], «at» := at_ }) none)))).s
  exact returnLacking_keeps _ (joinCarried_keeps _ (releaseHeldRetro_keeps _ (endOverRuns_keeps _ _
    (settleAttestations_keeps_of hmove _ h))))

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

/-- info: 'Workflow.settleAttestations_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_keeps
/-- info: 'Workflow.settle_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps
/-- info: 'Workflow.settleStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_keeps

end Workflow
