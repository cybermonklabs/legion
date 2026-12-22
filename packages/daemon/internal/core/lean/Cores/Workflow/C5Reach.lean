import Cores.Workflow.C5Frames
import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.Rows.Return

/-! # C5Reach: what rule 17 does with a taken report, with the task it moves

`ProofsBase.Reach` admits a move of any task. `ReachAt` is the same set of steppings with the move
fixed to the report's own task (`Case.index s r`) and a failing report's return to the report's own
`returnTo`, each applied to a stepping `Pre` reaches, which moves no task. `report_takenAt` shows a
taken report's output is a `ReachAt` stepping, settled. `Pre.places` shows a `Pre` stepping keeps
every task's id, place and line, so a move stands where the input's own task stands.
-/

namespace Workflow

open Lean Meta in
/-- A `match` with one alternative on a pair, as the alternative of the pair's projections; on a pair whose second
component is a pair, matched as `(a, b, c)`, as the alternative of the three projections. -/
simproc_decl pairMatch (_) := fun e => do
  let some app ← matchMatcherApp? e | return .continue
  unless app.alts.size == 1 && app.discrs.size == 1 do return .continue
  let d := app.discrs[0]!
  let ty ← whnf (← inferType d)
  unless ty.isAppOfArity ``Prod 2 do return .continue
  let n := app.altNumParams[0]!
  let nested := (← whnf ty.appArg!).isAppOfArity ``Prod 2
  let args : Array Expr :=
    if n == 2 then #[.proj ``Prod 0 d, .proj ``Prod 1 d]
    else if n == 3 && nested then #[.proj ``Prod 0 d, .proj ``Prod 0 (.proj ``Prod 1 d), .proj ``Prod 1 (.proj ``Prod 1 d)]
    else #[]
  if args.isEmpty then return .continue
  let body := app.alts[0]!.beta args
  return .visit { expr := mkAppN body app.remaining }

/-- Unfold one function and normalize its body for `ok_step`. -/
macro "ok_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, $ls,*]))

end Workflow

namespace Workflow.C5Reach

/-- What rule 17 does with a taken report before it moves a task. -/
inductive Pre (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | base {st : Stepping} (row : Row) : st = takenWith s t r row → Pre s t r st
  | keep {st : Stepping} (ti : Nat) (kept : List Attestation) : Pre s t r st →
      Pre s t r (keepAttestations st ti r kept)
  | merger {st : Stepping} (entry : Run) : Pre s t r st →
      Pre s t r (mergerCompleted { st with s.mergerOwed := false } r entry)
  | plain {st : Stepping} (f : Effect) : Quiet f → Pre s t r st → Pre s t r (emit st f).2
  | rows {st : Stepping} (rows : List Row) : Pre s t r st → Pre s t r { st with s.rows := rows }
  | lateReview {st : Stepping} (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) : Pre s t r st →
      Pre s t r (tellLateReview st ti entry c row)
  | pullRequest {st : Stepping} (T : Task) (row : Row) (pr : PullRequest) : Pre s t r st →
      Pre s t r (tellPullRequestAtAnotherHead st T row pr r.gitHubUnread)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : Pre s t r a → Pre s t r b → Pre s t r (if p then a else b)

/-- What rule 17 does with a taken report: at most one move, of the report's own task. -/
inductive ReachAt (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : Pre s t r st → ReachAt s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : Pre s t r st →
      ReachAt s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      Pre s t r st → ReachAt s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : Pre s t r st → ReachAt s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → ReachAt s t r st → ReachAt s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : ReachAt s t r a → ReachAt s t r b →
      ReachAt s t r (if p then a else b)

/-- The output of a taken report: some stepping `ReachAt` reaches, after the attestations settle. -/
def FinishesAt (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, ReachAt s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesAt_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : FinishesAt s t r a.run) (hb : FinishesAt s t r b.run) :
    FinishesAt s t r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem finishesAt_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAt s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem finishesAt_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAt s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem Pre.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row) : Pre s t r st := Pre.base row h

theorem Pre.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : Pre s t r st)
    (hq : Quiet f) : Pre s t r (emit st f).2 := Pre.plain f hq h

theorem ReachAt.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : ReachAt s t r st) (hq : Quiet f) : ReachAt s t r (emit st f).2 := ReachAt.plain f hq h

open Lean Elab Tactic Meta in
/-- One step of `ReachAt` or `Pre` by the head of the stepping the goal names. -/
elab "reach_at_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.Pre
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine Pre.plain' (f := $f) ?_ (quiet_of rfl))
    else `(tactic| refine ReachAt.plain' (f := $f) ?_ (quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply Pre.ite)
    | some ``ite, false => `(tactic| apply ReachAt.ite)
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply ReachAt.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply ReachAt.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply ReachAt.settleRound)
    | _, false => `(tactic| apply ReachAt.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply Pre.rows)
    | _, true => throwError "reach_at_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

/-! The tactics the proofs below run come first: a command that defines a tactic waits until every proof before
it is done. They name lemmas proved below, so they read them where they run (`hygiene false`). -/

set_option hygiene false in
/-- Closes a `WaitOK` goal of a task the step helpers write. -/
macro "waitok" : tactic => `(tactic| first
  | assumption
  | exact WaitOK.of_state (by dsimp only; decide)
  | exact WaitOK.of_wait (by dsimp only; decide)
  | exact WaitOK.fields (by assumption) rfl rfl rfl rfl
  | exact WaitOK.fields (Waits.getD (by assumption) _) rfl rfl rfl rfl
  | exact WaitOK.of_state (by dsimp only; exact doneState_ne _ _)
  | exact WaitOK.of_wait (by dsimp only; decide)
  | exact Waits.getD (by assumption) _)

set_option hygiene false in
/-- Closes a `Waits` goal on a list built from a `Waits` list by the step helpers. -/
macro "waits_close" : tactic => `(tactic| (
  (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, forget_tasks, remember_tasks,
    rememberHeld_tasks, mootAgentTask_tasks', putTask])
  repeat (first
    | assumption
    | (apply Waits.set (by assumption); waitok)
    | (apply Waits.set; waitok))))

set_option hygiene false in
/-- The id of a task written from `l`'s at `i`. -/
macro "id_same" : tactic => `(tactic| rfl)

