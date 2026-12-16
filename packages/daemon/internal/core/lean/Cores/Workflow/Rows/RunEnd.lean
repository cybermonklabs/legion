import Cores.Workflow.Rows.HeadFailedBranches
import Lean.Elab.Tactic.ElabTerm

/-!
# The runs a failed head ends, named whole

LEGION's decision of 22:33Z: at `head_failed` the core reads every open run of the task (`State.openRuns`, of
any entry and generation, entry 0 included) and ends each by name; the runs leave the open runs. `runEnd`
writes that end from the ruling's words: the run's task, place, role, claim, entry and generation, the result
failed, and the return to the target where the run stands at the task's place, to no step elsewhere.

`branches_ends` proves, for every arm of a current `head_failed`, that the step's `end_step`s are exactly the
ends of the task's open runs, in their order, and that the open runs left are the other tasks'. Its lemmas say
that nothing else the arms do (entering a task, returning inputs, marking a rerun fresh, emitting tells) adds an
`end_step` or touches the open runs (`Calm`).
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-! ## The words -/

/-- LEGION, 22:33Z: the end of the open run `r` of a task that stands at `place`: by name (task, place, role,
claim, entry, generation), failed, returning to `target` where the run is at `place`, else to no step. -/
def runEnd (place target : Int64) (r : OpenRun) : StepRecord :=
  { (default : StepRecord) with
    task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
    generation := r.generation, result := ResultFailed, returnedTo := if r.place = place then target else 0 }

/-- The records of the `end_step`s among `l`, in their order. -/
def endSteps (l : List Effect) : List StepRecord := (l.filter (fun e => e.kind = EffectEndStep)).map (·.step)

theorem runEndEffect_step (place target : Int64) (r : OpenRun) :
    (runEndEffect place target r).step = runEnd place target r := by
  unfold runEndEffect runEnd
  by_cases h : r.place = place <;> simp [h]

/-! ## What adds no `end_step` -/

/-- An `end_step`. -/
def isEnd (e : Effect) : Bool := e.kind == EffectEndStep

/-- `b` keeps `a`'s open runs, the defects that wait and whether the issue is out of the workflow, and holds as
many `end_step`s. -/
def Calm (a b : Stepping) : Prop :=
  b.s.openRuns = a.s.openRuns ∧ b.s.openDefects = a.s.openDefects ∧ b.s.outOfWorkflow = a.s.outOfWorkflow ∧
    count isEnd b = count isEnd a

theorem Calm.refl (a : Stepping) : Calm a a := ⟨rfl, rfl, rfl, rfl⟩

theorem Calm.trans {a b c : Stepping} (h1 : Calm a b) (h2 : Calm b c) : Calm a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.trans h1.2.2.2⟩

theorem Calm.emit {a b : Stepping} (e : Effect) (he : isEnd e = false) (h : Calm a b) :
    Calm a (Workflow.emit b e).2 :=
  ⟨h.1, h.2.1, h.2.2.1, by rw [count_emit]; simp only [isEnd] at he ⊢; simp [he]; exact h.2.2.2⟩

theorem Calm.upd {a b : Stepping} (s' : State) (h1 : s'.openRuns = b.s.openRuns)
    (h2 : s'.openDefects = b.s.openDefects) (h3 : s'.outOfWorkflow = b.s.outOfWorkflow) (h : Calm a b) :
    Calm a { b with s := s' } :=
  ⟨h1.trans h.1, h2.trans h.2.1, h3.trans h.2.2.1, h.2.2.2⟩

theorem Calm.ite {c : Prop} [Decidable c] {a A B : Stepping} (hA : Calm a A) (hB : Calm a B) :
    Calm a (if c then A else B) := by
  split
  · exact hA
  · exact hB

theorem calm_tellEnded {a b : Stepping} (n : Notice) (h : Calm a b) : Calm a (tellEnded b n) := by
  unfold tellEnded
  split
  · exact Calm.emit _ rfl h
  · exact h

theorem calm_owe {a b : Stepping} (o : Owe) (h : Calm a b) : Calm a (owe b EffectOweTask o) :=
  Calm.emit _ rfl (Calm.emit _ rfl h)

theorem calm_mootOwed {a b : Stepping} (m : Owed → Bool) (by_ : Core.Withdrawal) (h : Calm a b) :
    Calm a (mootOwed b m by_) := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => Calm a q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact Calm.emit _ rfl hq)

