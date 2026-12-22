import Cores.Workflow.C5
import Cores.Workflow.C5Starts
import Cores.Workflow.RevokeRules

/-!
# The guarantees of the S6 requests, over every step

The move back (`backward`), the one
restart of a step's worker (`retry`) and the lost worker (`worker_lost`) rules of the workflow core. Each guarantee is a
property of a step function, so a planted fault can be refuted against it (`Faults/S6*.lean`), and each holds of the
copy's `step` over every state it names:

- G1 `OnMainUnchanged`: no move back, lost worker, or retry that neither enters its step nor
  holds its start for the children (`entersOrHolds`), changes a task whose work is on main (`onMain`, the copy's one
  predicate of it: its own pull request merged to main, or its passed head
  merged outside it); `retry_entry_writes`: a retry of a step no run of it has entered (Go's
  `restartEnter`), or of a step an open child holds, writes no other task, and its own only as an entry's outcomes do
  (`EntryOutcome`): at its place, entered as it was, waiting for its busy agent, verifying where it takes a merge
  already made, held at its retro or awaiting its children.
- G2 one live start per agent: `step_keeps_one_live_start` (`StartAgentWhole.lean`) over the three events.
- G3 a fresh retry is never lost: `FreshRetryReachesStart` (it re-sends or owes the step's entry fresh, holds its start
  fresh, owes the start of the step it enters fresh, or finds it held fresh already; or its entry or its hold for the
  children holds the task, at its retro or for its children, or enters the owner's acceptance or a merge), and
  `heldAs_fresh` with `held_starts_kept`: a held start keeps its Fresh until a step ends it.
- G4 `LostWorkerOwed`: a failed claim's task always has an owner
  told: the entry owed again below the lost worker's bound, and at the bound `LostWorkerStopped`: no owe,
  the architect told that the restarts stopped, the end's point kept.
- G5 `ReturnCountedOnce`: an S6 event raises a task's count of returns by at most one, and by one only as a move back
  that ends the task's run failed and returned.
-/

namespace Workflow

open SettleFrame

/-- A move back, a retry or a lost worker. -/
def S6Event (e : Event) : Prop := e.kind = EventBackward ∨ e.kind = EventRetry ∨ e.kind = EventWorkerLost

theorem kind_ne {e : Event} {k k' : EventKind} (he : e.kind = k) (h : k ≠ k') : (e.kind == k') = false :=
  beq_eq_false_iff_ne.mpr (by rw [he]; exact h)

theorem step_backward_eq (s : State) {e : Event} (he : e.kind = EventBackward) :
    step s e = backward s e.«at» e.backward := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [kind_ne he (by decide), Bool.false_and]
  simp only [step, kind_ne he (k' := EventReport) (by decide), kind_ne he (k' := EventDelivered) (by decide),
    kind_ne he (k' := EventPullRequest) (by decide), kind_ne he (k' := EventAgentAvailable) (by decide),
    kind_ne he (k' := EventAwaitAgent) (by decide), kind_ne he (k' := EventSettle) (by decide),
    kind_ne he (k' := EventSettleStart) (by decide), hw, show (e.kind == EventBackward) = true from beq_iff_eq.mpr he,
    Bool.false_eq_true, ↓reduceIte]

theorem step_retry_eq (s : State) {e : Event} (he : e.kind = EventRetry) : step s e = retry s e.«at» e.retry := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [kind_ne he (by decide), Bool.false_and]
  simp only [step, kind_ne he (k' := EventReport) (by decide), kind_ne he (k' := EventDelivered) (by decide),
    kind_ne he (k' := EventPullRequest) (by decide), kind_ne he (k' := EventAgentAvailable) (by decide),
    kind_ne he (k' := EventAwaitAgent) (by decide), kind_ne he (k' := EventSettle) (by decide),
    kind_ne he (k' := EventSettleStart) (by decide), hw, kind_ne he (k' := EventBackward) (by decide),
    show (e.kind == EventRetry) = true from beq_iff_eq.mpr he, Bool.false_eq_true, ↓reduceIte]

theorem step_workerLost_eq (s : State) {e : Event} (he : e.kind = EventWorkerLost) :
    step s e = workerLost s e.«at» e.workerLost := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [kind_ne he (by decide), Bool.false_and]
  simp only [step, kind_ne he (k' := EventReport) (by decide), kind_ne he (k' := EventDelivered) (by decide),
    kind_ne he (k' := EventPullRequest) (by decide), kind_ne he (k' := EventAgentAvailable) (by decide),
    kind_ne he (k' := EventAwaitAgent) (by decide), kind_ne he (k' := EventSettle) (by decide),
    kind_ne he (k' := EventSettleStart) (by decide), hw, kind_ne he (k' := EventBackward) (by decide),
    kind_ne he (k' := EventRetry) (by decide), show (e.kind == EventWorkerLost) = true from beq_iff_eq.mpr he,
    Bool.false_eq_true, ↓reduceIte]

/-! ## What the move back writes of the tasks -/

/-- The entry of a move back of the task at `ti` to `target`, at a stepping whose tasks are of distinct ids: the task's
count of returns rises by one, and no other task changes. -/
theorem moveBack_tasks (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (n : Notice) (w : StepRecord)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length) :
    ((moveBack st ti target reason n w).s.tasks.getD ti default).pass = (st.s.tasks.getD ti default).pass + 1 ∧
    (∀ j, ti ≠ j → (moveBack st ti target reason n w).s.tasks.getD j default = st.s.tasks.getD j default) := by
  let T' : Task := { st.s.tasks.getD ti default with wait := "", «at» := target, pass := (st.s.tasks.getD ti default).pass + 1 }
  have hid : (st.s.tasks.getD ti default).id = T'.id := rfl
  have hti' : (taskIndex st.s.tasks T'.id).1 = ti := by
    rw [← hid, (SettleFrame.taskIndex_nodup hN hti)]
  obtain ⟨-, -, -, hE⟩ := enters hid hti' hti true default reason n
  have hk := RevokeRules.entry_keeps hE hti
  have ho := fun j (hj : ti ≠ j) => RevokeRules.entry_others hE hj
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  rw [emit_eq]
  exact ⟨hk.1, fun j hj => ho j hj⟩

/-- A move back ends the run it left failed, returned to its place, among its effects and before any effect after. -/
theorem ends_in_append (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (n : Notice) (w : StepRecord)
    (post : List Effect) (id : String) (hid : w.task = id) (hne : target ≠ 0) :
    ∃ f ∈ (moveBack st ti target reason n w).effects ++ post, f.kind = EffectEndStep ∧ f.step.result = ResultFailed ∧
      f.step.returnedTo ≠ 0 ∧ f.step.task = id := by
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  rw [emit_eq]
  exact ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl, rfl, hne, hid⟩

theorem ends_in (st : Stepping) (ti : Nat) (target : Int64) (reason : String) (n : Notice) (w : StepRecord)
    (id : String) (hid : w.task = id) (hne : target ≠ 0) :
    ∃ f ∈ (moveBack st ti target reason n w).effects, f.kind = EffectEndStep ∧ f.step.result = ResultFailed ∧
      f.step.returnedTo ≠ 0 ∧ f.step.task = id := by
  have h := ends_in_append st ti target reason n w [] id hid hne
  rwa [List.append_nil] at h

theorem endingOf_task (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) :
    (endingOf s t stands row entry).2.task = t.id := by
  simp only [endingOf]
  split <;> rfl

private theorem applyBackward_plain_tasks (s : State) (t : Core.Time) (ti : Nat) (target : Int64) (b : Backward)
    (hN : (s.tasks.map (·.id)).Nodup) (hti : ti < s.tasks.length)
    (hMerger : backwardToAttester s.attests (s.tasks.getD ti default) b = false)
    (hRepair : backwardWaitsForFix (s.tasks.getD ti default) target = false) :
    ((applyBackward { s, effects := [], «at» := t } ti target b).s.tasks.getD ti default).pass =
        (s.tasks.getD ti default).pass + 1 ∧
    (∀ j, ti ≠ j → (applyBackward { s, effects := [], «at» := t } ti target b).s.tasks.getD j default =
      s.tasks.getD j default) := by
  simp only [applyBackward, hMerger, hRepair, Bool.false_eq_true, ↓reduceIte]
  repeat' split
  all_goals
    try simp only [emit_eq]
    exact ⟨(moveBack_tasks _ ti target _ _ _ (by exact hN) (by exact hti)).1,
      (moveBack_tasks _ ti target _ _ _ (by exact hN) (by exact hti)).2⟩

private theorem applyBackward_plain_ends (s : State) (t : Core.Time) (ti : Nat) (target : Int64) (b : Backward)
    (hne : target ≠ 0)
    (hMerger : backwardToAttester s.attests (s.tasks.getD ti default) b = false)
    (hRepair : backwardWaitsForFix (s.tasks.getD ti default) target = false) :
    ∃ f ∈ (applyBackward { s, effects := [], «at» := t } ti target b).effects, f.kind = EffectEndStep ∧
      f.step.result = ResultFailed ∧ f.step.returnedTo ≠ 0 ∧ f.step.task = (s.tasks.getD ti default).id := by
  let task := s.tasks.getD ti default
  let stands := actStanding task
  let here := (stepAt task task.«at»).1
  let ending := endingOf s task stands (rowAt s.rows task.id task.«at» here.role) (backwardEntry s task b.role).1
  let toPhase := (stepAt task target).1.phase
  let ended := { ending.1 with summary := "", verdict := "", why := backwardNoticeWords toPhase here.role b.reason }
  let initial : Stepping := { s := { s with movedAt := t }, effects := [], «at» := t }
  let carry : StepRecord := { (default : StepRecord) with task := task.id, place := task.«at», role := here.role }
  let prepared := if stands == Retro || stands == Merging then
    (emit initial { (default : Effect) with kind := EffectCarryDefects, step := carry }).2 else initial
  let moved := moveBack prepared ti target b.reason ended ending.2
  let post : Message := { to := "", role := b.role, body := backwardMoveReason stands toPhase b.role b.reason }
  let effect : Effect := { (default : Effect) with kind := EffectPost, message := post }
  have hid : ending.2.task = task.id := endingOf_task _ _ _ _ _
  simp only [applyBackward, hMerger, hRepair, Bool.false_eq_true, ↓reduceIte]
  change ∃ f ∈ (if (moved.s.tasks.getD ti default).state == TaskAwaitingChildren then moved
      else (emit moved effect).2).effects,
    f.kind = EffectEndStep ∧ f.step.result = ResultFailed ∧ f.step.returnedTo ≠ 0 ∧ f.step.task = task.id
  split
  · exact ends_in prepared ti target b.reason ended ending.2 task.id hid hne
  · rw [emit_eq]
    exact ends_in_append prepared ti target b.reason ended ending.2
      [{ effect with id := moved.s.lastEffect + 1 }] task.id hid hne

/-- The two CI paths of `applyBackward` delegate to their pinned return, in guard order. -/
theorem applyBackward_ci (x : Stepping) (ti : Nat) (target : Int64) (b : Backward) :
    let task := x.s.tasks.getD ti default
    let entry := (backwardEntry x.s task b.role).1.entry
    (backwardToAttester x.s.attests task b = true →
      applyBackward x ti target b = ciMergeReturn x { (default : TestingWait) with
        task := task.id, entry, tested := task.pullHead, reason := b.reason }) ∧
    (backwardToAttester x.s.attests task b = false → backwardWaitsForFix task target = true →
      applyBackward x ti target b = ciStepReturn x { (default : TestingWait) with
        task := task.id, entry, number := target, reason := b.reason }) := by
  dsimp only
  constructor
  · intro h
    simp only [applyBackward, h, ↓reduceIte]
  · intro h h'
    simp only [applyBackward, h, h', Bool.false_eq_true, ↓reduceIte]

/-- On a CI return the tasks are those of the pinned helper. Otherwise only the task that moves is changed and
its return count rises once. -/
theorem applyBackward_tasks (s : State) (t : Core.Time) (ti : Nat) (target : Int64) (b : Backward)
    (hN : (s.tasks.map (·.id)).Nodup) (hti : ti < s.tasks.length) :
    let x : Stepping := { s, effects := [], «at» := t }
    let task := s.tasks.getD ti default
    let entry := (backwardEntry s task b.role).1.entry
    let out := applyBackward x ti target b
    if backwardToAttester s.attests task b then
      out.s.tasks = (ciMergeReturn x { (default : TestingWait) with
        task := task.id, entry, tested := task.pullHead, reason := b.reason }).s.tasks
    else if backwardWaitsForFix task target then
      out.s.tasks = (ciStepReturn x { (default : TestingWait) with
        task := task.id, entry, number := target, reason := b.reason }).s.tasks
    else (out.s.tasks.getD ti default).pass = task.pass + 1 ∧
      ∀ j, ti ≠ j → out.s.tasks.getD j default = s.tasks.getD j default := by
  dsimp only
  split
  · exact congrArg (·.s.tasks) ((applyBackward_ci _ ti target b).1 (by assumption))
  · rename_i hm
    have hm' := Bool.eq_false_iff.mpr hm
    split
    · exact congrArg (·.s.tasks) ((applyBackward_ci _ ti target b).2 hm' (by assumption))
    · exact applyBackward_plain_tasks _ _ _ _ _ hN hti hm' (Bool.eq_false_iff.mpr (by assumption))

/-- On a CI return the ending and other effects are those of the pinned helper. An ordinary move ends its run
failed and returned. -/
theorem applyBackward_ends (s : State) (t : Core.Time) (ti : Nat) (target : Int64) (b : Backward) :
    let x : Stepping := { s, effects := [], «at» := t }
    let task := s.tasks.getD ti default
    let entry := (backwardEntry s task b.role).1.entry
    let out := applyBackward x ti target b
    if backwardToAttester s.attests task b then
      out.effects = (ciMergeReturn x { (default : TestingWait) with
        task := task.id, entry, tested := task.pullHead, reason := b.reason }).effects
    else if backwardWaitsForFix task target then
      out.effects = (ciStepReturn x { (default : TestingWait) with
        task := task.id, entry, number := target, reason := b.reason }).effects
    else target ≠ 0 → ∃ f ∈ out.effects, f.kind = EffectEndStep ∧
      f.step.result = ResultFailed ∧ f.step.returnedTo ≠ 0 ∧ f.step.task = task.id := by
  dsimp only
  split
  · exact congrArg (·.effects) ((applyBackward_ci _ ti target b).1 (by assumption))
  · rename_i hm
    have hm' := Bool.eq_false_iff.mpr hm
    split
    · exact congrArg (·.effects) ((applyBackward_ci _ ti target b).2 hm' (by assumption))
    · intro hne
      exact applyBackward_plain_ends _ _ _ _ _ hne hm' (Bool.eq_false_iff.mpr (by assumption))

private theorem enterCI_tasks (x : Stepping) (i : Nat) (u : Task) (back : Bool) (why : String)
    (hi : i < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hid : (x.s.tasks.getD i default).id = u.id) :
    let q := enterCI { x with s.tasks := putTask x.s.tasks i u } u back why
    (q.s.tasks.getD i default).pass = u.pass ∧
      ∀ j, i ≠ j → q.s.tasks.getD j default = x.s.tasks.getD j default := by
  let put := { x with s.tasks := putTask x.s.tasks i u }
  have hp : i < put.s.tasks.length := by simpa [put, putTask] using hi
  have hn : (put.s.tasks.map (·.id)).Nodup := by
    change ((x.s.tasks.set i u).map (·.id)).Nodup
    rw [map_id_set hid]
    exact hN
  have hg : put.s.tasks.getD i default = u := getD_set_self hi
  have hidx : (taskIndex put.s.tasks u.id).1 = i := by
    rw [← hg, taskIndex_nodup hn hp]
  obtain ⟨-, -, -, hE⟩ := enters (show (put.s.tasks.getD i default).id = u.id from congrArg Task.id hg)
    hidx hp back default why default
  exact ⟨(RevokeRules.entry_keeps hE hp).1,
    fun j hj => (RevokeRules.entry_others hE hj).trans (getD_set_ne hj.symm)⟩

private theorem ciMergeReturn_tasks (x : Stepping) (i : Nat) (w : TestingWait)
    (hidx : taskIndex x.s.tasks w.task = (i, true))
    (hi : i < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    ((ciMergeReturn x w).s.tasks.getD i default).pass = (x.s.tasks.getD i default).pass ∧
    ∀ j, i ≠ j → (ciMergeReturn x w).s.tasks.getD j default = x.s.tasks.getD j default := by
  simp only [ciMergeReturn, hidx, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure,
    Bool.not_true, Bool.false_or]
  split
  · exact ⟨rfl, fun _ _ => rfl⟩
  split
  · exact ⟨rfl, fun _ _ => rfl⟩
  let task := x.s.tasks.getD i default
  generalize entryRun x.s.runs task.id task.«at» Merger = p
  rcases p with ⟨entry, found⟩
  dsimp only
  split
  · exact ⟨rfl, fun _ _ => rfl⟩
  let put (z : Stepping) := { z with s.told := (ciFailures x.s task ++ [""]).foldl
    (fun marks check => putTold marks (ciMark x.s task ToldCIAttester w.tested check)) x.s.told }
  let z := mootOwed (put x) (fun o => o.task == task.id && o.place == task.«at») Core.NoLongerWanted
  have hz : z.s.tasks = x.s.tasks := mootOwed_tasks _ _ _
  let u := { task with «at» := ciAttestingPlace task, state := TaskRunning, wait := "" }
  have finish (a : Stepping) (ha : a.s.tasks = x.s.tasks) (msg : String) :
      ((wakeCIAttester a i task (ciAttestingPlace task) msg).s.tasks.getD i default).pass = task.pass ∧
      ∀ j, i ≠ j → (wakeCIAttester a i task (ciAttestingPlace task) msg).s.tasks.getD j default =
        x.s.tasks.getD j default := by
    have h := enterCI_tasks a i u false "Follow the separate failure notice for this task."
      (by rwa [ha]) (by rwa [ha]) (by rw [ha])
    unfold wakeCIAttester
    simp only [(same_ciTell _ _ _ _).1]
    exact ⟨h.1, fun j hj => (h.2 j hj).trans (by rw [ha])⟩
  exact finish _ hz _

private theorem earlierCIPlace_ne_zero {a b : Int64} (hb : b ≠ 0) :
    earlierCIPlace a b ≠ 0 := by
  unfold earlierCIPlace
  split
  · exact hb
  · rename_i ha
    have ha' : a ≠ 0 := fun h => ha (beq_iff_eq.mpr h)
    rcases le_total a b with hab | hba
    · rw [min_eq_left hab]
      exact ha'
    · rw [min_eq_right hba]
      exact hb

private theorem afterCIFix_return_tasks (x : Stepping) (i : Nat) (f : CIFix)
    (hfix : (x.s.tasks.getD i default).ciFix = some f)
    (hret : f.endHead ≠ "" → f.returnTo ≠ 0)
    (hi : i < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    let before := (x.s.tasks.getD i default).pass
    let after := ((afterCIFix x i).s.tasks.getD i default).pass
    (after = before ∨ after = before + 1) ∧
    ∀ j, i ≠ j → (afterCIFix x i).s.tasks.getD j default = x.s.tasks.getD j default := by
  let task := x.s.tasks.getD i default
  simp only [afterCIFix, hfix, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure]
  split
  · exact ⟨Or.inl rfl, fun _ _ => rfl⟩
  rename_i hRun
  have hEnd : f.endHead ≠ "" := by
    intro h
    apply hRun
    simp [h]
  let target := if (f.head != f.endHead || f.received) && isStepPlace task (f.place + 1)
    then earlierCIPlace f.returnTo (f.place + 1) else f.returnTo
  have hTarget : target ≠ 0 := by
    unfold target
    split
    · rename_i hChoose
      simp only [Bool.and_eq_true] at hChoose
      have hPlace : f.place + 1 ≠ 0 := by
        intro he
        rw [he] at hChoose
        simp [isStepPlace, stepAt] at hChoose
      exact earlierCIPlace_ne_zero hPlace
    · exact hret hEnd
  have hReturn (u : Task) (hp : u.pass = task.pass) (hid : u.id = task.id) (why : String) :
      ((returnAfterCI x i u target why).s.tasks.getD i default).pass = task.pass + 1 ∧
      ∀ j, i ≠ j → (returnAfterCI x i u target why).s.tasks.getD j default = x.s.tasks.getD j default := by
    have h := enterCI_tasks x i { u with «at» := target, wait := "", state := TaskRunning, pass := u.pass + 1 }
      true why hi hN hid.symm
    exact ⟨h.1.trans (congrArg (· + 1) hp), h.2⟩
  have hb : (target != 0) = true := bne_iff_ne.mpr hTarget
  change (let q := if target != 0 then _ else _
    (((q.s.tasks.getD i default).pass = task.pass ∨ (q.s.tasks.getD i default).pass = task.pass + 1) ∧
      ∀ j, i ≠ j → q.s.tasks.getD j default = x.s.tasks.getD j default))
  simp only [hb, ↓reduceIte]
  split <;> exact ⟨Or.inr (hReturn _ rfl rfl _).1, (hReturn _ rfl rfl _).2⟩

private theorem deferredReturn_tasks (x : Stepping) (i : Nat) (target : Int64) (c : Handoff) (w : StepRecord)
    (hz : target ≠ 0) (hi : i < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    let q := (deferCITransition x i target c w).getD x
    let before := (x.s.tasks.getD i default).pass
    ((q.s.tasks.getD i default).pass = before ∨ (q.s.tasks.getD i default).pass = before + 1) ∧
    ∀ j, i ≠ j → q.s.tasks.getD j default = x.s.tasks.getD j default := by
  dsimp only
  let task := x.s.tasks.getD i default
  cases hf : task.ciFix with
  | none =>
    change (x.s.tasks.getD i default).ciFix = none at hf
    simp only [deferCITransition, hf, Id.run_bind, Id.run_pure, Rows.id_bind, Rows.id_run, Rows.id_pure, Option.getD_none]
    exact ⟨Or.inl rfl, fun _ _ => rfl⟩
  | some f =>
    rw [deferCIReturn_eq x i target c w f hz hf]
    let toFix := target == f.place && f.endHead == ""
    let g := if toFix then { f with deferred := true, stepReport := c, received := true }
      else { f with deferred := true, stepReport := c, returnTo := earlierCIPlace f.returnTo target }
    let q := if toFix && f.entry > 0 then ciTell x f.place task (ciReportText c) else x
    let u := { task with ciFix := some g, wait := WaitCI }
    let z := forgetRunningAgent { q with s.tasks := putTask q.s.tasks i u } task.id
    let z' := if w.entry > 0 then (emit z { (default : Effect) with
      kind := EffectEndStep, step := { w with result := ResultFailed } }).2 else z
    have hq : q.s.tasks = x.s.tasks := by
      unfold q
      split
      · exact (same_ciTell _ _ _ _).1
      · rfl
    have hz' : z'.s.tasks = putTask x.s.tasks i u := by
      unfold z'
      split <;> exact congrArg (fun l => putTask l i u) hq
    have hGet : z'.s.tasks.getD i default = u := by rw [hz']; exact getD_set_self hi
    have hf' : (z'.s.tasks.getD i default).ciFix = some g := by rw [hGet]
    have hRet : g.endHead ≠ "" → g.returnTo ≠ 0 := by
      unfold g
      split
      · rename_i h
        simp only [toFix, Bool.and_eq_true, beq_iff_eq] at h
        exact fun hn => False.elim (hn h.2)
      · exact fun _ => earlierCIPlace_ne_zero hz
    have h := afterCIFix_return_tasks z' i g hf' hRet (by rw [hz']; simpa [putTask] using hi)
      (by rw [hz']; change ((x.s.tasks.set i u).map (·.id)).Nodup; rwa [map_id_set rfl])
    change _ ∧ ∀ j, i ≠ j → (afterCIFix z' i).s.tasks.getD j default = x.s.tasks.getD j default
    exact ⟨by simpa only [hGet] using h.1, fun j hj =>
      (h.2 j hj).trans (by rw [hz']; exact getD_set_ne hj.symm)⟩

private theorem ciStepReturn_tasks (x : Stepping) (i : Nat) (w : TestingWait)
    (hidx : taskIndex x.s.tasks w.task = (i, true)) (hz : w.number ≠ 0)
    (hi : i < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    let before := (x.s.tasks.getD i default).pass
    let after := ((ciStepReturn x w).s.tasks.getD i default).pass
    (after = before ∨ after = before + 1) ∧
      ∀ j, i ≠ j → (ciStepReturn x w).s.tasks.getD j default = x.s.tasks.getD j default := by
  simp only [ciStepReturn, hidx, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure,
    Bool.not_true, Bool.false_or]
  split
  · exact ⟨Or.inl rfl, fun _ _ => rfl⟩
  let task := x.s.tasks.getD i default
  generalize stepAt task task.«at» = p
  rcases p with ⟨step, ok⟩
  dsimp only
  split
  · exact ⟨Or.inl rfl, fun _ _ => rfl⟩
  generalize entryRun x.s.runs task.id task.«at» step.role = p
  rcases p with ⟨entry, found⟩
  dsimp only
  split
  · exact ⟨Or.inl rfl, fun _ _ => rfl⟩
  exact deferredReturn_tasks x i w.number _ _ hz hi hN

/-! ## G1: no S6 event changes a task whose work is on main -/

/-- Whether a decision enters its task's step (`Restart.enter`) or holds its start for the children
(`Restart.awaitChildren`): the two that write the task as an entry does. -/
def entersOrHolds : Restart → Bool
  | .enter .. => true
  | .awaitChildren .. => true
  | _ => false

/-- G1 over a step function (no step changes a task whose work is on main, except to close
it): from a state of distinct task ids, a move back, a lost worker, or a retry that neither enters its step nor holds
its start for the children (`entersOrHolds`, whose writes `retry_entry_writes` states) leaves every task whose work is
on main (`onMain`) as it was. -/
def OnMainUnchanged (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), S6Event e → (s.tasks.map (·.id)).Nodup →
    (e.kind = EventRetry → entersOrHolds (retryJudge s e.«at» e.retry) = false) →
    ∀ j, j < s.tasks.length → onMain (s.tasks.getD j default) = true →
    (stepFn s e).1.tasks.getD j default = s.tasks.getD j default

theorem backward_others (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) (j : Nat) :
    (∀ ti target, backwardJudge s b = .applied ti target → ti ≠ j) →
    (backward s t b).1.tasks.getD j default = s.tasks.getD j default := by
  intro hne
  unfold backward
  split
  · rfl
  · rename_i ti target hj
    have hM := S6Judge.backwardJudge_applied hj
    have hIdx := SettleFrame.taskIndex_nodup hN hM.index
    have ht : target ≠ 0 := by intro h; rw [h] at hM; exact (by decide : ¬ (0 : Int64) < 0) hM.pos
    cases hm : backwardToAttester s.attests (s.tasks.getD ti default) b
    · cases hr : backwardWaitsForFix (s.tasks.getD ti default) target
      · exact (applyBackward_plain_tasks s t ti target b hN hM.index hm hr).2 j (hne ti target hj)
      · change ((applyBackward _ ti target b).s.tasks.getD j default) = _
        rw [(applyBackward_ci _ ti target b).2 hm hr]
        exact (ciStepReturn_tasks _ ti _ hIdx ht hM.index hN).2 j (hne ti target hj)
    · change ((applyBackward _ ti target b).s.tasks.getD j default) = _
      rw [(applyBackward_ci _ ti target b).1 hm]
      exact (ciMergeReturn_tasks _ ti _ hIdx hM.index hN).2 j (hne ti target hj)

/-- A task that waits for its agent already is the task its wait for the agent writes. -/
theorem with_wait_agent {t : Task} (h : t.wait = WaitAgent) : { t with wait := WaitAgent } = t := by
  cases t
  simp_all

theorem restartOut_tasks (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since →
      ti < s.tasks.length ∧ (s.tasks.getD ti default).wait = WaitAgent)
    (hen : entersOrHolds j = false) :
    (restartOut s t j).1.tasks = s.tasks := by
  cases j with
  | refused status code words => rfl
  | nothing => rfl
  | rehold ti start since =>
    obtain ⟨hti, hw⟩ := hrh ti start since rfl
    unfold restartOut
    dsimp only
    rw [waitAgent_eq]
    dsimp only
    rw [forgetRunningAgent_tasks, mootOwed_tasks, SettleFrame.taskIndex_nodup hN hti]
    show s.tasks.set ti { s.tasks.getD ti default with wait := WaitAgent } = s.tasks
    rw [with_wait_agent hw, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some,
      List.set_getElem_self]
  | reowe o lost =>
    obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } lost
    rw [S6Judge.restartOut_reowe_eq, hk, owe_eq]
  | resend o => rw [restartOut, emit_eq]
  | enter ti fresh reason => exact absurd hen (by simp [entersOrHolds])
  | stopped o lost limit =>
    obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some lost)
    rw [S6Judge.restartOut_stopped_eq, hk, emit_eq]
  | awaitChildren ti reason => exact absurd hen (by simp [entersOrHolds])

theorem retry_tasks (s : State) (t : Core.Time) (r : Retry) (hN : (s.tasks.map (·.id)).Nodup)
    (hen : entersOrHolds (retryJudge s t r) = false) :
    (retry s t r).1.tasks = s.tasks :=
  restartOut_tasks s t _ hN (fun ti start since hj =>
    ⟨(S6Judge.retryJudge_rehold hj).index, (S6Judge.retryJudge_rehold hj).waits⟩) hen

theorem workerLost_tasks (s : State) (t : Core.Time) (w : WorkerLost) :
    (workerLost s t w).1.tasks = s.tasks := by
  unfold workerLost
  rcases S6Judge.workerLostJudge_shape s t w with hj | ⟨o, p, hj⟩ | ⟨o, p, l, hj⟩ <;> rw [hj]
  · rfl
  · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
    rw [S6Judge.restartOut_reowe_eq, hk, owe_eq]
  · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
    rw [S6Judge.restartOut_stopped_eq, hk, emit_eq]

/-- G1: the copy meets `OnMainUnchanged`. -/
theorem on_main_unchanged : OnMainUnchanged step := by
  intro s e he hN hen j _ hm
  rcases he with he | he | he
  · rw [step_backward_eq s he]
    refine backward_others s e.«at» e.backward hN j fun ti target hj hij => ?_
    have hM := S6Judge.backwardJudge_applied hj
    subst hij
    rw [hM.notOnMain] at hm
    exact Bool.false_ne_true hm
  · rw [step_retry_eq s he, retry_tasks s e.«at» e.retry hN (hen he)]
  · rw [step_workerLost_eq s he, workerLost_tasks]

/-- What an entry writes of the task it enters (`Entry`), `T'` the task it puts at the index and `X` the task there
after: its place, its count of returns and its id kept, and its state and wait as one of the entry's own outcomes
leaves them: entered as it was, waiting for its busy agent, verifying where it takes a merge already made, held at its
retro, or awaiting its children. -/
def EntryOutcome (T' X : Task) : Prop :=
  X.«at» = T'.«at» ∧ X.pass = T'.pass ∧ X.id = T'.id ∧
    (X.state = T'.state ∧ X.wait = T'.wait ∨ X.state = T'.state ∧ X.wait = WaitAgent ∨
      X.state = TaskVerifying ∧ X.wait = T'.wait ∨ X.state = TaskHeldForChildren ∧ X.wait = T'.wait ∨
      X.state = TaskAwaitingChildren ∧ X.wait = T'.wait)

theorem entry_outcome {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} {startFresh : Bool}
    (h : Entry B i T' mb c reason ended suffix s' effs startFresh) (hi : i < B.s.tasks.length) :
    EntryOutcome T' (s'.tasks.getD i default) := by
  have hw : ∀ X : Task, EntryOutcome T' X → EntryOutcome T' ((B.s.tasks.set i X).getD i default) := fun X hX => by
    rw [Workflow.getD_set_self hi]; exact hX
  have hwait : EntryOutcome T' (if HoldPoint T' then { T' with retroHeldTold := [] } else T') := by
    unfold EntryOutcome; split <;> exact ⟨rfl, rfl, rfl, Or.inl ⟨rfl, rfl⟩⟩
  have hbusy :
      EntryOutcome T' { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with wait := WaitAgent } := by
    unfold EntryOutcome; split <;> exact ⟨rfl, rfl, rfl, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
  have hverify : EntryOutcome T'
      { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with state := TaskVerifying } := by
    unfold EntryOutcome; split <;> exact ⟨rfl, rfl, rfl, Or.inr (Or.inr (Or.inl ⟨rfl, rfl⟩))⟩
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ ⟨rfl, rfl, rfl, Or.inl ⟨rfl, rfl⟩⟩
      · refine SettleAttest.by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ hbusy) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine SettleAttest.by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => by rw [hout ho]; exact hw _ hverify) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact SettleAttest.by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _ hwait)
          (fun ho => by rw [hout ho]; exact hw _ hwait)
    · rw [hout (h2 hh hc)]; exact hw _ ⟨rfl, rfl, rfl, Or.inr (Or.inr (Or.inr (Or.inr ⟨rfl, rfl⟩)))⟩
  · rw [hout (h1 hh)]; exact hw _ ⟨rfl, rfl, rfl, Or.inr (Or.inr (Or.inr (Or.inl ⟨rfl, rfl⟩)))⟩

/-- A stepping whose task at `i` is put there again is the stepping. -/
theorem set_self_stepping (B : Stepping) {i : Nat} (hi : i < B.s.tasks.length) :
    ({ B with s.tasks := B.s.tasks.set i (B.s.tasks.getD i default) } : Stepping) = B := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some, List.set_getElem_self]

/-- G1 at a retry that enters its step (Go's `restartEnter`) or holds its
start for the children (the engine's retry of a phase an open child holds): from a state of distinct task ids, it
writes no task but the one it retries, and that one only as an entry's own outcomes do (`EntryOutcome`): at its place,
with its count of returns, entered as it was, waiting for its busy agent, verifying where it takes a merge already
made, held at its retro, or awaiting its children. -/
theorem retry_entry_writes (s : State) (e : Event) (he : e.kind = EventRetry) (hN : (s.tasks.map (·.id)).Nodup)
    (hj : entersOrHolds (retryJudge s e.«at» e.retry) = true) :
    (∀ j, retryScope s e.retry ≠ j → (step s e).1.tasks.getD j default = s.tasks.getD j default) ∧
      EntryOutcome (s.tasks.getD (retryScope s e.retry) default)
        ((step s e).1.tasks.getD (retryScope s e.retry) default) := by
  rw [step_retry_eq s he, retry]
  generalize hd : retryJudge s e.«at» e.retry = d at hj ⊢
  cases d
  case enter ti fresh reason =>
    have hE := S6Judge.retryJudge_enter hd
    rw [← hE.scope]
    have hidx : (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti := by
      rw [C5Frames.taskIndex_nodup hN hE.index]
    obtain ⟨-, -, -, hEn⟩ := enters (B := { s, effects := [], «at» := e.«at» }) (i := ti)
      (T' := ({ s, effects := [], «at» := e.«at» } : Stepping).s.tasks.getD ti default) rfl hidx hE.index false
      default reason default fresh
    rw [set_self_stepping { s, effects := [], «at» := e.«at» } hE.index] at hEn
    rw [S6Judge.restartOut_enter_eq]
    exact ⟨fun j hne => RevokeRules.entry_others hEn hne, entry_outcome hEn hE.index⟩
  case awaitChildren ti reason =>
    have hA := S6Judge.retryJudge_awaitChildren hd
    rw [← hA.scope, S6Judge.restartOut_awaitChildren_eq]
    obtain ⟨hT, -⟩ := StartAgentRelease.awaitChildren_fields { s, effects := [], «at» := e.«at» } ti
      (s.tasks.getD ti default) false default (S6Judge.childrenNotice s ti reason) reason
    dsimp only
    rw [hT]
    try dsimp only
    refine ⟨fun j hne => Workflow.getD_set_ne hne, ?_⟩
    rw [Workflow.getD_set_self hA.index]
    exact ⟨rfl, rfl, rfl, Or.inr (Or.inr (Or.inr (Or.inr ⟨rfl, rfl⟩)))⟩
  all_goals simp [entersOrHolds] at hj

/-! ## G3: a fresh retry is never lost -/

theorem heldStartIn_fresh (gen : Int64) (task : String) (place : Int64) :
    ∀ (l : List AgentWaiter) (acc : Core.Time × Owe × Bool), (heldStartIn gen task place l acc).2.2 = true →
      acc.2.2 = true ∨ ∃ w ∈ l, w.generation = gen ∧ w.task = task ∧ w.place = place ∧ w.episode ≠ 0 ∧
        w.start.fresh = true
  | [], _, h => Or.inl h
  | w :: ws, acc, h => by
    unfold heldStartIn at h
    rcases heldStartIn_fresh gen task place ws _ h with h | ⟨x, hx, hxs⟩
    · split at h
      · rename_i hc
        simp only [Bool.and_eq_true, beq_iff_eq] at hc
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at h
        exact Or.inr ⟨w, List.mem_cons_self, hc.1.1, hc.1.2, hc.2, h.1, h.2⟩
      · exact Or.inl h
    · exact Or.inr ⟨x, List.mem_cons_of_mem _ hx, hxs⟩

/-- A retry's entry of a step that owes no start (`Entry`), or its hold of the start for the children: the task held,
at its retro or for its children (`holdsStart`, `awaitChildren`), or the step is the owner's acceptance or a merge,
which the entry takes or finds in the issue's base. -/
abbrev EntryOwesNoStart (s : State) (r : Retry) (out : State) : Prop :=
  (out.tasks.getD (retryScope s r) default).state = TaskHeldForChildren ∨
    (out.tasks.getD (retryScope s r) default).state = TaskAwaitingChildren ∨
    (stepAt (s.tasks.getD (retryScope s r) default) (s.tasks.getD (retryScope s r) default).«at»).1.phase =
      Accepting ∨
    (stepAt (s.tasks.getD (retryScope s r) default) (s.tasks.getD (retryScope s r) default).«at»).1.phase = Merging

/-- G3 over a step function: a fresh retry nothing refuses
reaches the start of the task it retries: it re-sends or owes that step's entry fresh, holds its start fresh, or owes
the start of the step it enters fresh, each an `owe_entry`, an `await_agent` or an `owe_task` whose owe is fresh; or it
changes nothing because that start is held fresh already; or it enters a step no run of it has entered
or holds the start for the open children of the issue (`entersOrHolds`), whose outcome, over tasks
of distinct ids, holds the task or is the owner's acceptance or a merge (`EntryOwesNoStart`). -/
def FreshRetryReachesStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Retry), r.fresh = true →
    (∀ f ∈ (stepFn s (NewRetry t r)).2, f.kind ≠ EffectRefuse) →
    (∃ f ∈ (stepFn s (NewRetry t r)).2,
      (f.kind = EffectOweEntry ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask) ∧ f.owe.fresh = true ∧
      f.owe.task = (s.tasks.getD (retryScope s r) default).id) ∨
    ((stepFn s (NewRetry t r)) = (s, []) ∧ ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.start.fresh = true ∧
      w.task = (s.tasks.getD (retryScope s r) default).id) ∨
    (entersOrHolds (retryJudge s t r) = true ∧
      ((s.tasks.map (·.id)).Nodup → EntryOwesNoStart s r (stepFn s (NewRetry t r)).1))

/-- A retry that does nothing, asked fresh, finds its task's start held fresh already. -/
theorem retryJudge_nothing {s : State} {at_ : Core.Time} {r : Retry} (h : retryJudge s at_ r = .nothing)
    (hf : r.fresh = true) : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.start.fresh = true ∧
      w.task = (s.tasks.getD (retryScope s r) default).id := by
  unfold retryJudge at h
  dsimp only at h
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · exact absurd h (by simp)
  split at h
  · split at h
    · rename_i hc
      simp only [hf, Bool.not_true, Bool.false_or] at hc
      unfold heldStart at hc
      rcases heldStartIn_fresh _ _ _ _ _ hc with h0 | ⟨w, hw, -, htask, -, hep, hfr⟩
      · exact absurd h0 (by simp)
      · exact ⟨w, hw, hep, hfr, htask⟩
    · exact absurd h (by simp)
  repeat' (split at h)
  all_goals exact absurd h (by simp)

/-- No retry stops: only a lost worker has a bound. -/
theorem retryJudge_ne_stopped (s : State) (at_ : Core.Time) (r : Retry) (o : Owe) (p : LostWorker) (l : Int64) :
    retryJudge s at_ r ≠ .stopped o p l := by
  intro h
  unfold retryJudge at h
  dsimp only at h
  repeat' (split at h)
  all_goals exact absurd h (by simp)

theorem by_prop_of {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : P → Q → G) (hr : ¬ P → R → G) : G :=
  (Classical.em P).elim (fun p => hq p (h1 p)) (fun p => hr p (h2 p))

theorem by_bool_of {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : b = true → Q → G)
    (hr : b = false → R → G) : G := by
  cases hb : b
  · exact hr hb (h2 hb)
  · exact hq hb (h1 hb)

/-- What a fresh entry (`Entry`, its start fresh) emits or writes: the start of its task owed or held for its busy agent,
fresh; or the task held at its retro or for its children; or the step is the owner's acceptance or a merge. -/
theorem entry_reaches {B : Stepping} {i : Nat} {T' : Task} {reason : String} {s' : State} {effs : List Effect}
    (h : Entry B i T' false default reason default [] s' effs true) (hi : i < B.s.tasks.length) :
    (∃ f ∈ effs, (f.kind = EffectOweEntry ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask) ∧
        f.owe.fresh = true ∧ f.owe.task = T'.id) ∨
      ((s'.tasks.getD i default).state = TaskHeldForChildren ∨
        (s'.tasks.getD i default).state = TaskAwaitingChildren ∨
        (stepAt T' T'.«at»).1.phase = Accepting ∨ (stepAt T' T'.«at»).1.phase = Merging) := by
  have hw : ∀ X : Task, (B.s.tasks.set i X).getD i default = X := fun X => Workflow.getD_set_self hi
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks ∧ effs = pre ++ stamped last suf :=
    fun ho => ⟨by rw [ho.1], ho.2⟩
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' (default : Notice).phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact Or.inr (Or.inr (Or.inr (Or.inl ha)))
      · refine by_prop_of (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun _ ho => ?_) (fun _ hr => ?_)
        · left
          rw [(hout ho).2]
          exact ⟨_, List.mem_append_left _ (List.mem_append_left _ (List.mem_append_right _ List.mem_cons_self)),
            Or.inr (Or.inl rfl), rfl, rfl⟩
        · obtain ⟨i5, i6, i7⟩ := hr
          refine by_bool_of i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ht _ => ?_) (fun _ hr => ?_)
          · right; right; right; right
            simp only [Bool.and_eq_true, beq_iff_eq] at ht
            exact ht.1
          · obtain ⟨j6, j7⟩ := hr
            refine by_bool_of j6 j7 (fun hm _ => ?_) (fun _ ho => ?_)
            · right; right; right; right
              simp only [Bool.and_eq_true, beq_iff_eq] at hm
              exact hm.1.1
            · left
              rw [(hout ho).2]
              exact ⟨_, List.mem_append_left _ (List.mem_append_left _ (List.mem_append_left _
                (List.mem_append_right _ List.mem_cons_self))), Or.inr (Or.inr rfl), rfl, rfl⟩
    · right; right; left
      rw [(hout (h2 hh hc)).1]
      exact (congrArg Task.state (hw _)).trans rfl
  · right; left
    rw [(hout (h1 hh)).1]
    exact (congrArg Task.state (hw _)).trans rfl

/-- G3: the copy meets `FreshRetryReachesStart`. -/
theorem fresh_retry_reaches_start : FreshRetryReachesStart step := by
  intro s t r hf hn
  have hn' : ∀ f ∈ (retry s t r).2, f.kind ≠ EffectRefuse := by
    rw [step_retry_eq s (e := NewRetry t r) rfl] at hn
    exact hn
  rw [step_retry_eq s (e := NewRetry t r) rfl]
  show (∃ f ∈ (retry s t r).2, _) ∨ (retry s t r = (s, []) ∧ _) ∨
    (entersOrHolds (retryJudge s t r) = true ∧ ((s.tasks.map (·.id)).Nodup → EntryOwesNoStart s r (retry s t r).1))
  unfold retry at hn' ⊢
  generalize hj : retryJudge s t r = j at hn' ⊢
  cases j with
  | refused status code words =>
    exact (hn' _ (List.mem_singleton_self _) rfl).elim
  | nothing => exact Or.inr (Or.inl ⟨rfl, retryJudge_nothing hj hf⟩)
  | rehold ti start since =>
    have hr := S6Judge.retryJudge_rehold hj
    left
    unfold restartOut
    dsimp only
    rw [waitAgent_eq]
    dsimp only
    refine ⟨_, List.mem_append_right _ (List.mem_cons_self), Or.inr (Or.inl rfl), hr.fresh, ?_⟩
    show (s.tasks.getD ti default).id = _
    rw [hr.scope]
  | reowe o lost =>
    have ho := S6Judge.retryJudge_owes (Or.inl hj)
    left
    obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } lost
    rw [S6Judge.restartOut_reowe_eq, hk, owe_eq]
    refine ⟨_, List.mem_cons_self, Or.inl rfl, ho.2.2.1.trans hf, ho.2.2.2.2⟩
  | resend o =>
    have ho := S6Judge.retryJudge_owes (lost := none) (Or.inr hj)
    left
    rw [restartOut, emit_eq]
    exact ⟨_, List.mem_singleton_self _, Or.inl rfl, ho.2.2.1.trans hf, ho.2.2.2.2⟩
  | enter ti fresh reason =>
    have hE := S6Judge.retryJudge_enter hj
    have hfr : fresh = true := hE.asked.trans hf
    have hsc := hE.scope
    subst hsc
    subst hfr
    by_cases hN : (s.tasks.map (·.id)).Nodup
    · have hidx : (taskIndex s.tasks (s.tasks.getD (retryScope s r) default).id).1 = retryScope s r := by
        rw [C5Frames.taskIndex_nodup hN hE.index]
      obtain ⟨-, -, -, hEn⟩ := enters (B := { s, effects := [], «at» := t }) (i := retryScope s r)
        (T' := ({ s, effects := [], «at» := t } : Stepping).s.tasks.getD (retryScope s r) default) rfl hidx
        hE.index false default reason default true
      rw [set_self_stepping { s, effects := [], «at» := t } hE.index] at hEn
      rw [S6Judge.restartOut_enter_eq]
      rcases entry_reaches hEn hE.index with hA | hB
      · exact Or.inl hA
      · exact Or.inr (Or.inr ⟨rfl, fun _ => hB⟩)
    · exact Or.inr (Or.inr ⟨rfl, fun h => absurd h hN⟩)
  | stopped o lost limit => exact absurd hj (retryJudge_ne_stopped s t r o lost limit)
  | awaitChildren ti reason =>
    have hA := S6Judge.retryJudge_awaitChildren hj
    refine Or.inr (Or.inr ⟨rfl, fun _ => Or.inr (Or.inl ?_)⟩)
    rw [← hA.scope, S6Judge.restartOut_awaitChildren_eq]
    obtain ⟨hT, -⟩ := StartAgentRelease.awaitChildren_fields { s, effects := [], «at» := t } ti
      (s.tasks.getD ti default) false default (S6Judge.childrenNotice s ti reason) reason
    dsimp only
    rw [hT]
    exact (congrArg Task.state (Workflow.getD_set_self hA.index)).trans rfl

/-- G3, kept: a held start the step keeps as it was keeps its Fresh, so with `held_starts_kept` a start held fresh
stays fresh until a step ends it (`Moot`, or `Close` started, whose release owes it fresh: `enterReady`'s `fresh`). -/
theorem heldAs_fresh {effs : List Effect} {x w : AgentWaiter} (h : HeldAs effs x w) : x.start.fresh = w.start.fresh := by
  rcases h with rfl | ⟨h, -⟩
  · rfl
  · rw [h]

/-- G3 over every step: a held start whose start is fresh is, after any step of the copy, held fresh still, or ended
among the step's effects. -/
theorem fresh_held_start_kept (s : State) (e : Event) (w : AgentWaiter) (hw : w ∈ s.agentWaiters)
    (hep : w.episode ≠ 0) (hf : w.start.fresh = true) :
    (∃ x ∈ (step s e).1.agentWaiters, x.episode = w.episode ∧ x.start.fresh = true) ∨
      ∃ f ∈ (step s e).2, EndsStart f s.issue w := by
  by_cases hk : ∃ x ∈ (step s e).1.agentWaiters, HeldAs (step s e).2 x w
  · obtain ⟨x, hx, hxw⟩ := hk
    exact Or.inl ⟨x, hx, hxw.keys.2.2.2, (heldAs_fresh hxw).trans hf⟩
  · exact Or.inr (held_starts_kept s e w hw hep fun x hx hxw => hk ⟨x, hx, hxw⟩)

/-! ## G4: a failed claim's task always has an owner told -/

/-- The point the core keeps of the end of `w`'s session at `t`, at its claim's run `run` (`workerLostJudge`). -/
def lostPoint (t : Core.Time) (w : WorkerLost) (run : Run) : LostWorker :=
  { claim := w.claim, task := run.task, place := run.place, entry := run.entry, «at» := t, n := 1 }

/-- Whether the end of `w`'s session at `t` reaches its bound at `run` (`workerLostJudge`): its limit is set, and the
points the state keeps of that claim's run, whenever each fell, this one counted, reach it. -/
def lostAtBound (s : State) (t : Core.Time) (w : WorkerLost) (run : Run) : Bool :=
  w.limit > 0 && lostAtRun s (lostPoint t w run) + 1 ≥ w.limit

/-- The entry `workerLostJudge` owes again, or names in its stop, for `w` at its claim's run `run`. -/
def lostOwe (s : State) (w : WorkerLost) (run : Run) : Owe :=
  { (default : Owe) with
    claim := w.claim, role := w.role, task := run.task, place := run.place,
    phase := (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.phase,
    entry := run.entry, movedBack := run.movedBack }

/-- G4 over a step function (the rule row "a task owed to a desired worker with no
running session"): where the session of the claim whose latest run of a role is the entry a task's step stands on
ended with none running, and the task runs free at that step, the step leaves that entry owed to the claim, and where
the core did not owe it, opens its step obligation, owned by the issue's owner (the architect); where the core did not
owe it, the end reaches no bound (`lostAtBound`; `LostWorkerStopped` states the end at the bound). -/
def LostWorkerOwed (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (w : WorkerLost) (run : Run), lostRun s w = some run → s.lingers = false →
    s.outOfWorkflow = false → w.claim ≠ "" → run.entry ≠ 0 →
    (entryRun s.runs run.task run.place w.role).1.entry = run.entry → freeTaskAt s.tasks run.task run.place = true →
    (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).2 = true →
    (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.role = w.role →
    (owes s.owed w.claim run = true ∨ lostAtBound s t w run = false) →
    owes (stepFn s (NewWorkerLost t w)).1.owed w.claim run = true ∧
    (owes s.owed w.claim run = false → ∃ f ∈ (stepFn s (NewWorkerLost t w)).2,
      f.kind = EffectOpen ∧ f.open.kind = ObligationStep ∧ f.open.owner = s.owner)

/-- G4 at the bound: where the lost worker's entry would be owed again, but its ends at that claim's
run, this one counted, reach its limit (`lostAtBound`), the step owes nothing new, tells the issue's
owner (the architect) in its one effect that the restarts stopped, naming the entry and the bound, and keeps the end's
point. -/
def LostWorkerStopped (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (w : WorkerLost) (run : Run), lostRun s w = some run → s.lingers = false →
    s.outOfWorkflow = false → w.claim ≠ "" → run.entry ≠ 0 →
    (entryRun s.runs run.task run.place w.role).1.entry = run.entry → freeTaskAt s.tasks run.task run.place = true →
    (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).2 = true →
    (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.role = w.role →
    owes s.owed w.claim run = false → lostAtBound s t w run = true →
    (stepFn s (NewWorkerLost t w)).1.owed = s.owed ∧
    (∃ f, (stepFn s (NewWorkerLost t w)).2 = [f] ∧ f.kind = EffectNotice ∧ f.notice.kind = NoticeRestartsStopped ∧
      f.notice.to = s.owner ∧ f.notice.why = restartsStoppedWords s.issue (lostOwe s w run) w.limit) ∧
    ∃ n, (stepFn s (NewWorkerLost t w)).1.lostWorkers = s.lostWorkers ++ [{ lostPoint t w run with n }]

/-- G4: the copy meets `LostWorkerOwed`. -/
theorem lost_worker_owed : LostWorkerOwed step := by
  intro s t w run hrun hl ho hc he hcur hfree hok hrole hbound
  rw [step_workerLost_eq s (e := NewWorkerLost t w) rfl]
  show owes (workerLost s t w).1.owed w.claim run = true ∧ (_ → ∃ f ∈ (workerLost s t w).2, _)
  cases hown : owes s.owed w.claim run
  · have hb : lostAtBound s t w run = false := by
      rcases hbound with h | h
      · rw [hown] at h; exact absurd h (by decide)
      · exact h
    have hcond : (run.entry == 0 || (entryRun s.runs run.task run.place w.role).1.entry != run.entry ||
        !freeTaskAt s.tasks run.task run.place || owes s.owed w.claim run ||
        !(stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).2 ||
        (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.role != w.role) = false := by
      simp only [List.getD_eq_getElem?_getD] at hok hrole
      simp [he, hcur, hfree, hown, hok, hrole]
    have h0 : (s.lingers || s.outOfWorkflow || w.claim == "") = false := by simp [hl, ho, hc]
    have hj : workerLostJudge s t w = .reowe (lostOwe s w run) (some (lostPoint t w run)) := by
      unfold workerLostJudge
      rw [if_neg (by rw [h0]; decide), hrun]
      dsimp only
      rw [if_neg (by rw [hcond]; decide)]
      split
      · rename_i hbd
        exact absurd (show lostAtBound s t w run = true from hbd) (by rw [hb]; decide)
      · rfl
    obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some (lostPoint t w run))
    unfold workerLost
    rw [hj, S6Judge.restartOut_reowe_eq, hk, owe_eq]
    refine ⟨?_, fun _ => ⟨_, List.mem_append_right _ (List.mem_cons_of_mem _ (List.mem_singleton_self _)), rfl, rfl,
      rfl⟩⟩
    rw [owes_eq_any, List.any_append]
    simp [lostOwe]
  · refine ⟨?_, fun h => absurd h (by simp)⟩
    unfold workerLost
    rcases S6Judge.workerLostJudge_shape s t w with hj | ⟨o, p, hj⟩ | ⟨o, p, l, hj⟩ <;> rw [hj]
    · exact hown
    · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
      rw [S6Judge.restartOut_reowe_eq, hk, owe_eq, owes_eq_any, List.any_append]
      rw [owes_eq_any] at hown
      simp [hown]
    · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
      rw [S6Judge.restartOut_stopped_eq, hk, emit_eq]
      exact hown

/-- G4 at the bound: the copy meets `LostWorkerStopped`. -/
theorem lost_worker_stopped : LostWorkerStopped step := by
  intro s t w run hrun hl ho hc he hcur hfree hok hrole hown hb
  rw [step_workerLost_eq s (e := NewWorkerLost t w) rfl]
  show (workerLost s t w).1.owed = s.owed ∧ (∃ f, (workerLost s t w).2 = [f] ∧ _) ∧
    ∃ n, (workerLost s t w).1.lostWorkers = _
  have hcond : (run.entry == 0 || (entryRun s.runs run.task run.place w.role).1.entry != run.entry ||
      !freeTaskAt s.tasks run.task run.place || owes s.owed w.claim run ||
      !(stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).2 ||
      (stepAt (s.tasks.getD (taskIndex s.tasks run.task).1 default) run.place).1.role != w.role) = false := by
    simp only [List.getD_eq_getElem?_getD] at hok hrole
    simp [he, hcur, hfree, hown, hok, hrole]
  have h0 : (s.lingers || s.outOfWorkflow || w.claim == "") = false := by simp [hl, ho, hc]
  have hj : workerLostJudge s t w = .stopped (lostOwe s w run) (lostPoint t w run) w.limit := by
    unfold workerLostJudge
    rw [if_neg (by rw [h0]; decide), hrun]
    dsimp only
    rw [if_neg (by rw [hcond]; decide)]
    split
    · rfl
    · rename_i hnb
      exact absurd hb hnb
  obtain ⟨n, hk⟩ := S6Judge.keepLost_some { s, effects := [], «at» := t } (lostPoint t w run)
  unfold workerLost
  rw [hj, S6Judge.restartOut_stopped_eq, hk, emit_eq]
  exact ⟨rfl, ⟨_, rfl, rfl, rfl, rfl, rfl⟩, n, rfl⟩

/-! ## G5: each return counts exactly once -/

/-- G5 over a step function: from a state of distinct task ids, an S6 event leaves each task's count of returns as it
was, or raises it by one exactly where it is a move back that ends that task's run failed and returned to a place. -/
def ReturnCountedOnce (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), S6Event e → (s.tasks.map (·.id)).Nodup → ∀ j, j < s.tasks.length →
    ((stepFn s e).1.tasks.getD j default).pass = (s.tasks.getD j default).pass ∨
    (e.kind = EventBackward ∧ ((stepFn s e).1.tasks.getD j default).pass = (s.tasks.getD j default).pass + 1 ∧
      ∃ f ∈ (stepFn s e).2, f.kind = EffectEndStep ∧ f.step.result = ResultFailed ∧ f.step.returnedTo ≠ 0 ∧
        f.step.task = (s.tasks.getD j default).id)

/-- G5: the copy meets `ReturnCountedOnce`. -/
theorem return_counted_once : ReturnCountedOnce step := by
  intro s e he hN j hj
  rcases he with he | he | he
  · rw [step_backward_eq s he]
    unfold backward
    split
    · exact Or.inl rfl
    · rename_i ti target hjd
      try dsimp only
      have hm := S6Judge.backwardJudge_applied hjd
      have hne : target ≠ 0 := by
        intro h0
        have hp := hm.pos
        rw [h0] at hp
        exact absurd hp (by decide)
      have hA := applyBackward_tasks s e.«at» ti target e.backward hN hm.index
      by_cases hij : ti = j
      · subst hij
        exact Or.inr ⟨he, hA.1, applyBackward_ends s e.«at» ti target e.backward hne⟩
      · exact Or.inl (congrArg Task.pass (hA.2 j hij))
  · by_cases hen : entersOrHolds (retryJudge s e.«at» e.retry) = true
    · obtain ⟨ho, hout⟩ := retry_entry_writes s e he hN hen
      by_cases hij : retryScope s e.retry = j
      · subst hij
        exact Or.inl hout.2.1
      · exact Or.inl (by rw [ho j hij])
    · rw [step_retry_eq s he, retry_tasks s e.«at» e.retry hN (by simpa using hen)]
      exact Or.inl rfl
  · rw [step_workerLost_eq s he, workerLost_tasks]
    exact Or.inl rfl

/-- info: 'Workflow.on_main_unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_main_unchanged
/-- info: 'Workflow.fresh_retry_reaches_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_retry_reaches_start
/-- info: 'Workflow.fresh_held_start_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_held_start_kept
/-- info: 'Workflow.lost_worker_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lost_worker_owed
/-- info: 'Workflow.lost_worker_stopped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lost_worker_stopped
/-- info: 'Workflow.retry_entry_writes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_entry_writes
/-- info: 'Workflow.return_counted_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_counted_once

end Workflow
