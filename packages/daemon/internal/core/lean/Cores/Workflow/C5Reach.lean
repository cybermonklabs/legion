import Cores.Workflow.C5Frames
import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.Rows.Return
import Cores.Workflow.TestingFrame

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
  | pullRequest {st : Stepping} (T : Task) (commit : String) (pr : PullRequest) : Pre s t r st →
      Pre s t r (tellPullRequestAtAnotherHead st T commit pr)
  | ciDefects {st : Stepping} : Pre s t r st →
      Pre s t r (reportCIMergedDefects st (Case.task s r) r).2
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
  | testing {st : Stepping} : statesDecide r = true → Pre s t r st →
      ReachAt s t r (decideTesting st (Case.index s r) testingCauseReport).2
  | ciReview {st : Stepping} : Pre s t r st →
      ReachAt s t r (ciReviewResult st (Case.task s r).id)
  | plain {st : Stepping} (f : Effect) : Quiet f → ReachAt s t r st → ReachAt s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : ReachAt s t r a → ReachAt s t r b →
      ReachAt s t r (if p then a else b)

private theorem reachAt_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → ReachAt s t r a) (hb : ¬ p → ReachAt s t r b) : ReachAt s t r (if p then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

/-- The output of a taken report: some stepping `ReachAt` reaches, after the attestations settle. -/
def FinishesAt (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, ReachAt s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesAt_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → FinishesAt s t r a.run) (hb : ¬p → FinishesAt s t r b.run) :
    FinishesAt s t r (if p then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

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
    if !pre && inner.getAppFn.constName? == some ``Workflow.decideTesting then
      return ← `(tactic| apply ReachAt.testing)
    if pre && inner.getAppFn.constName? == some ``Workflow.reportCIMergedDefects then
      return ← `(tactic| apply Pre.ciDefects)
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine Pre.plain' (f := $f) ?_ (quiet_of rfl))
    else `(tactic| refine ReachAt.plain' (f := $f) ?_ (quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply Pre.ite)
    | some ``ite, false => `(tactic| refine reachAt_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply ReachAt.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply ReachAt.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply ReachAt.settleRound)
    | some ``Workflow.ciReviewResult, false => `(tactic| apply ReachAt.ciReview)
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
  obtain ⟨l1, l2, l3, l4, l5, l6⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, hJ.1.1.primary, fc,
    l1, l3, l4, l5, l6, fwk]
  repeat' (first | intro _ | with_reducible apply finishesAt_ite)
  all_goals first | with_reducible apply finishesAt_settle | with_reducible apply finishesAt_settle'
  all_goals repeat' reach_at_step
  all_goals first
    | (apply Pre.base'; rfl)
    | (rename_i hSerial
       simp only [Bool.and_eq_true] at hSerial
       first | exact hSerial.2.1 | exact hSerial.2.1.1 | exact hSerial.1.1.2)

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
  obtain ⟨l1, l2, l3, l4, l5, l6⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3,
    hJ.1.1.primary, fc, l1, l3, l4, l5, l6, fwk, hlf]
  repeat' (first | intro _ | with_reducible apply finishesAt_ite)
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

theorem reportCIMergedDefects_kept {s : State} {st : Stepping} {t : Task} {r : Report} (h : Kept s st) :
    Kept s (reportCIMergedDefects st t r).2 := by
  unfold reportCIMergedDefects
  split
  · unfold ciMergedDefects
    simp only [Id.run_bind, Id.run_pure]
    generalize hp : (forIn r.failedTasks (st, true) _ : Id (Stepping × Bool)) = p
    have hp' : Kept s p.1 := by
      rw [← hp]
      refine forIn_keep (fun q : Stepping × Bool => Kept s q.1) h ?_
      intro _ _ q hq
      repeat' split
      all_goals exact hq
    cases p
    exact hp'
  · exact h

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
  | pullRequest T commit pr _ ih => exact ih
  | ciDefects _ ih => exact reportCIMergedDefects_kept ih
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

abbrev passAttested_at := SettleFrame.passAttested_at
abbrev passRecorded_at := SettleFrame.passRecorded_at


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
    | with_reducible refine Waits.set' ?_ (fun _ => by waitok)
    | dsimp only [putTask])

abbrev passAttested_clears := SettleFrame.passAttested_clears


set_option backward.split false in
theorem waits_moveOnPrimary {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (moveOnPrimary st ti c n w).s.tasks := by
  have hp := waits_passAttested h hs
  have hc := passAttested_clears st ti
  unfold moveOnPrimary
  dsimp only [Id.run, pure, bind]
  generalize passAttested st ti = p at hp hc ⊢
  obtain ⟨held, P⟩ := p
  dsimp only at hp hc ⊢
  cases held
  · have hw := hc rfl
    try simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [emit_tasks, tellEnded_tasks, forget_tasks, mootOwed_tasks])
    all_goals first
      | (refine waits_enter ?_ (WaitOK.of_wait (by dsimp only; rw [hw]; decide))
         dsimp only [putTask]
         exact hp.set (WaitOK.of_wait (by dsimp only; rw [hw]; decide)))
      | (dsimp only [putTask]; exact hp.set (WaitOK.of_state (by dsimp only; exact doneState_ne _ _)))
  · try simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hp

private theorem waits_returnAfterCI {st : Stepping} {ti : Nat} {t : Task} {target : Int64} {reason : String}
    (h : Waits s r st.s.tasks) : Waits s r (returnAfterCI st ti t target reason).s.tasks := by
  let T := { t with «at» := target, wait := "", state := TaskRunning, pass := t.pass + 1 }
  let q := { st with s.tasks := putTask st.s.tasks ti T }
  change Waits s r (enter q T true default reason default).s.tasks
  have hw : T.wait ≠ WaitAttestation := by change ("" : String) ≠ WaitAttestation; decide
  exact waits_enter (h.set (WaitOK.of_wait hw)) (WaitOK.of_wait hw)

private theorem waits_resumeCIPass {st : Stepping} {ti : Nat} {c : Handoff}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (resumeCIPass st ti c).s.tasks := by
  let T := { st.s.tasks.getD ti default with wait := "" }
  let q := { st with s.tasks := putTask st.s.tasks ti T }
  change Waits s r (moveOnPrimary q ti c default default).s.tasks
  have hw : T.wait ≠ WaitAttestation := by change ("" : String) ≠ WaitAttestation; decide
  exact waits_moveOnPrimary (h.set (WaitOK.of_wait hw)) (hs.put rfl ⟨rfl, rfl⟩)

private theorem waits_afterCIFix {st : Stepping} {ti : Nat} {worked : StepRecord}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti)
    (hw : (st.s.tasks.getD ti default).wait ≠ WaitAttestation) :
    Waits s r (afterCIFix st ti worked).s.tasks := by
  simp only [afterCIFix, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure]
  set t := st.s.tasks.getD ti default
  set f := t.ciFix.getD default
  set ready := f.endHead != "" && (f.deferred || t.wait == WaitCI || t.state == TaskPassed || waitsAtMergeGate t)
  set target := if !ready then 0 else
    if (f.head != f.endHead || f.received) && isStepPlace t (f.place + 1)
    then earlierCIPlace f.returnTo (f.place + 1) else f.returnTo
  set q := if worked.entry > 0 then (emit st { (default : Effect) with kind := EffectEndStep,
    step := if worked.result == ResultFailed then { worked with returnedTo := target } else worked }).2 else st
  have hq : q.s.tasks = st.s.tasks := by unfold q; split <;> rfl
  have hQ : Waits s r q.s.tasks := hq.symm ▸ h
  split
  · exact hQ
  · split
    · split <;> exact waits_returnAfterCI hQ
    · let put (u : Task) := { q with s.tasks := putTask q.s.tasks ti u }
      have land (u : Task) (hWait : u.wait = t.wait) : Waits s r (put u).s.tasks :=
        hQ.set (WaitOK.of_wait (by rw [hWait]; exact hw))
      have resume (u : Task) (hWait : u.wait = t.wait) (hId : u.id = t.id) (hAt : u.«at» = t.«at») :
          Waits s r (resumeCIPass (put u) ti f.stepReport).s.tasks :=
        waits_resumeCIPass (land u hWait) ((hs.same hq).put rfl ⟨by rw [hq]; exact hId, by rw [hq]; exact hAt⟩)
      split <;> split <;> first | exact resume _ rfl rfl rfl | exact land _ rfl

private theorem ciTell_tasks (x : Stepping) (p : Int64) (t : Task) (why : String) :
    (ciTell x p t why).s.tasks = x.s.tasks := by
  unfold ciTell
  cases stepAt t p with
  | mk _ ok => cases ok <;> rfl

private theorem waits_deferCI {st next : Stepping} {ti : Nat} {target : Int64} {c : Handoff} {w : StepRecord}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) (he : deferCITransition st ti target c w = some next) :
    Waits s r next.s.tasks := by
  have finish (x : Stepping) (hx : x.s.tasks = st.s.tasks) (u : Task) (hid : u.id = (st.s.tasks.getD ti default).id)
      (hat : u.«at» = (st.s.tasks.getD ti default).«at») (hw : u.wait = WaitCI) (W : StepRecord) :
      let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks ti u } u.id
      Waits s r (afterCIFix q ti W).s.tasks := by
    dsimp only
    let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks ti u } u.id
    have ht : q.s.tasks = putTask st.s.tasks ti u := by rw [Rows.forgetRunningAgent_tasks, hx]
    have hq : Waits s r q.s.tasks := by rw [ht]; exact h.set (WaitOK.of_wait (by rw [hw]; decide))
    have hsrc : SrcAt s r q ti := hs.put ht ⟨hid, hat⟩
    have hWait : (q.s.tasks.getD ti default).wait ≠ WaitAttestation := by
      rw [ht]
      by_cases hlt : ti < st.s.tasks.length
      · rw [putTask, SettleFrame.getD_set_self hlt, hw]; decide
      · rw [putTask, List.set_eq_of_length_le (Nat.le_of_not_gt hlt)]
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hlt), Option.getD_none]
        change ("" : String) ≠ WaitAttestation
        decide
    exact waits_afterCIFix hq hsrc hWait
  cases hf : (st.s.tasks.getD ti default).ciFix with
  | none =>
    simp only [deferCITransition, hf, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure] at he
    contradiction
  | some f =>
    by_cases hz : target = 0
    · subst target
      rw [SettleFrame.deferCIPass_eq st ti c w f hf] at he
      dsimp only at he
      split at he
      · contradiction
      · rw [← Option.some.inj he]
        exact finish st rfl _ rfl rfl rfl w
    · rw [SettleFrame.deferCIReturn_eq st ti target c w f hz hf] at he
      dsimp only at he
      rw [← Option.some.inj he]
      let t := st.s.tasks.getD ti default
      let q := if (target == f.place && f.endHead == "") && f.entry > 0
        then ciTell st f.place t (ciReportText c) else st
      have hq : q.s.tasks = st.s.tasks := by
        unfold q
        split
        · exact ciTell_tasks _ _ _ _
        · rfl
      exact finish q hq _ rfl rfl rfl { w with result := ResultFailed }

private theorem ciOwner_tasks (x : Stepping) (t : Task) (head check detail : String) :
    (ciOwner x t head check detail).s.tasks = x.s.tasks := by
  unfold ciOwner
  split <;> rfl

private theorem waits_wakeCIAttester {st : Stepping} {ti : Nat} {t : Task} {p : Int64} {why : String}
    (h : Waits s r st.s.tasks) : Waits s r (wakeCIAttester st ti t p why).s.tasks := by
  rw [wakeCIAttester, ciTell_tasks]
  exact waits_enter (h.set (WaitOK.of_wait (by decide))) (WaitOK.of_wait (by decide))

private theorem waits_addFixChecks {st : Stepping} {ti : Nat} {f : CIFix} {t : Task} {failed : List String}
    (h : Waits s r st.s.tasks) (ht : WaitOK s r t) : Waits s r (addFixChecks st ti f t failed).s.tasks := by
  unfold addFixChecks
  simp only [Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_pure, Rows.id_bind]
  generalize hf : (forIn failed (st, f) _ : Id (Stepping × CIFix)) = p
  have hp : p.1.s.tasks = st.s.tasks := by
    rw [← hf]
    refine forIn_keep (fun q : Stepping × CIFix => q.1.s.tasks = st.s.tasks) rfl ?_
    rintro _ _ ⟨q, fix⟩ hq
    simp only [Rows.id_pure, Rows.id_run, Rows.id_bind]
    repeat' split
    all_goals first | exact hq | (simp only [ciTell_tasks]; exact hq)
  obtain ⟨q, fix⟩ := p
  dsimp only at hp ⊢
  have hq : Waits s r q.s.tasks := by rw [hp]; exact h
  split
  · exact hq.set ht
  · split
    · exact hq.set ht
    · rw [Rows.owe_tasks, Rows.rememberRunningAgent_tasks]
      exact (hq.set ht).set ht

private theorem waits_ciAttester {st : Stepping} {ti : Nat} {t : Task} {head : String}
    {failed : List String} {finished : Bool} (h : Waits s r st.s.tasks) :
    Waits s r (ciAttester st ti t head failed finished).s.tasks := by
  unfold ciAttester
  simp only [Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_pure, Rows.id_bind]
  generalize hf : (forIn failed (st, ([] : List String)) _ : Id (Stepping × List String)) = p
  have hp : Waits s r p.1.s.tasks := by
    rw [← hf]
    refine forIn_keep (fun q : Stepping × List String => Waits s r q.1.s.tasks) h ?_
    rintro _ _ ⟨q, fresh⟩ hq
    simp only [Rows.id_pure, Rows.id_run, Rows.id_bind]
    repeat' split
    all_goals first | exact hq | (simp only [ciOwner_tasks]; exact hq)
  obtain ⟨q, fresh⟩ := p
  dsimp only at hp ⊢
  split
  · exact hp
  · split
    · exact hp
    · generalize hg : (forIn fresh q _ : Id Stepping) = g
      have hG : Waits s r g.s.tasks := by
        rw [← hg]
        exact forIn_keep (fun q : Stepping => Waits s r q.s.tasks) hp (fun _ _ _ hq => hq)
      split
      · exact waits_wakeCIAttester hG
      · rw [ciTell_tasks]
        exact hG

private theorem foldl_tasks_same {α : Type} (l : List α) (f : Stepping → α → Stepping)
    (h : ∀ x a, (f x a).s.tasks = x.s.tasks) (x : Stepping) : (l.foldl f x).s.tasks = x.s.tasks := by
  induction l generalizing x with
  | nil => rfl
  | cons a l ih => exact (ih (f x a)).trans (h x a)

private theorem tellCIStepFailures_tasks (x : Stepping) (t : Task) (head : String) (place entry : Int64)
    (failed : List String) : (tellCIStepFailures x t head place entry failed).s.tasks = x.s.tasks := by
  unfold tellCIStepFailures
  apply foldl_tasks_same
  intro q check
  dsimp only
  split <;> simp only [ciTell_tasks]

private theorem waits_settleTaskCIWithoutFix {st : Stepping} {ti : Nat} {t : Task} {head : String}
    {failed : List String} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) (ht : WaitOK s r t) :
    Waits s r (settleTaskCIWithoutFix resumeCIPass st ti t head failed).s.tasks := by
  unfold settleTaskCIWithoutFix
  simp only [Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_pure, Rows.id_bind]
  by_cases hEmpty : failed.isEmpty = true
  · rw [if_pos hEmpty]
    split
    · exact waits_resumeCIPass h hs
    · exact h
  · rw [if_neg hEmpty]
    let step := (stepAt t t.«at»).1
    let finished := t.state == TaskPassed || t.wait == WaitCI || waitsAtMergeGate t
    let first := (t.line.findIdx? (·.implements)).elim 0 (fun n => Int64.ofNat (n + 1))
    by_cases hOwner : (step.phase == Retro || step.phase == Merging) = true
    · rw [if_pos hOwner, foldl_tasks_same _ _ (fun _ _ => ciOwner_tasks _ _ _ _ _)]
      exact h
    · rw [if_neg hOwner]
      by_cases hImplement : (step.implements && !finished) = true
      · rw [if_pos hImplement, tellCIStepFailures_tasks]
        exact h
      · rw [if_neg hImplement]
        by_cases hFirst : (first == 0) = true
        · rw [if_pos hFirst]
          exact waits_ciAttester h
        · rw [if_neg hFirst]
          by_cases hStart : (finished || (t.«at» > first && isStepPlace t t.«at»)) = true
          · rw [if_pos hStart]
            generalize hf : (forIn failed (st, ([] : List String)) _ : Id (Stepping × List String)) = p
            have hp : Waits s r p.1.s.tasks := by
              rw [← hf]
              refine forIn_keep (fun q : Stepping × List String => Waits s r q.1.s.tasks) h ?_
              rintro _ _ ⟨q, fresh⟩ hq
              simp only [Rows.id_pure, Rows.id_run, Rows.id_bind]
              repeat' split
              all_goals first | exact hq | (simp only [ciOwner_tasks]; exact hq)
            obtain ⟨q, fresh⟩ := p
            simp only [Rows.id_pure, Rows.id_run, Rows.id_bind, Prod.fst, Prod.snd] at hp ⊢
            split
            · exact hp
            · let f : CIFix := { (default : CIFix) with place := first, head, claim := claimOf q.s t first }
              have hA := waits_addFixChecks (ti := ti) (f := f) (failed := fresh) hp ht
              repeat' split
              all_goals simpa only [ciTell_tasks] using hA
          · rw [if_neg hStart]
            exact h

private theorem waits_settleTaskCI {st : Stepping} {ti : Nat}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (settleTaskCI resumeCIPass st ti (st.s.tasks.getD ti default)).s.tasks := by
  let t := st.s.tasks.getD ti default
  change Waits s r (settleTaskCI resumeCIPass st ti t).s.tasks
  cases hf : t.ciFix with
  | none =>
    simp only [settleTaskCI, hf]
    exact waits_settleTaskCIWithoutFix h hs (h.getD ti)
  | some f =>
    simp only [settleTaskCI, hf]
    split
    · exact h
    · split
      · split
        · exact waits_returnAfterCI h
        · exact waits_settleTaskCIWithoutFix (h.set (h.getD ti)) (hs.put rfl ⟨rfl, rfl⟩) (h.getD ti)
      · split
        · exact waits_addFixChecks h (h.getD ti)
        · rw [tellCIStepFailures_tasks]
          exact h

theorem waits_moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (moveOn st ti c n w).s.tasks := by
  rw [SettleFrame.moveOn_cases]
  let W := if w.result == "" then { w with result := ResultPassed } else w
  change Waits s r (match moveOnCI st ti c n W with | some q => q | none => moveOnPrimary st ti c n W).s.tasks
  cases he : deferCITransition st ti 0 c W with
  | some q => simpa only [moveOnCI, he] using waits_deferCI h hs he
  | none =>
    simp only [moveOnCI, he]
    split
    · let T := st.s.tasks.getD ti default
      let Q := parkCIPass st ti T n W
      have hQ : Q.s.tasks = putTask st.s.tasks ti { T with wait := WaitCI } := by
        unfold Q parkCIPass
        simp only [Rows.ite_s_tasks, Rows.emit_tasks, Rows.tellEnded_tasks, Rows.forgetRunningAgent_tasks, ite_self]
      exact waits_settleTaskCI (by rw [hQ]; exact h.set (WaitOK.of_wait (by decide))) (hs.put hQ ⟨rfl, rfl⟩)
    · exact waits_moveOnPrimary h hs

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

theorem returnedInput_wait (s' : State) (id : String) : (returnedInput s' id).wait = "" := rfl

theorem waits_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {id : String}
    (h : Waits s r p.s.tasks) : Waits s r (returnInputStep p t row c id).s.tasks := by
  unfold returnInputStep
  dsimp only
  split
  · exact h
  · have hw := returnedInput_wait p.s id
    generalize returnedInput p.s id = mv at hw ⊢
    have hqt := leftFrom_tasks p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
    generalize leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) = q at hqt ⊢
    have h1 : Waits s r (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 mv } mv true c ""
        default).s.tasks :=
      waits_enter (by rw [hqt]; exact h.set (WaitOK.of_wait (by rw [hw]; decide))) (WaitOK.of_wait (by rw [hw]; decide))
    generalize enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 mv } mv true c "" default
      = P at h1 ⊢
    obtain ⟨ws, hws⟩ := markAgentWait_eq
      { P with effects := (oweFailedFrom P.effects q.effects.length id (returnWhy p.s t row id)) }
      q.effects.length id (returnWhy p.s t row id)
    rw [hws]
    exact h1

/-- The hold of a task for a verifying writes its wait, which is no wait for attestation. -/
theorem waits_waitVerifying {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks) :
    Waits s r (waitVerifying st ti).s.tasks := by
  rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e]
  · exact h
  · exact h.set (WaitOK.of_wait (by show WaitVerifying ≠ WaitAttestation; decide))

theorem waits_returnAttested {st : Stepping} {ti : Nat} {c : Handoff}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (returnAttested st ti c).2.s.tasks := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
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
  cases hD : deferCITransition st ti (returnPlace (st.s.tasks.getD ti default) rt) c w
  case some next =>
    rw [Rows.returnWork_deferred _ _ _ _ _ _ _ _ hD]
    exact waits_deferCI h hs hD
  simp only [returnWork, hD, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure]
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
      | with_reducible refine forIn_keep (fun q : Stepping => Waits s r q.s.tasks) ?_ (fun _ _ q hq => hq)
      | with_reducible refine forIn_keep' (fun q : Stepping => Waits s r q.s.tasks) ?_ ?_
      | (intro _ _ q hq; exact hq)
      | with_reducible refine waits_enter ?_ (by waitok)
      | with_reducible refine Waits.set' ?_ (fun _ => by waitok)
      | simp only [emit_tasks, putTask, leftFrom_tasks])
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hr

theorem waits_tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {rd : Round} (h : Waits s r st.s.tasks) :
    Waits s r (tellStuckMergeState st t row rd).s.tasks := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals waits_close

set_option backward.split false in
theorem waits_settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (settleRound st ti row before at' c n w).s.tasks := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  unfold settleRound stuckRound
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
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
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

theorem ids_moveOn (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (moveOn st ti c n w).s.tasks = ids st.s.tasks :=
  (SettleFrame.moveOn_frame st ti c n w hti hN).1.1.2.2.1

set_option backward.split false in
theorem ids_returnWork (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (returnWork st ti rt c reason n w).s.tasks = ids st.s.tasks := by
  have hr := ids_returnAttested st ti c hN
  cases hD : deferCITransition st ti (returnPlace (st.s.tasks.getD ti default) rt) c w
  case some next =>
    rw [Rows.returnWork_deferred _ _ _ _ _ _ _ _ hD]
    exact (SettleFrame.deferCI_frame _ _ _ _ _ _ hti hN hD).1.2.2.1
  simp only [returnWork, hD, Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure]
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
      | with_reducible refine forIn_keep' (fun q : Stepping => ids q.s.tasks = ids P.s.tasks) ?_ ?_
      | (intro _ _ q hq; exact hq)
      | with_reducible refine Eq.trans (ids_enter ?_ ?_) ?_
      | (with_reducible refine ids_put ?_ ?_; id_same)
      | (with_reducible refine found_put ?_ hti; id_same)
      | (with_reducible refine nodup_put ?_ hN; id_same)
      | simp only [emit_tasks, leftFrom_tasks])
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hr

theorem tellStuckMergeState_tasks (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    (tellStuckMergeState st t row rd).s.tasks = st.s.tasks := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals rfl

set_option backward.split false in
theorem ids_settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (settleRound st ti row before at' c n w).s.tasks = ids st.s.tasks := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  unfold settleRound stuckRound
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

/-- What the report path keeps: who waits for attestation, and with distinct ids, the ids. -/
private def Reached (s : State) (r : Report) (q : Stepping) : Prop :=
  Waits s r q.s.tasks ∧ (C5Frames.DistinctTasks s → ids q.s.tasks = ids s.tasks)

private theorem Reached.of_tasks {a b : Stepping} (h : Reached s r a) (ht : b.s.tasks = a.s.tasks) :
    Reached s r b := by
  unfold Reached
  rw [ht]
  exact h

private theorem reached_testing {st : Stepping} {ti : Nat} (hs : SrcAt s r st ti) :
    TestingFrame.Keeps (Reached s r) st ti where
  emit _ _ _ h := h.of_tasks rfl
  told _ _ h := h.of_tasks rfl
  bounds _ _ h := h.of_tasks rfl
  evidence q row entry fails _ h := h.of_tasks (TestingFrame.settleTesterEvidence_tasks q ti row entry fails)
  movedAt _ _ h := h.of_tasks rfl
  moveOn q _ _ _ hq hS _ h := by
    have hl : ti < q.s.tasks.length := by rw [hq]; exact TestingFrame.standing_lt hS
    exact ⟨waits_moveOn h.1 (hs.same hq), fun hd =>
      (ids_moveOn _ _ _ _ _ (by rw [h.2 hd]; exact hd) hl).trans (h.2 hd)⟩
  returnWork q _ _ _ _ _ hq hS _ _ _ h := by
    have hl : ti < q.s.tasks.length := by rw [hq]; exact TestingFrame.standing_lt hS
    exact ⟨waits_returnWork h.1 (hs.same hq), fun hd =>
      (ids_returnWork _ _ _ _ _ _ _ (by rw [h.2 hd]; exact hd) hl).trans (h.2 hd)⟩

private theorem reached_ciReview {st : Stepping} {ti : Nat} {task : String}
    (h : Reached s r st) (hsrc : SrcAt s r st ti)
    (hIndex : (taskIndex st.s.tasks task).1 = ti) (hi : ti < st.s.tasks.length) :
    Reached s r (ciReviewResult st task) := by
  have hApprove := (approveAttestation_shape st (st.s.tasks.getD ti default)
    (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at» Reviewer)).1
  have hTasks : (approveAttestation st (st.s.tasks.getD ti default)
    (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at» Reviewer)).2.s.tasks =
      st.s.tasks := by rw [hApprove.2]
  unfold ciReviewResult
  generalize taskIndex st.s.tasks task = p at hIndex ⊢
  obtain ⟨j, ok⟩ := p
  dsimp only at hIndex
  subst j
  simp only [Id.run_bind, Id.run_pure, Rows.id_run, Rows.id_bind, Rows.id_pure]
  repeat' split
  all_goals first
    | exact h
    | exact h.of_tasks hTasks
    | refine ⟨waits_moveOn (by rw [hTasks]; exact h.1) (hsrc.same hTasks), fun hd => ?_⟩
      exact (ids_moveOn _ _ _ _ _ (by rw [hTasks, h.2 hd]; exact hd)
        (by rwa [hTasks])).trans (by rw [hTasks]; exact h.2 hd)
    | exact ⟨waits_returnWork h.1 hsrc, fun hd =>
        (ids_returnWork _ _ _ _ _ _ _ (by rw [h.2 hd]; exact hd) hi).trans (h.2 hd)⟩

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
  | @testing st _ hp =>
    have hk := hp.kept
    exact TestingFrame.decideTesting_keeps (reached_testing hk.srcAt) ⟨hk.waits, fun _ => hk.ids⟩ testingCauseReport
  | @ciReview st hp =>
    have hk := hp.kept
    have hId : (Case.task s r).id = scopeTask s r := SettleFrame.taskIndex_found hf
    have hIx : (taskIndex st.s.tasks (Case.task s r).id).1 = Case.index s r := by
      rw [hId, C5Frames.taskIndex_ids hk.ids]
    exact reached_ciReview ⟨hk.waits, fun _ => hk.ids⟩ hk.srcAt hIx
      (by rw [SettleFrame.length_of_ids hk.ids]; exact hlt)
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-! ## The axioms check, at the end: `#print axioms` waits for the proof it reads, and so would every command
after it. -/

/-- info: 'Workflow.C5Reach.report_takenAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_takenAt

end Workflow.C5Reach