theorem calm_mootAgentTask {a b : Stepping} (task : String) (by_ : Core.Withdrawal) (h : Calm a b) :
    Calm a (mootAgentTask b task by_) := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => Calm a q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show Calm a (removeAgentWait (Workflow.emit q.1 _).2 q.2)
      exact Calm.emit _ rfl hq

theorem calm_waitAgent {a b : Stepping} (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (h : Calm a b) : Calm a (waitAgent b t step start since) := by
  have h1 := calm_mootAgentTask t.id Core.EntrySuperseded h
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  exact Calm.emit _ rfl (Calm.emit _ rfl h1)

theorem calm_forget {a b : Stepping} (task : String) (h : Calm a b) : Calm a (forgetRunningAgent b task) := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split
    · exact h
    · exact h

theorem calm_remember {a b : Stepping} (t : Task) (step : LineStep) (claim : String) (h : Calm a b) :
    Calm a (rememberRunningAgent b t step claim) := by
  unfold rememberRunningAgent
  split
  · exact h
  · exact h

theorem calm_rememberHeld {a b : Stepping} (task : String) (h : Calm a b) : Calm a (rememberHeldRetroAgent b task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact calm_remember _ _ _ h

open Lean Elab Tactic Meta in
/-- `Calm.upd` on a goal `Calm a { b with s := s' }` only: unification would otherwise read any stepping as an
update of itself (structure eta) and the peel would never end. -/
elab "calm_upd" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let b := tgt.getArg! 1
  unless tgt.isAppOfArity ``Calm 2 && b.isAppOfArity ``Stepping.mk 3 do
    throwError "calm_upd: the goal is not `Calm a` of a record update"
  evalTactic (← `(tactic| ((refine Calm.upd _ ?_ ?_ ?_ ?_); rfl; rfl; rfl)))

/-- Peels off a goal `Calm a (f …)` each function that keeps `Calm`, as `opens` does for `OpensAfter`. -/
macro "calm" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible refine Calm.ite ?_ ?_
    | (with_reducible refine Calm.emit _ ?_ ?_); rfl
    | calm_upd
    | with_reducible refine calm_tellEnded _ ?_
    | with_reducible refine calm_owe _ ?_
    | with_reducible refine calm_mootOwed _ _ ?_
    | with_reducible refine calm_mootAgentTask _ _ ?_
    | with_reducible refine calm_waitAgent _ _ _ _ ?_
    | with_reducible refine calm_remember _ _ _ ?_
    | with_reducible refine calm_rememberHeld _ ?_
    | dsimp only))

theorem calm_takeMerge {a b : Stepping} (t : Task) (step : LineStep) (claim : String) (ended : Notice)
    (h : Calm a b) : Calm a (takeMerge b t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  calm

theorem calm_awaitChildren {a b : Stepping} (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (h : Calm a b) : Calm a (awaitChildren b ti t mb c ended) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  calm

theorem calm_holdRetro {a b : Stepping} (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice)
    (h : Calm a b) : Calm a (holdRetro b ti t hold ended) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  calm

theorem calm_holdsStart {a b : Stepping} (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (h : Calm a b) : Calm a (holdsStart b t mb c ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact h
    | exact calm_holdRetro _ _ _ _ h
    | exact calm_awaitChildren _ _ _ _ _ h

theorem calm_enterReady {a b : Stepping} (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (h : Calm a b) :
    Calm a (enterReady b t step claim mb c reason ended fromAgent failed) := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  calm
  all_goals
    refine calm_takeMerge _ _ _ _ ?_
    calm

/-- Entering a task adds no `end_step` and keeps the open runs and the defects that wait. -/
theorem calm_enter {a b : Stepping} (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : Calm a b) : Calm a (enter b t mb c reason ended) := by
  have h1 := calm_holdsStart t mb c ended (calm_forget t.id h)
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent b t.id) t mb c ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  calm
  refine calm_enterReady _ _ _ _ _ _ _ _ _ ?_
  calm

/-! ## Through a return's tail and the inputs' returns -/

theorem calm_tells {a : Stepping} (tells : List Effect) (hq : Quiet tells) :
    ∀ x : Stepping, Calm a x → Calm a (Id.run (forIn tells x fun e r => pure (ForInStep.yield (Workflow.emit r e).2))) := by
  intro x hx
  refine forIn_inv_mem (β := Stepping) tells x _ (fun r => Calm a r) hx ?_
  intro e he r hr
  refine Calm.emit e ?_ hr
  rcases hq e he with h | h | h <;> simp [isEnd, h, EffectPost, EffectNotice, EffectTell, EffectEndStep]

theorem calm_rerunTail {a : Stepping} (E : Stepping) (owed : Nat) (id : String) (t : Task) (again : Bool)
    (tells : List Effect) (hq : Quiet tells) (h : Calm a E) : Calm a (rerunTail E owed id t again tells) := by
  have hQ : Quiet (tells ++ (rerunTells E.s t again).2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s t again e he
  unfold rerunTail tellsLoop
  refine calm_tells _ hQ _ ?_
  split
  · obtain ⟨ws, cw, hm⟩ := markFresh_eq E owed id
    rw [hm]
    exact ⟨h.1, h.2.1, h.2.2.1, (countP_oweFreshFrom isEnd (fun _ => rfl) _ _ _).trans h.2.2.2⟩
  · exact h

/-- `setAgentWaitFailure` writes only the agent waits. -/
theorem setAgentWaitFailure_eq (st : Stepping) (ep : Core.EffectID) (why : FailedInput) :
    ∃ ws, setAgentWaitFailure st ep why = { st with s.agentWaiters := ws } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rename_i r heq
    exact (forIn_inv (β := Option Stepping × Nat) _ _ _
      (fun q => ∀ r, q.1 = some r → ∃ ws, r = { st with s.agentWaiters := ws })
      (fun r h => by cases h)
      (fun w q _ r hr => by
        revert hr
        split
        · intro hr
          simp only [ForInStep.val, Option.some.injEq] at hr
          subst hr
          exact ⟨_, rfl⟩
        · intro hr
          simp [ForInStep.val] at hr)) r heq
  · exact ⟨st.s.agentWaiters, rfl⟩

theorem calm_inputTail {a : Stepping} (st : Stepping) (id : String) (input : Task) (tells : List Effect)
    (why : FailedInput) (carried : Handoff) (reason : String) (hq : Quiet tells) (h : Calm a st) :
    Calm a (inputTail st id input tells why carried reason) := by
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let st2 := enter st1 input true carried reason default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id why }
  have h2 : Calm a st2 := calm_enter _ _ _ _ _ h
  have h3 : Calm a st3 :=
    ⟨h2.1, h2.2.1, h2.2.2.1, (countP_oweFailedFrom isEnd (fun _ _ => rfl) _ _ _ _).trans h2.2.2.2⟩
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hloop : ∀ L : List Effect, Calm a (Id.run (forIn L st3 f)) := by
    intro L
    refine forIn_inv (β := Stepping) L st3 f (fun r => Calm a r) h3 ?_
    intro e r hr
    simp only [f]
    split
    · split
      · obtain ⟨ws, hws⟩ := setAgentWaitFailure_eq r e.id why
        show Calm a (setAgentWaitFailure r e.id why)
        rw [hws]
        exact hr
      · exact hr
    · exact hr
  have hout : inputTail st id input tells why carried reason =
      Id.run (forIn tells (Id.run (forIn (st3.effects.drop st1.effects.length).reverse st3 f))
        fun e r => pure (ForInStep.yield (Workflow.emit r e).2)) := by
    simp only [inputTail, Id.run_bind, id_pure, id_run, id_bind]
    rfl
  rw [hout]
  exact calm_tells tells hq _ (hloop _)

theorem calm_returnInput {a : Stepping} (st : Stepping) (id : String) (place : Int64) (why : FailedInput)
    (counts : Bool) (carried : Handoff) (reason : String) (h : Calm a st) :
    Calm a (returnInput st id place why counts carried reason) := by
  rw [returnInput_eq]
  refine calm_inputTail _ _ _ _ _ _ _ ?_ h
  split
  · exact countRound_tells _ _ _ _
  · intro e he; cases he

theorem calm_returnInputs {a : Stepping} (st : Stepping) (ids : List String) (base : FailedInput) (round : Bool)
    (carried : Handoff) (reason : String) (h : Calm a st) : Calm a (returnInputs st ids base round carried reason) := by
  unfold returnInputs
  simp only [Id.run_bind, id_run]
  refine forIn_inv (β := Stepping) ids st _ (fun r => Calm a r) h ?_
  intro x r hr
  split
  · exact hr
  · exact calm_returnInput _ _ _ _ _ _ _ hr

/-! ## Every arm -/

theorem endSteps_append (l m : List Effect) : endSteps (l ++ m) = endSteps l ++ endSteps m := by
  simp [endSteps, List.filter_append]

/-- Where `M` holds no `end_step`, ending the open runs of `id` leaves exactly their ends as the `end_step`s. -/
theorem endSteps_endOpenRuns (M : Stepping) (id : String) (place target : Int64) (h0 : count isEnd M = 0) :
    endSteps (endOpenRuns M id place target).effects =
      (M.s.openRuns.filter (fun r => r.task = id)).map (runEnd place target) := by
  obtain ⟨-, -, l, h3, h4, h5⟩ := endOpenRuns_spec M id place target
  have hM : endSteps M.effects = [] := by
    unfold endSteps
    rw [List.map_eq_nil_iff, List.filter_eq_nil_iff]
    intro e he hk
    have := List.countP_eq_zero.mp h0 e he
    simp [isEnd] at this
    exact this (by simpa using hk)
  have hl : endSteps l = l.map (·.step) := by
    unfold endSteps
    rw [List.filter_eq_self.mpr (fun e he => by simpa using h5 e he)]
  rw [h3, endSteps_append, hM, hl, h4, List.nil_append]
  have hf : M.s.openRuns.filter (fun r => r.task == id) = M.s.openRuns.filter (fun r => r.task = id) :=
    List.filter_congr (fun r _ => Bool.eq_iff_iff.mpr (by simp [beq_iff_eq]))
  rw [hf]
  apply List.map_congr_left
  intro r _
  exact runEndEffect_step place target r

/-- The common start of a current `head_failed` adds no `end_step`. -/
theorem prefix_calm (s : State) (at_ : Core.Time) (T : Task) :
    count isEnd (prefixOf s at_ T) = 0 := by
  have h1 := count_forget isEnd (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
    Core.EntrySuperseded) T.id
  have h2 := count_mootOwed isEnd (fun e h => by simp [isEnd, h, EffectMoot, EffectEndStep])
    { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id) Core.EntrySuperseded
  rw [h1, h2]
  rfl

/-- The target an arm's run ends return to: the first implementation step for a task that implements, no
step otherwise. -/
abbrev armTarget (T : Task) : Int64 := if implements T = true then (returnPlace T 0).1 else 0

/-- Every arm of a current `head_failed` ends with the end of the task's open runs, after a stepping that keeps
the open runs and holds no `end_step`. -/
theorem branches_shape (s : State) (at_ : Core.Time) (hf : HeadFailed) :
    ∃ M : Stepping, branches s at_ hf =
        ((endOpenRuns M (named s hf).id (named s hf).«at» (armTarget (named s hf))).s,
          (endOpenRuns M (named s hf).id (named s hf).«at» (armTarget (named s hf))).effects) ∧
      M.s.openRuns = s.openRuns ∧ M.s.outOfWorkflow = s.outOfWorkflow ∧ count isEnd M = 0 := by
  have hP0 := prefix_calm s at_ (named s hf)
  obtain ⟨-, hPo, hPw⟩ := prefix_open s at_ (named s hf)
  generalize hTdef : named s hf = T at hP0 hPo hPw ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  have hcalm : ∀ M : Stepping, Calm P M →
      M.s.openRuns = s.openRuns ∧ M.s.outOfWorkflow = s.outOfWorkflow ∧ count isEnd M = 0 :=
    fun M hc => ⟨hc.1.trans hPo, hc.2.2.1.trans hPw, hc.2.2.2.trans hP0⟩
  let why := headFailedWords s.issue T.id hf
  by_cases himp : implements T = true
  · let target := (returnPlace T 0).1
    let again := target == T.«at»
    let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
                              reruns := if again = true then T.reruns + 1 else 0, lastReturn := returnOf hf }
    let ct := countRound P.s T1 (ownPull T) T.«at»
    let E := enter { P with s.tasks := putTask P.s.tasks ti ct.1 } ct.1 true default why default
    let L := rerunTail E P.effects.length T.id ct.1 again ct.2
    refine ⟨L, ?_, hcalm L (calm_rerunTail _ _ _ _ _ _ (countRound_tells _ _ _ _)
      (calm_enter _ _ _ _ _ (Calm.upd _ rfl rfl rfl (Calm.refl P))))⟩
    have ht : armTarget T = target := ite_eq_left himp
    rw [ht]
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    exact implCode_eq P ti ct.1 ct.2 again T.id why T.«at» target
  · have himp' : implements T = false := by simpa using himp
    have ht : armTarget T = 0 := by simp only [armTarget, himp', Bool.false_eq_true, ↓reduceIte]
    rw [ht]
    by_cases hallb : ((implementationInputs s.tasks T).all fun id => onMain (taskOf s.tasks id).1) = true
    · let d : Defect := { task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf }
      let P1 := recordDefect P d
      let cancelled := { T with state := TaskCancelled, wait := "", passedHead := "",
                                joinedHead := "", joinedInputs := [] }
      let ce : Effect := { (default : Effect) with kind := EffectCancelTask, defect := d }
      let P2 := (emit { P1 with s.tasks := putTask P1.s.tasks ti cancelled } ce).2
      refine ⟨P2, ?_, ?_, ?_, ?_⟩
      · unfold branches
        simp only [hTti, htidef, himp', hallb, Bool.false_eq_true, ↓reduceIte]
        rfl
      · show (recordDefect P d).s.openRuns = s.openRuns
        rw [recordDefect_openRuns]
        exact hPo
      · show (recordDefect P d).s.outOfWorkflow = s.outOfWorkflow
        rw [recordDefect_outOfWorkflow]
        exact hPw
      · show count isEnd (emit _ ce).2 = 0
        rw [count_emit]
        show count isEnd (recordDefect P d) + _ = 0
        rw [recordDefect_count, hP0]
        simp [isEnd, ce, EffectCancelTask, EffectRecordDefect, EffectEndStep]
    · have hallf : ((implementationInputs s.tasks T).all fun id => onMain (taskOf s.tasks id).1) = false := by
        simpa using hallb
      let waiting := { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [],
                              lastReturn := returnOf hf }
      let X : Stepping := { P with s.tasks := putTask P.s.tasks ti waiting }
      let RI := returnInputs X (implementationInputs s.tasks T)
        { (default : FailedInput) with task := T.id, place := T.«at» } true default why
      refine ⟨RI, ?_, hcalm RI (calm_returnInputs _ _ _ _ _ _ (Calm.upd _ rfl rfl rfl (Calm.refl P)))⟩
      unfold branches
      simp only [hTti, htidef, himp', hallf, Bool.false_eq_true, ↓reduceIte]
      rfl

/-- In every arm of a current `head_failed`, the step's `end_step`s are exactly the ends of the task's open runs,
in their order (LEGION, 22:33Z), the open runs left are the other tasks', and whether the issue is out of the
workflow is kept. -/
theorem branches_ends (s : State) (at_ : Core.Time) (hf : HeadFailed) :
    let out := branches s at_ hf
    let T := named s hf
    endSteps out.2 = (s.openRuns.filter (fun r => r.task = T.id)).map (runEnd T.«at» (armTarget T)) ∧
      out.1.openRuns = s.openRuns.filter (fun r => r.task ≠ T.id) ∧ out.1.outOfWorkflow = s.outOfWorkflow := by
  obtain ⟨M, hout, hMo, hMw, h0⟩ := branches_shape s at_ hf
  simp only []
  rw [hout]
  refine ⟨?_, ?_, ?_⟩
  · show endSteps (endOpenRuns M _ _ _).effects = _
    rw [endSteps_endOpenRuns M _ _ _ h0, hMo]
  · show (endOpenRuns M _ _ _).s.openRuns = _
    rw [(endOpenRuns_spec M _ _ _).2.1, hMo]
    exact List.filter_congr (fun r _ => Bool.eq_iff_iff.mpr (by simp [bne_iff_ne]))
  · show (endOpenRuns M _ _ _).s.outOfWorkflow = _
    have h := (endOpenRuns_spec M (named s hf).id (named s hf).«at» (armTarget (named s hf))).1
    unfold SameBut at h
    have h' := congrArg State.outOfWorkflow h
    exact h'.trans hMw

end Workflow.Rows.HeadFailed