-- The second unfolding of `report` carries the first's facts into a longer term; it needs the room.
set_option maxHeartbeats 1000000 in
/-- `report_takenAt` where the report is of the task's current run. -/
theorem report_takenAt_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    FinishesAt s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (with_reducible apply finishesAt_ite)
  all_goals first | with_reducible apply finishesAt_settle | with_reducible apply finishesAt_settle'
  all_goals repeat' reach_at_step
  all_goals (apply Pre.base'; rfl)

set_option maxHeartbeats 1000000 in
/-- `report_takenAt` where the report is not of the task's current run. -/
theorem report_takenAt_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesAt s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (with_reducible apply finishesAt_ite)
  all_goals first | with_reducible apply finishesAt_settle | with_reducible apply finishesAt_settle'
  all_goals repeat' reach_at_step
  all_goals (apply Pre.base'; rfl)

/-- `report_taken`, with the task each move moves: a taken report's output is a `ReachAt` stepping,
settled. Its two cases are separate lemmas, so they elaborate in parallel. -/
theorem report_takenAt {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : FinishesAt s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_takenAt_current h hC
  · exact report_takenAt_left h hC

/-! ## A `Pre` stepping moves no task -/

/-- Each task's id, place, line, state and wait. -/
def Places (l : List Task) : List (String × Int64 × List LineStep × TaskState × String) :=
  l.map fun t => (t.id, t.«at», t.line, t.state, t.wait)

theorem forIn_keep {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem places_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id ∧
    (l.getD i default).«at» = x.«at» ∧ (l.getD i default).line = x.line ∧ (l.getD i default).state = x.state ∧
      (l.getD i default).wait = x.wait) : Places (l.set i x) = Places l := by
  unfold Places
  rw [List.map_set]
  conv => rhs; rw [← C5Frames.set_getD_self l i, List.map_set]
  rw [h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2]

/-- What a `Pre` stepping keeps of the input: each task's id, place, line, state and wait, and the plan's
settings. -/
def Kept (s : State) (st : Stepping) : Prop :=
  Places st.s.tasks = Places s.tasks ∧ st.s.attests = s.attests ∧ st.s.lingers = s.lingers

theorem keepAttestations_kept {s : State} {st : Stepping} (h : Kept s st) (ti : Nat) (r : Report)
    (kept : List Attestation) : Kept s (keepAttestations st ti r kept) := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : Kept s X := by
    rw [← hX]
    exact forIn_keep (Kept s) h fun _ _ b hb => hb
  split
  · exact hX'
  · refine ⟨?_, hX'.2⟩
    show Places (X.s.tasks.set ti _) = _
    rw [places_set, hX'.1]
    refine forIn_keep (fun x : Task => (X.s.tasks.getD ti default).id = x.id ∧
      (X.s.tasks.getD ti default).«at» = x.«at» ∧ (X.s.tasks.getD ti default).line = x.line ∧
      (X.s.tasks.getD ti default).state = x.state ∧ (X.s.tasks.getD ti default).wait = x.wait)
      ⟨rfl, rfl, rfl, rfl, rfl⟩ ?_
    intro _ _ b hb
    split
    · exact hb
    · exact hb

theorem tellLateReview_kept {s : State} {st : Stepping} (h : Kept s st) (ti : Nat) (entry : Int64) (c : Handoff)
    (row : Row) : Kept s (tellLateReview st ti entry c row) := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine forIn_keep (Kept s) h ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

theorem Pre.kept {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Pre s t r st) : Kept s st := by
  induction h with
  | base row h =>
    subst h
    simp [Kept, takenWith, closeOwed_eq]
  | keep ti kept _ ih => exact keepAttestations_kept ih ti r kept
  | merger entry _ ih => exact ih
  | plain f _ _ ih => exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => exact tellLateReview_kept ih ti entry c row
  | pullRequest _ _ _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

theorem Kept.getD {s : State} {st : Stepping} (h : Kept s st) (i : Nat) :
    (st.s.tasks.getD i default).id = (s.tasks.getD i default).id ∧
      (st.s.tasks.getD i default).«at» = (s.tasks.getD i default).«at» ∧
      (st.s.tasks.getD i default).line = (s.tasks.getD i default).line := by
  have h1 := congrArg (fun l => l[i]?) h.1
  simp only [Places, List.getElem?_map] at h1
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : st.s.tasks[i]? <;> cases hb : s.tasks[i]? <;> simp_all

theorem Kept.ids {s : State} {st : Stepping} (h : Kept s st) : st.s.tasks.map (·.id) = s.tasks.map (·.id) := by
  have h1 := congrArg (fun l => l.map Prod.fst) h.1
  simpa [Places, List.map_map, Function.comp_def] using h1

/-! ## A move keeps the place of the task it holds -/

theorem passRecorded_at (st : Stepping) (j : Nat) :
    (SettleFrame.passRecorded st j).1.«at» = (st.s.tasks.getD j default).«at» := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- Without an own-attestation retry, the pass keeps its place, whether the gate holds or lets it through. -/
theorem passAttested_at (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hn : (SettleFrame.passRetryAt st j).1 = false) :
    ((passAttested st j).2.s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» := by
  rw [SettleFrame.passAttested_noRetry hn]
  have hr := passRecorded_at st j
  generalize SettleFrame.passRecorded st j = p at hr ⊢
  obtain ⟨t, ch⟩ := p
  dsimp only at hr ⊢
  rw [SettleFrame.passGate_eq]
  have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t :=
    SettleFrame.getD_set_self hj
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j) = M at hW hl ⊢
  have hMj : SettleFrame.DoneOrSame t (M.2.s.tasks.getD j default) := by rw [← hA]; exact hW.2 j
  have hMat : (M.2.s.tasks.getD j default).«at» = t.«at» := by
    rcases hMj with h | ⟨_, h⟩ <;> rw [h]
  split
  · split
    · unfold waitAttestation
      dsimp only
      split
      · simp only [putTask, (SettleFrame.same_forgetRunningAgent _ _).1, SettleFrame.mootOwed_tasks,
          SettleFrame.getD_set_self hl, hMat, hr]
      · rw [hMat, hr]
    · split
      · simp only [putTask, SettleFrame.getD_set_self hl, hMat, hr]
      · rw [hMat, hr]
  · split
    · simp only [putTask, SettleFrame.getD_set_self hj, hr]
    · rfl

/-! ## Who waits for attestation after a taken report's rule 17 -/

/-- `T` runs and waits for its attestation only where a task of the input did, or as the report's own
task at its place. -/
def WaitOK (s : State) (r : Report) (T : Task) : Prop :=
  T.state = TaskRunning → T.wait = WaitAttestation →
    (∃ t0 ∈ s.tasks, t0.id = T.id ∧ t0.«at» = T.«at» ∧ t0.state = TaskRunning ∧ t0.wait = WaitAttestation) ∨
      T.id = (Case.task s r).id ∧ T.«at» = (Case.task s r).«at»

/-- Every task of `l` that runs and waits for its attestation is `WaitOK`. -/
def Waits (s : State) (r : Report) (l : List Task) : Prop := ∀ T ∈ l, WaitOK s r T

variable {s : State} {r : Report}

theorem WaitOK.of_wait {T : Task} (hw : T.wait ≠ WaitAttestation) : WaitOK s r T := fun _ h => absurd h hw

theorem WaitOK.of_state {T : Task} (hs : T.state ≠ TaskRunning) : WaitOK s r T := fun h => absurd h hs

theorem WaitOK.fields {t u : Task} (h : WaitOK s r t) (h1 : u.id = t.id) (h2 : u.«at» = t.«at») (h3 : u.state = t.state)
    (h4 : u.wait = t.wait) : WaitOK s r u := by
  intro hs hw
  rw [h3] at hs
  rw [h4] at hw
  rw [h1, h2]
  exact h hs hw

theorem WaitOK.src {u : Task} (h1 : u.id = (Case.task s r).id) (h2 : u.«at» = (Case.task s r).«at») : WaitOK s r u :=
  fun _ _ => Or.inr ⟨h1, h2⟩

theorem waitOK_default : WaitOK s r (default : Task) := WaitOK.of_state (by decide)

theorem Waits.input : Waits s r s.tasks := fun T hT _ _ => by
  rename_i hs hw
  exact Or.inl ⟨T, hT, rfl, rfl, hs, hw⟩

theorem Waits.getD {l : List Task} (h : Waits s r l) (i : Nat) : WaitOK s r (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact waitOK_default
  | some T => exact h T (List.mem_of_getElem? hi)

theorem Waits.set {l : List Task} {i : Nat} {u : Task} (h : Waits s r l) (hu : WaitOK s r u) :
    Waits s r (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

/-- The tasks of `b` are `a`'s, or made done. -/
theorem Waits.whole {a b : Stepping} (h : Waits s r a.s.tasks) (hW : SettleFrame.Whole a b) : Waits s r b.s.tasks := by
  intro T hT
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hT
  have hl : j < a.s.tasks.length := by rw [← hW.1.length]; exact hj
  have hd := hW.2 j
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hl,
    Option.getD_some] at hd
  rcases hd with h0 | ⟨-, h0⟩
  · rw [h0]; exact h _ (List.getElem_mem hl)
  · rw [h0]; exact WaitOK.of_state (by dsimp only; decide)

/-- The tasks of `b` are `a`'s, or made done, but for `j`'s, which is `WaitOK`. -/
theorem Waits.frame {a b : Stepping} {j : Nat} (h : Waits s r a.s.tasks) (hF : SettleFrame.Frame j a b)
    (hj : WaitOK s r (b.s.tasks.getD j default)) : Waits s r b.s.tasks := by
  intro T hT
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hT
  by_cases hkj : k = j
  · subst hkj
    have := hj
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some] at this
    exact this
  have hl : k < a.s.tasks.length := by rw [← hF.1.length]; exact hk
  have hd := hF.2 k hkj
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, List.getElem?_eq_getElem hl,
    Option.getD_some] at hd
  rcases hd with h0 | ⟨-, h0⟩
  · rw [h0]; exact h _ (List.getElem_mem hl)
  · rw [h0]; exact WaitOK.of_state (by dsimp only; decide)


theorem emit_tasks (st : Stepping) (f : Effect) : (emit st f).2.s.tasks = st.s.tasks := rfl

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks :=
  (SettleFrame.same_tellEnded st n).1

theorem mootOwed_tasks (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.tasks = st.s.tasks := (SettleFrame.same_mootOwed st m by_).1

theorem leftFrom_tasks (st : Stepping) (t : Task) (d : Int64) : (leftFrom st t d).s.tasks = st.s.tasks :=
  (SettleFrame.same_leftFrom st t d).1

/-- The entry and failure mark of `returnInput`, at the supplied index rather than a second lookup. -/
theorem returnInput_indexed_eq (st : Stepping) (id : String) (place : Int64) (why : FailedInput)
    (carried : Handoff) (ii : Nat) :
    returnInput st id place why carried ii =
      let t := st.s.tasks.getD ii default
      let q := leftFrom st t place
      let moved := { t with «at» := place, state := TaskRunning, wait := "", pass := t.pass + 1 }
      let p := enter { q with s.tasks := putTask q.s.tasks ii moved } moved true carried "" default
      markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id why } q.effects.length id why := by
  unfold returnInput
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep]

theorem markAgentWait_tasks (st : Stepping) (owed : Nat) (id : String) (why : FailedInput) :
    (markAgentWait st owed id why).s.tasks = st.s.tasks := by
  obtain ⟨_, h⟩ := markAgentWait_eq st owed id why
  rw [h]

/-- A retry can change its own entry, but not the evidence, attesting setting, or any other task. -/
theorem retryContext_returnInput_other (st : Stepping) (id : String) (place : Int64) (why : FailedInput)
    (c : Handoff) (ti : Nat) (hi : ti < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleFrame.RetryContext st.s (returnInput st id place why c ti).s ∧
      ∀ j, j ≠ ti → (returnInput st id place why c ti).s.tasks.getD j default = st.s.tasks.getD j default := by
  let T := st.s.tasks.getD ti default
  let U := { T with «at» := place, state := TaskRunning, wait := "", pass := T.pass + 1 }
  let L := leftFrom st T place
  let B := { L with s.tasks := putTask L.s.tasks ti U }
  let P := enter B U true c "" default
  let marked := { P with effects := oweFailedFrom P.effects L.effects.length id why }
  have hL : L.s.tasks = st.s.tasks := leftFrom_tasks _ _ _
  have hB : B.s.tasks = st.s.tasks.set ti U := by
    change putTask L.s.tasks ti U = _
    rw [hL]
    rfl
  have hu : B.s.tasks.getD ti default = U := by rw [hB, SettleFrame.getD_set_self hi]
  have hBidx : taskIndex B.s.tasks U.id = (ti, true) := by
    rw [← hu]
    have hId : (st.s.tasks.getD ti default).id = U.id := rfl
    exact SettleFrame.taskIndex_nodup (by rw [hB, SettleFrame.map_id_set hId]; exact hN)
      (by rw [hB, List.length_set]; exact hi)
  have hE := enter_shape B U true c "" default (by rw [hBidx, hu]; exact ⟨rfl, rfl, rfl⟩)
  have hP : P.s.tasks = B.s.tasks ∨ ∃ v, P.s.tasks = B.s.tasks.set ti v := by
    rcases hE.2.2.1 with het | ⟨v, hvt, -, -, -⟩
    · exact Or.inl het
    · exact Or.inr ⟨v, by rw [hBidx] at hvt; exact hvt⟩
  have hctx : SettleFrame.RetryContext st.s B.s := by
    obtain ⟨_, _, _, hLeft, -⟩ := leftFrom_eq st T place
    change SettleFrame.RetryContext st.s { L.s with tasks := putTask L.s.tasks ti U }
    rw [show L = _ from hLeft]
    exact ⟨rfl, rfl⟩
  rw [returnInput_indexed_eq]
  change SettleFrame.RetryContext st.s (markAgentWait marked L.effects.length id why).s ∧
    ∀ j, j ≠ ti → (markAgentWait marked L.effects.length id why).s.tasks.getD j default = st.s.tasks.getD j default
  obtain ⟨_, hm⟩ := markAgentWait_eq marked L.effects.length id why
  rw [hm]
  refine ⟨hctx.trans ⟨enter_evidence B U true c "" default, enter_attests B U true c "" default⟩, fun j hne => ?_⟩
  change P.s.tasks.getD j default = _
  rcases hP with hP | ⟨v, hP⟩
  · rw [hP, hB, SettleFrame.getD_set_ne hne]
  · rw [hP, SettleFrame.getD_set_ne hne, hB, SettleFrame.getD_set_ne hne]

theorem retryContext_waitAttestation (st : Stepping) (ti : Nat) :
    SettleFrame.RetryContext st.s (waitAttestation st ti).s := by
  obtain ⟨_, h⟩ := waitAttestation_spec st ti
  rw [h]
  split <;> exact ⟨rfl, rfl⟩

theorem retryContext_waitVerifying (st : Stepping) (ti : Nat) :
    SettleFrame.RetryContext st.s (waitVerifying st ti).s := by
  rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl⟩

theorem retryContext_retry_other (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length)
    (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleFrame.RetryContext st.s (retryPullRequestAttester st ti).2.s ∧
      ∀ j, j ≠ ti → (retryPullRequestAttester st ti).2.s.tasks.getD j default = st.s.tasks.getD j default := by
  let B := SettleFrame.ownRetryBase st ti
  have hf : SettleFrame.Frame ti st B := by
    unfold B SettleFrame.ownRetryBase
    split
    · exact SettleFrame.Frame.refl _ _
    · exact SettleFrame.frame_waitAttestation _ _
  have hctx : SettleFrame.RetryContext st.s B.s := by
    unfold B SettleFrame.ownRetryBase
    split
    · exact SettleFrame.RetryContext.refl _
    · exact retryContext_waitAttestation _ _
  have hB j (hne : j ≠ ti) : B.s.tasks.getD j default = st.s.tasks.getD j default := by
    unfold B SettleFrame.ownRetryBase
    split
    · rfl
    · exact (waitAttestation_shape st ti hi).2.2.2.2.2.2 j hne
  have hBi : ti < B.s.tasks.length := by rw [hf.1.length]; exact hi
  have hBN : (B.s.tasks.map (·.id)).Nodup := by rw [hf.1.2.2.1]; exact hN
  rw [SettleFrame.retryPullRequestAttester_eq]
  dsimp only
  split
  · exact ⟨SettleFrame.RetryContext.refl _, fun _ _ => rfl⟩
  · split
    · exact ⟨hctx.trans (SettleFrame.readForward_context _ _ _), fun j hne => by
        rw [(SettleFrame.same_readForward _ _ _).1]; exact hB j hne⟩
    · split
      · exact ⟨hctx.trans (retryContext_waitVerifying B ti), fun j hne => by
          rcases waitVerifying_getD B ti j with h | ⟨he, -⟩
          · exact h.trans (hB j hne)
          · exact (hne he).elim⟩
      · obtain ⟨hc, ht⟩ := retryContext_returnInput_other B _ _ _ _ ti hBi hBN
        exact ⟨hctx.trans hc, fun j hne => (ht j hne).trans (hB j hne)⟩

theorem retryContext_rejoin_other (st : Stepping) (ti : Nat) (c : Bool) :
    SettleFrame.RetryContext st.s (rejoinAttester st ti c).s ∧
      ∀ j, j ≠ ti → (rejoinAttester st ti c).s.tasks.getD j default = st.s.tasks.getD j default := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default)) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  split
  · exact ⟨⟨rfl, rfl⟩, fun _ _ => rfl⟩
  split
  · refine ⟨retryContext_waitVerifying _ _, fun j hne => ?_⟩
    rcases waitVerifying_getD st ti j with h | ⟨he, -⟩
    · exact h
    · exact (hne he).elim
  · simp only [clearRejoinedRound_eq, mootOwed_eq, emit, putTask]
    exact ⟨⟨rfl, rfl⟩, fun _ hne => SettleFrame.getD_set_ne hne⟩

/-- Other tasks newly finished by a settle move keep the own passes the gate checked. -/
def OwnCheckedOther (ti : Nat) (a b : Stepping) : Prop :=
  SettleFrame.RetryContext a.s b.s ∧
    ∀ j, j ≠ ti → (a.s.tasks.getD j default).state ≠ TaskDone → (b.s.tasks.getD j default).state = TaskDone →
      (b.s.tasks.getD j default).pullRequestWork = true → ownAttesterRetryPlace b.s (b.s.tasks.getD j default) = 0

theorem OwnCheckedOther.ofEq {ti : Nat} {a b : Stepping} (hc : SettleFrame.RetryContext a.s b.s)
    (hs : ∀ j, j ≠ ti → b.s.tasks.getD j default = a.s.tasks.getD j default) : OwnCheckedOther ti a b :=
  ⟨hc, fun j hj hne hd _ => (hne (by rw [← hs j hj]; exact hd)).elim⟩

theorem OwnCheckedOther.set (st : Stepping) (ti : Nat) (T : Task) :
    OwnCheckedOther ti st { st with s.tasks := putTask st.s.tasks ti T } :=
  OwnCheckedOther.ofEq ⟨rfl, rfl⟩ fun _ hne => SettleFrame.getD_set_ne hne

theorem OwnCheckedOther.trans {ti : Nat} {a b c : Stepping} (h1 : OwnCheckedOther ti a b)
    (h2 : OwnCheckedOther ti b c) (hf : SettleFrame.Frame ti b c) : OwnCheckedOther ti a c := by
  refine ⟨h1.1.trans h2.1, fun j hj hne hd hpr => ?_⟩
  by_cases hdone : (b.s.tasks.getD j default).state = TaskDone
  · have h := hf.2 j hj
    have he := h.of_ne (by rw [hdone]; decide)
    rw [h.retryPlace h2.1.1]
    exact h1.2 j hj hne hdone (by rw [← he]; exact hpr)
  · exact h2.2 j hj hdone hd hpr

theorem OwnCheckedOther.follow {ti : Nat} {a b c : Stepping} (h : OwnCheckedOther ti a b)
    (hctx : SettleFrame.RetryContext b.s c.s) (ht : ∀ j, j ≠ ti → c.s.tasks.getD j default = b.s.tasks.getD j default) :
    OwnCheckedOther ti a c := by
  refine ⟨h.1.trans hctx, fun j hj hne hd hpr => ?_⟩
  rw [ht j hj] at hd hpr ⊢
  rw [(SettleFrame.DoneOrSame.refl _).retryPlace hctx.1]
  exact h.2 j hj hne hd hpr

theorem ownCheckedOther_passGate (st : Stepping) (ti : Nat) (ls ch : Bool) (T : Task)
    (hid : (st.s.tasks.getD ti default).id = T.id) (ha : st.s.attests = true)
    (hi : ti < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    OwnCheckedOther ti st (SettleFrame.passGate st ti ls T ch).2 := by
  let W := { st with s.tasks := putTask st.s.tasks ti T }
  have hN' : (W.s.tasks.map (·.id)).Nodup := by
    change ((st.s.tasks.set ti T).map (·.id)).Nodup
    rw [SettleFrame.map_id_set hid]
    exact hN
  have hM := SettleFrame.ownFinishChecked_merge W ti ha hN'
  have hMF := SettleFrame.whole_mergeAttested W ti
  have hc : OwnCheckedOther ti st (mergeAttested W ti).2 :=
    (OwnCheckedOther.set st ti T).trans ⟨hM.1, fun j _ => hM.2 j⟩ (hMF.frame ti)
  have hti : ti < (mergeAttested W ti).2.s.tasks.length := by
    rw [hMF.1.length]
    change ti < (st.s.tasks.set ti T).length
    rwa [List.length_set]
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested W ti = R at hc hti ⊢
  change OwnCheckedOther ti st
    (if (st.s.attests && merges T && ls && decide (T.«at» < Int64.ofNat T.line.length)) = true then
      if (!R.1) = true then (true, waitAttestation R.2 ti)
      else if ((R.2.s.tasks.getD ti default).wait != "") = true then
        (false, { R.2 with s.tasks := putTask R.2.s.tasks ti { R.2.s.tasks.getD ti default with wait := "" } })
      else (false, R.2)
    else if ch = true then (false, { st with s.tasks := putTask st.s.tasks ti { T with wait := "" } })
    else (false, st)).2
  split
  · split
    · exact hc.follow (retryContext_waitAttestation _ _) (waitAttestation_shape _ _ hti).2.2.2.2.2.2
    · split
      · exact hc.follow ⟨rfl, rfl⟩ fun _ hne => SettleFrame.getD_set_ne hne
      · exact hc
  · split
    · exact OwnCheckedOther.set _ _ _
    · exact OwnCheckedOther.ofEq (SettleFrame.RetryContext.refl _) fun _ _ => rfl

theorem ownCheckedOther_passAttested (st : Stepping) (ti : Nat) (ha : st.s.attests = true)
    (hi : ti < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    OwnCheckedOther ti st (passAttested st ti).2 := by
  by_cases hr : (SettleFrame.passRetryAt st ti).1 = true
  · rw [SettleFrame.passAttested_retry hr, SettleFrame.passRetryAt_taken hr]
    obtain ⟨hctx, ht⟩ := retryContext_retry_other st ti hi hN
    exact OwnCheckedOther.ofEq hctx ht
  · rw [SettleFrame.passAttested_noRetry (Bool.of_not_eq_true hr)]
    exact ownCheckedOther_passGate _ _ _ _ _ (SettleFrame.passRecorded_id st ti).symm ha hi hN

private theorem OwnCheckedOther.emit {ti : Nat} {a b : Stepping} (h : OwnCheckedOther ti a b) (e : Effect) :
    OwnCheckedOther ti a (Workflow.emit b e).2 := h.follow ⟨rfl, rfl⟩ (fun _ _ => rfl)

private theorem OwnCheckedOther.tellEnded {ti : Nat} {a b : Stepping} (h : OwnCheckedOther ti a b) (n : Notice) :
    OwnCheckedOther ti a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.emit _
  · exact h

private theorem OwnCheckedOther.mootOwed {ti : Nat} {a b : Stepping} (h : OwnCheckedOther ti a b)
    (m : Owed → Bool) (by_ : Core.Withdrawal) : OwnCheckedOther ti a (Workflow.mootOwed b m by_) := by
  rw [mootOwed_eq]
  exact h.follow ⟨rfl, rfl⟩ (fun _ _ => rfl)

private theorem OwnCheckedOther.forget {ti : Nat} {a b : Stepping} (h : OwnCheckedOther ti a b) (id : String) :
    OwnCheckedOther ti a (forgetRunningAgent b id) := by
  obtain ⟨_, he⟩ := forgetRunningAgent_eq b id
  rw [he]
  exact h.follow ⟨rfl, rfl⟩ (fun _ _ => rfl)

private theorem OwnCheckedOther.write {ti : Nat} {a b : Stepping} (h : OwnCheckedOther ti a b) (T : Task) :
    OwnCheckedOther ti a { b with s.tasks := putTask b.s.tasks ti T } :=
  h.follow ⟨rfl, rfl⟩ (fun _ hne => SettleFrame.getD_set_ne hne)

private theorem OwnCheckedOther.enter {ti : Nat} {a b : Stepping} (h : OwnCheckedOther ti a b) (T : Task)
    (hidx : taskIndex b.s.tasks T.id = (ti, true)) (hget : b.s.tasks.getD ti default = T) (c : Handoff) (n : Notice) :
    OwnCheckedOther ti a (Workflow.enter b T false c "" n) := by
  refine h.follow ⟨enter_evidence b T false c "" n, enter_attests b T false c "" n⟩ (fun j hne => ?_)
  have hE := enter_shape b T false c "" n (by rw [hidx, hget]; exact ⟨rfl, rfl, rfl⟩)
  rcases hE.2.2.1 with ht | ⟨u, ht, -, -, -⟩
  · rw [ht]
  · rw [ht, hidx]
    exact SettleFrame.getD_set_ne hne

theorem ownCheckedOther_moveOn (st : Stepping) (ti : Nat) (ha : st.s.attests = true) (hi : ti < st.s.tasks.length)
    (hN : (st.s.tasks.map (·.id)).Nodup) (c : Handoff) (n : Notice) (w : StepRecord) :
    OwnCheckedOther ti st (moveOn st ti c n w) := by
  have h := ownCheckedOther_passAttested st ti ha hi hN
  have hF : SettleFrame.Frame ti st (passAttested st ti).2 := by
    by_cases hr : (SettleFrame.passRetryAt st ti).1 = true
    · rw [SettleFrame.passAttested_retry hr, SettleFrame.passRetryAt_taken hr]
      exact SettleFrame.frame_retryPullRequestAttester st ti hi hN
    · exact (SettleFrame.passAttested_frame _ _ (Bool.of_not_eq_true hr)).1
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st ti = R at h hF ⊢
  obtain ⟨held, P⟩ := R
  dsimp only at h hF ⊢
  split
  · split
    · exact h.emit _
    · exact h
  · split
    · exact ((((h.mootOwed _ _).forget _).write _).tellEnded _).emit _
    · let T := P.s.tasks.getD ti default
      let U := { T with «at» := T.«at» + 1 }
      let L := mootOwed P (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
      let B := { L with s.tasks := putTask L.s.tasks ti U }
      have hL : L.s.tasks = P.s.tasks := (SettleFrame.same_mootOwed _ _ _).1
      have hB : B.s.tasks = P.s.tasks.set ti U := by
        change putTask L.s.tasks ti U = _
        rw [hL]
        rfl
      have hTi : ti < P.s.tasks.length := by rw [hF.1.length]; exact hi
      have hUget : B.s.tasks.getD ti default = U := by rw [hB, SettleFrame.getD_set_self hTi]
      have hIdx : taskIndex B.s.tasks U.id = (ti, true) := by
        rw [← hUget]
        have hId : (P.s.tasks.getD ti default).id = U.id := rfl
        exact SettleFrame.taskIndex_nodup (by rw [hB, SettleFrame.map_id_set hId, hF.1.2.2.1]; exact hN)
          (by rw [hB, List.length_set]; exact hTi)
      have hBsafe : OwnCheckedOther ti st B := (h.mootOwed _ _).write _
      exact (hBsafe.enter _ hIdx hUget c n).emit _

theorem owe_tasks (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.tasks = st.s.tasks :=
  (SettleFrame.same_owe st k o).1

theorem forget_tasks (st : Stepping) (task : String) : (forgetRunningAgent st task).s.tasks = st.s.tasks :=
  (SettleFrame.same_forgetRunningAgent st task).1

theorem remember_tasks (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.tasks = st.s.tasks :=
  (SettleFrame.same_rememberRunningAgent st t step claim).1

theorem rememberHeld_tasks (st : Stepping) (task : String) : (rememberHeldRetroAgent st task).s.tasks = st.s.tasks :=
  (SettleFrame.same_rememberHeldRetroAgent st task).1

theorem mootAgentTask_tasks' (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := (SettleFrame.same_mootAgentTask st task by_).1

theorem doneState_ne (s' : State) (t : Task) : doneState s' t ≠ TaskRunning := by
  unfold doneState
  split <;> decide

theorem waits_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : Waits s r x.s.tasks) (ht : WaitOK s r t) : Waits s r (holdsStart x t mb c n reason).2.s.tasks := by
  unfold holdsStart holdRetro awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals waits_close

theorem waits_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Waits s r x.s.tasks) : Waits s r (waitAgent x t step start since).s.tasks := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  waits_close

theorem waits_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : Waits s r x.s.tasks) : Waits s r (takeMerge x t step claim n).s.tasks := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  waits_close

set_option backward.split false in
theorem waits_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Waits s r x.s.tasks) :
    Waits s r (enterReady x t step claim mb c reason n fromAgent failed fresh).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, remember_tasks,
    mootAgentTask_tasks'])
  all_goals first
    | exact h
    | exact waits_takeMerge (by (try simp only [mootOwed_tasks, mootAgentTask_tasks']); exact h)

theorem waits_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Waits s r x.s.tasks) (ht : WaitOK s r t) : Waits s r (enter x t mb c reason n fresh).s.tasks := by
  have h1 : Waits s r (holdsStart (forgetRunningAgent x t.id) t mb c n reason).2.s.tasks :=
    waits_holdsStart (by rw [forget_tasks]; exact h) ht
  unfold enter
  simp only []
  generalize holdsStart (forgetRunningAgent x t.id) t mb c n reason = q at h1 ⊢
  obtain ⟨b, st'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks])
    all_goals first
      | with_reducible exact h1
      | with_reducible exact waits_waitAgent (by (try simp only [mootOwed_tasks]); exact h1)
      | with_reducible exact waits_enterReady h1
  · simp only [↓reduceIte]
    rw [rememberHeld_tasks]
    exact h1

theorem Waits.set' {l : List Task} {i : Nat} {u : Task} (h : Waits s r l) (hu : i < l.length → WaitOK s r u) :
    Waits s r (l.set i u) := by
  by_cases hi : i < l.length
  · exact h.set (hu hi)
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

/-- `ti`'s task in `st`, if there is one, stands at the report task's id and place. -/
def SrcAt (s : State) (r : Report) (st : Stepping) (ti : Nat) : Prop :=
  ti < st.s.tasks.length → (st.s.tasks.getD ti default).id = (Case.task s r).id ∧
    (st.s.tasks.getD ti default).«at» = (Case.task s r).«at»

theorem SrcAt.same {a b : Stepping} {ti : Nat} (h : SrcAt s r a ti) (ht : b.s.tasks = a.s.tasks) : SrcAt s r b ti := by
  unfold SrcAt
  rw [ht]
  exact h

theorem SrcAt.whole {a b : Stepping} {ti : Nat} (h : SrcAt s r a ti) (hW : SettleFrame.Whole a b) :
    SrcAt s r b ti := by
  intro hi
  have hi' : ti < a.s.tasks.length := by rw [← hW.1.length]; exact hi
  obtain ⟨h1, h2⟩ := h hi'
  rcases hW.2 ti with h0 | ⟨-, h0⟩ <;> rw [h0] <;> exact ⟨h1, h2⟩

theorem SrcAt.put {a b : Stepping} {ti : Nat} {u : Task} (h : SrcAt s r a ti) (hb : b.s.tasks = putTask a.s.tasks ti u)
    (hu : u.id = (a.s.tasks.getD ti default).id ∧ u.«at» = (a.s.tasks.getD ti default).«at») : SrcAt s r b ti := by
  intro hi
  rw [hb] at hi ⊢
  simp only [putTask, List.length_set] at hi
  rw [putTask, SettleFrame.getD_set_self hi, hu.1, hu.2]
  exact h hi

theorem SrcAt.waitOK {a : Stepping} {ti : Nat} {u : Task} (h : SrcAt s r a ti)
    (hu : u.id = (a.s.tasks.getD ti default).id ∧ u.«at» = (a.s.tasks.getD ti default).«at») :
    ti < a.s.tasks.length → WaitOK s r u := fun hi =>
  WaitOK.src (hu.1.trans (h hi).1) (hu.2.trans (h hi).2)

theorem waits_waitAttestation {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (waitAttestation st ti).s.tasks ∧ SrcAt s r (waitAttestation st ti) ti := by
  unfold waitAttestation
  dsimp only
  split
  · refine ⟨?_, (hs.same (by rw [forget_tasks, mootOwed_tasks])).put rfl
      ⟨by rw [forget_tasks, mootOwed_tasks], by rw [forget_tasks, mootOwed_tasks]⟩⟩
    show Waits s r ((forgetRunningAgent _ _).s.tasks.set ti _)
    rw [forget_tasks, mootOwed_tasks]
    exact h.set' (hs.waitOK ⟨rfl, rfl⟩)
  · exact ⟨h, hs⟩

theorem waits_mergeAttested {Y : Stepping} {ti : Nat} (h : Waits s r Y.s.tasks) :
    Waits s r (mergeAttested Y ti).2.s.tasks := h.whole (SettleFrame.whole_mergeAttested Y ti)

theorem srcAt_mergeAttested {Y : Stepping} {ti : Nat} (h : SrcAt s r Y ti) : SrcAt s r (mergeAttested Y ti).2 ti :=
  h.whole (SettleFrame.whole_mergeAttested Y ti)

theorem waits_returnInput_indexed {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    {ii : Nat} (h : Waits s r st.s.tasks) : Waits s r (returnInput st id place why c ii).s.tasks := by
  rw [SettleFrame.returnInputAt_eq]
  dsimp only
  rw [markAgentWait_tasks]
  refine waits_enter ?_ (WaitOK.of_wait (by decide : ("" : String) ≠ WaitAttestation))
  simp only [putTask, leftFrom_tasks]
  exact h.set (WaitOK.of_wait (by decide : ("" : String) ≠ WaitAttestation))

/-- The hold of a task for a verifying writes its wait, which is no wait for attestation. -/
theorem waits_waitVerifying {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks) :
    Waits s r (waitVerifying st ti).s.tasks := by
  rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e]
  · exact h
  · exact h.set (WaitOK.of_wait (by show WaitVerifying ≠ WaitAttestation; decide))

set_option backward.split false in
theorem waits_retryPullRequestAttester {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks)
    (hs : SrcAt s r st ti) : Waits s r (retryPullRequestAttester st ti).2.s.tasks := by
  have hB : Waits s r (SettleFrame.ownRetryBase st ti).s.tasks := by
    unfold SettleFrame.ownRetryBase
    split
    · exact h
    · exact (waits_waitAttestation h hs).1
  rw [SettleFrame.retryPullRequestAttester_eq]
  dsimp only
  split
  · exact h
  · split
    · rw [(SettleFrame.same_readForward _ _ _).1]
      exact hB
    · split
      · exact waits_waitVerifying hB
      · exact waits_returnInput_indexed hB

set_option backward.split false in
theorem waits_passAttested {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (passAttested st ti).2.s.tasks := by
  unfold passAttested
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals dsimp only
  all_goals repeat' (first
    | with_reducible exact h
    | with_reducible apply waits_mergeAttested
    | with_reducible apply srcAt_mergeAttested
    | with_reducible exact SrcAt.put hs rfl ⟨rfl, rfl⟩
    | with_reducible refine (waits_waitAttestation ?_ ?_).1
    | with_reducible apply waits_retryPullRequestAttester
    | with_reducible refine Waits.set' ?_ (fun _ => by waitok)
    | dsimp only [putTask])

theorem eq_of_not_bne' {a b : String} (h : ¬ (a != b) = true) : a = b := by simpa using h

theorem wait_set_self {l : List Task} {i : Nat} {R : Task} (hR : R.wait = "") :
    ((l.set i R).getD i default).wait = "" := by
  by_cases hi : i < l.length
  · rw [SettleFrame.getD_set_self hi]
    exact hR
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    simp [List.getD_eq_getElem?_getD, Nat.le_of_not_gt hi]
    rfl

set_option backward.split false in
/-- A move that does not hold the task for its attestation leaves the task waiting for nothing. -/
theorem passAttested_clears (st : Stepping) (ti : Nat) :
    (passAttested st ti).1 = false → ((passAttested st ti).2.s.tasks.getD ti default).wait = "" := by
  unfold passAttested
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals dsimp only
  all_goals intro hb
  all_goals first
    | exact absurd hb (by decide)
    | (dsimp only [putTask]; with_reducible exact wait_set_self rfl)
    | with_reducible exact eq_of_not_bne' (by assumption)
    | contradiction

set_option backward.split false in
theorem waits_moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (moveOn st ti c n w).s.tasks := by
  have hp := waits_passAttested h hs
  have hc := passAttested_clears st ti
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st ti = p at hp hc ⊢
  obtain ⟨held, P⟩ := p
  dsimp only at hp hc ⊢
  cases held
  · have hw := hc rfl
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [emit_tasks, tellEnded_tasks, forget_tasks, mootOwed_tasks])
    all_goals first
      | (refine waits_enter ?_ (WaitOK.of_wait (by dsimp only; rw [hw]; decide))
         dsimp only [putTask]
         exact hp.set (WaitOK.of_wait (by dsimp only; rw [hw]; decide)))
      | (dsimp only [putTask]; exact hp.set (WaitOK.of_state (by dsimp only; exact doneState_ne _ _)))
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hp

theorem forIn_keep' {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (forIn l init f) :=
  forIn_keep P h0 hf

theorem returnAttested_false {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) : (returnAttested st ti c).2 = st := by
  revert h
  unfold returnAttested
  simp only []
  split
  · intro _; rfl
  · split
    · intro _; rfl
    · intro h; simp at h

theorem waits_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {id : String}
    (h : Waits s r p.s.tasks) : Waits s r (returnInputStep p t row c id).s.tasks := by
  by_cases hc : (!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row c id hc]
    exact h
  · rw [← returnInput_returnInputStep p t row c id (Bool.of_not_eq_true hc)]
    exact waits_returnInput_indexed h

theorem waits_returnAttested {st : Stepping} {ti : Nat} {c : Handoff}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (returnAttested st ti c).2.s.tasks := by
  by_cases hg : (!st.s.attests || ownsWork (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have htells : Waits s r (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks := by
    unfold failedTells
    refine forIn_keep (fun q : Stepping => Waits s r q.s.tasks) (waits_waitAttestation h hs).1 fun _ _ p hp => ?_
    show Waits s r (tellInputHead p _ _ _ _).s.tasks
    rw [(SettleFrame.same_tellInputHead _ _ _ _ _).1]
    exact hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => Waits s r q.s.tasks) (fun _ _ hp => waits_waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_keep (fun q : Stepping => Waits s r q.s.tasks) htells fun _ _ p hp => waits_returnInputStep hp

set_option backward.split false in
theorem waits_returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (returnWork st ti rt c reason n w).s.tasks := by
  have hr := waits_returnAttested (c := c) h hs
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals repeat' (first
      | with_reducible exact h
      | with_reducible exact waits_moveOn h hs
      | with_reducible refine forIn_keep (fun q : Stepping => Waits s r q.s.tasks) ?_ (fun _ _ q hq => hq)
      | with_reducible refine forIn_keep' (fun q : Stepping => Waits s r q.s.tasks) ?_ ?_
      | (intro _ _ q hq; exact hq)
      | with_reducible refine waits_enter ?_ (by waitok)
      | with_reducible refine Waits.set' ?_ (fun _ => by waitok)
      | simp only [emit_tasks, putTask, leftFrom_tasks])
  · simp only [↓reduceIte]
    repeat' split
    all_goals first
      | with_reducible exact waits_moveOn h hs
      | (try simp only [emit_tasks]); exact hr

theorem waits_tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {rd : Round} (h : Waits s r st.s.tasks) :
    Waits s r (tellStuckMergeState st t row rd).s.tasks := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals waits_close

set_option backward.split false in
theorem waits_applyRound {st : Stepping} {ti : Nat} {row : Row} {before rd : Round} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (applyRound st ti row before rd c n w).s.tasks := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  unfold applyRound stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | with_reducible exact h
    | with_reducible exact waits_returnWork (by rw [hrt]; exact h) (hs.same hrt)
    | with_reducible exact waits_moveOn (by rw [hat]; exact h) (hs.same hat)
    | (rw [openRound_tasks, tellRejection_tasks, hrt]; exact h)
    | (rw [openRound_tasks, hat]; exact h)
    | (rw [openRound_tasks]; exact waits_tellStuckMergeState h)
    | (rw [openRound_tasks]; exact h)
    | (rw [openRound_tasks]; waits_close)
    | waits_close

theorem waits_settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (settleRound st ti row before at' c n w).s.tasks :=
  waits_applyRound h hs

theorem Kept.waits {st : Stepping} (h : Kept s st) : Waits s r st.s.tasks := by
  intro T hT hs hw
  have hm : (T.id, T.«at», T.line, T.state, T.wait) ∈ Places s.tasks := by
    rw [← h.1]
    exact List.mem_map_of_mem (f := fun t : Task => (t.id, t.«at», t.line, t.state, t.wait)) hT
  obtain ⟨t0, ht0, he⟩ := List.mem_map.mp hm
  simp only [Prod.mk.injEq] at he
  exact Or.inl ⟨t0, ht0, he.1, he.2.1, he.2.2.2.1.trans hs, he.2.2.2.2.trans hw⟩

theorem Kept.srcAt {st : Stepping} (h : Kept s st) : SrcAt s r st (Case.index s r) := fun _ =>
  ⟨(h.getD _).1, (h.getD _).2.1⟩

/-! ## The ids the report path keeps -/

/-- The ids of a list's tasks. -/
abbrev ids (l : List Task) : List String := l.map (·.id)

theorem returnedInput_id (s' : State) (id : String) :
    (returnedInput s' id).id = (s'.tasks.getD (taskIndex s'.tasks id).1 default).id := rfl

theorem ids_returnInputStep (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String)
    (hfound : id ∈ ids p.s.tasks) (hN : (ids p.s.tasks).Nodup) :
    ids (returnInputStep p t row c id).s.tasks = ids p.s.tasks := by
  unfold returnInputStep
  dsimp only
  split
  · rfl
  · have hmv := returnedInput_id p.s id
    obtain ⟨-, -, hpid⟩ := taskIndex_found hfound
    generalize returnedInput p.s id = mv at hmv ⊢
    have hqt := leftFrom_tasks p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
    generalize leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) = q at hqt ⊢
    have h0 : ids (putTask q.s.tasks (taskIndex p.s.tasks id).1 mv) = ids p.s.tasks := by
      simp only [ids, putTask, hqt]
      exact ids_set hmv
    have hf : (taskIndex (putTask q.s.tasks (taskIndex p.s.tasks id).1 mv) mv.id).2 = true := by
      rw [taskIndex_of_ids _ h0, hmv, hpid]
      exact (taskIndex_found hfound).1
    have hE := (SettleFrame.frame_enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 mv } mv
      true c "" default hf (by show (ids _).Nodup; rw [h0]; exact hN)).1.2.2.1
    generalize enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 mv } mv true c "" default
      = P at hE ⊢
    obtain ⟨ws, hws⟩ := markAgentWait_eq
      { P with effects := (oweFailedFrom P.effects q.effects.length id (returnWhy p.s t row id)) }
      q.effects.length id (returnWhy p.s t row id)
    rw [hws]
    exact hE.trans h0

theorem ids_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) (hN : (ids st.s.tasks).Nodup) :
    ids (returnAttested st ti c).2.s.tasks = ids st.s.tasks := by
  by_cases hg : (!st.s.attests || ownsWork (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    rfl
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  have htells : ids (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks =
      ids st.s.tasks := by
    unfold failedTells
    refine forIn_keep (fun q : Stepping => ids q.s.tasks = ids st.s.tasks)
      (SettleFrame.frame_waitAttestation st ti).1.2.2.1 fun _ _ q hq => ?_
    show ids (tellInputHead q _ _ _ _).s.tasks = _
    rw [(SettleFrame.same_tellInputHead _ _ _ _ _).1]
    exact hq
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  -- while a task verifies the failed inputs are held, each hold keeping every task's id
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => ids q.s.tasks = ids st.s.tasks)
      (fun x ti' hx => (waitVerifying_tasks x ti').2.1.trans hx) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_keep (fun q : Stepping => ids q.s.tasks = ids st.s.tasks) htells fun a ha' q hq =>
      (ids_returnInputStep q _ _ _ a (by rw [hq]; exact hfound a ha') (by rw [hq]; exact hN)).trans hq

theorem found_at {l : List Task} {i : Nat} (hi : i < l.length) : (taskIndex l (l.getD i default).id).2 = true := by
  have hm : l.getD i default ∈ l := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
    exact List.getElem_mem hi
  exact (taskIndex_found (List.mem_map_of_mem (f := (·.id)) hm)).1

theorem ids_put {l : List Task} {i : Nat} {u : Task} {X : List String} (hu : u.id = (l.getD i default).id)
    (h : ids l = X) : ids (putTask l i u) = X := by
  simp only [ids, putTask] at h ⊢
  rw [ids_set hu]
  exact h

theorem found_put {l : List Task} {i : Nat} {u : Task} (hu : u.id = (l.getD i default).id) (hi : i < l.length) :
    (taskIndex (putTask l i u) u.id).2 = true := by
  unfold putTask
  rw [taskIndex_of_ids _ (ids_set hu), hu]
  exact found_at hi

theorem nodup_put {l : List Task} {i : Nat} {u : Task} (hu : u.id = (l.getD i default).id) (hN : (ids l).Nodup) :
    (ids (putTask l i u)).Nodup := by
  rw [ids_put hu rfl]
  exact hN

theorem ids_enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (hf : (taskIndex st.s.tasks t.id).2 = true) (hN : (ids st.s.tasks).Nodup) :
    ids (enter st t mb c reason n).s.tasks = ids st.s.tasks :=
  (SettleFrame.frame_enter st t mb c reason n hf hN).1.2.2.1

theorem ids_returnInput_indexed (st : Stepping) (id : String) (place : Int64)
    (why : FailedInput) (c : Handoff) (ti : Nat) (hti : ti < st.s.tasks.length) (hN : (ids st.s.tasks).Nodup) :
    ids (returnInput st id place why c ti).s.tasks = ids st.s.tasks :=
  (SettleFrame.frame_returnInputAt st ti id place why c hti hN).1.2.2.1

theorem ids_retryPullRequestAttester (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length)
    (hN : (ids st.s.tasks).Nodup) :
    ids (retryPullRequestAttester st ti).2.s.tasks = ids st.s.tasks :=
  (SettleFrame.frame_retryPullRequestAttester st ti hti hN).1.2.2.1

theorem ids_moveOn (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (moveOn st ti c n w).s.tasks = ids st.s.tasks := by
  by_cases hr : (SettleFrame.passRetryAt st ti).1 = true
  · have he := SettleFrame.passRetryAt_taken hr
    have hb : (retryPullRequestAttester st ti).1 = true := by rw [← he]; exact hr
    unfold moveOn
    simp only [Id.run_bind, Id.run_pure, SettleFrame.passAttested_retry hr, he, hb, ↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact ids_retryPullRequestAttester st ti hti hN
  · exact (SettleFrame.moveOn_frame st ti c n w hti hN (Bool.of_not_eq_true hr)).1.1.2.2.1

set_option backward.split false in
theorem ids_returnWork (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (returnWork st ti rt c reason n w).s.tasks = ids st.s.tasks := by
  have hr := ids_returnAttested st ti c hN
  have hForward := ids_moveOn st ti c n { w with result := ResultFailed } hN hti
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals repeat' (first
      | with_reducible rfl
      | exact hForward
      | with_reducible refine forIn_keep' (fun q : Stepping => ids q.s.tasks = ids P.s.tasks) ?_ ?_
      | (intro _ _ q hq; exact hq)
      | with_reducible refine Eq.trans (ids_enter ?_ ?_) ?_
      | (with_reducible refine ids_put ?_ ?_; id_same)
      | (with_reducible refine found_put ?_ hti; id_same)
      | (with_reducible refine nodup_put ?_ hN; id_same)
      | simp only [emit_tasks, leftFrom_tasks])
  · simp only [↓reduceIte]
    repeat' split
    all_goals first
      | exact hForward
      | (try simp only [emit_tasks]); exact hr

theorem tellStuckMergeState_tasks (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    (tellStuckMergeState st t row rd).s.tasks = st.s.tasks := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals rfl

set_option backward.split false in
theorem ids_applyRound (st : Stepping) (ti : Nat) (row : Row) (before rd : Round) (c : Handoff)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (applyRound st ti row before rd c n w).s.tasks = ids st.s.tasks := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  unfold applyRound stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | with_reducible rfl
    | (rw [ids_returnWork _ _ _ _ _ _ _ (by rw [hrt]; exact hN) (by rw [hrt]; exact hti), hrt])
    | (rw [ids_moveOn _ _ _ _ _ (by rw [hat]; exact hN) (by rw [hat]; exact hti), hat])
    | (rw [openRound_tasks, tellRejection_tasks, hrt])
    | (rw [openRound_tasks, hat])
    | (rw [openRound_tasks, tellStuckMergeState_tasks])
    | (rw [openRound_tasks]; rfl)
    | (rw [openRound_tasks])
    | rfl

theorem ids_settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (settleRound st ti row before at' c n w).s.tasks = ids st.s.tasks :=
  ids_applyRound st ti row before _ c n w hN hti

/-- What the report path's steppings keep: who waits for attestation, and with distinct ids, the ids. -/
theorem ReachAt.reached {t : Core.Time} {X : Stepping} (hT : Taken s r) (h : ReachAt s t r X) :
    Waits s r X.s.tasks ∧ (C5Frames.DistinctTasks s → ids X.s.tasks = ids s.tasks) := by
  have hf := (OfTask.bools hT.1.1.1).2.1
  have hlt := (C5Frames.taskIndex_found hf).1
  induction h with
  | pre hp => exact ⟨hp.kept.waits, fun _ => hp.kept.ids⟩
  | moveOn c n w hp =>
    have hk := hp.kept
    refine ⟨waits_moveOn hk.waits hk.srcAt, fun hd => (ids_moveOn _ _ _ _ _ ?_ ?_).trans hk.ids⟩
    · show (List.map _ _).Nodup
      rw [hk.ids]; exact hd
    · rw [SettleFrame.length_of_ids hk.ids]; exact hlt
  | returnWork c reason n w hp =>
    have hk := hp.kept
    refine ⟨waits_returnWork hk.waits hk.srcAt, fun hd => (ids_returnWork _ _ _ _ _ _ _ ?_ ?_).trans hk.ids⟩
    · show (List.map _ _).Nodup
      rw [hk.ids]; exact hd
    · rw [SettleFrame.length_of_ids hk.ids]; exact hlt
  | settleRound row before at' c n w hp =>
    have hk := hp.kept
    refine ⟨waits_settleRound hk.waits hk.srcAt, fun hd => (ids_settleRound _ _ _ _ _ _ _ _ ?_ ?_).trans hk.ids⟩
    · show (List.map _ _).Nodup
      rw [hk.ids]; exact hd
    · rw [SettleFrame.length_of_ids hk.ids]; exact hlt
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-! ## The axioms check, at the end: `#print axioms` waits for the proof it reads, and so would every command
after it. -/

/-- info: 'Workflow.C5Reach.report_takenAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_takenAt

end Workflow.C5Reach
