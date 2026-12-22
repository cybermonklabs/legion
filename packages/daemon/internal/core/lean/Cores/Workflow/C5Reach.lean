import Cores.Workflow.C5Frames
import Cores.Workflow.ProofsSettle
import Cores.Workflow.ProofsReturn
import Cores.Workflow.Rows.Return

/-! # C5Reach: what rule 17 does with a taken report, with the task it moves

`ProofsBase.Reach` admits a move of any task. `ReachAt` is the same set of steppings with the move
fixed to the report's own task (`Case.index s r`) and a failing report's return to the report's own
`returnTo`, each applied to a stepping `Pre` reaches, which moves no task. `reportOn_takenAt` shows a
taken report's output read on the input is a `ReachAt` stepping, settled, and `reportOn_takenAtUnder` one read under a
group's take (a member's report). `Pre.places` shows a `Pre` stepping keeps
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
  | base {st : Stepping} (row : Row) (g : Option GroupTake) : st = takenWith s t r row g → Pre s t r st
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
  | ite {a b : Stepping} {p : Prop} [Decidable p] : Pre s t r a → Pre s t r b → Pre s t r (if p then a else b)

/-- What rule 17 does with a taken report: at most one move, of the report's own task. -/
inductive ReachAt (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : Pre s t r st → ReachAt s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : Pre s t r st →
      (st.s.tasks.getD (Case.index s r) default).state = TaskRunning →
      ReachAt s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      Pre s t r st → (st.s.tasks.getD (Case.index s r) default).state = TaskRunning →
      ReachAt s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : Pre s t r st → (st.s.tasks.getD (Case.index s r) default).state = TaskRunning →
      ReachAt s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → ReachAt s t r st → ReachAt s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : ReachAt s t r a → ReachAt s t r b →
      ReachAt s t r (if p then a else b)

/-- The output of a taken report: some stepping `ReachAt` reaches, after the attestations settle. -/
def FinishesAt (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, ReachAt s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesAt_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id Stepping} (ha : FinishesAt s t r (Id.run a).out) (hb : FinishesAt s t r (Id.run b).out) :
    FinishesAt s t r (Id.run (if p then a else b)).out := by
  split
  · exact ha
  · exact hb

theorem finishesAt_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAt s t r (Id.run (pure (reportOn.settleStep st) : Id Stepping)).out := ⟨st, h, rfl⟩

theorem finishesAt_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAt s t r (reportOn.settleStep st).out := ⟨st, h, rfl⟩

/-- What a taken report read under a group's take finishes with: some stepping `ReachAt` reaches, the settle owed to
the take (`ProofsBase.FinishesUnder`). -/
def FinishesAtUnder (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, ReachAt s t r st ∧ out = st.out

theorem finishesAtUnder_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id Stepping} (ha : FinishesAtUnder s t r (Id.run a).out) (hb : FinishesAtUnder s t r (Id.run b).out) :
    FinishesAtUnder s t r (Id.run (if p then a else b)).out := by
  split
  · exact ha
  · exact hb

theorem finishesAtUnder_owed {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAtUnder s t r (Id.run (pure (reportOn.settleOwed st) : Id Stepping)).out := ⟨st, h, rfl⟩

theorem finishesAtUnder_owed' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAtUnder s t r (reportOn.settleOwed st).out := ⟨st, h, rfl⟩

theorem Pre.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {g : Option GroupTake} (row : Row)
    (h : st = takenWith s t r row g) : Pre s t r st := Pre.base row g h

theorem Pre.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : Pre s t r st)
    (hq : Quiet f) : Pre s t r (emit st f).2 := Pre.plain f hq h

theorem ReachAt.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : ReachAt s t r st) (hq : Quiet f) : ReachAt s t r (emit st f).2 := ReachAt.plain f hq h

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
  | base row g h =>
    subst h
    simp [Kept, takenWith, closeOwed_eq]
  | keep ti kept _ ih => exact keepAttestations_kept ih ti r kept
  | merger entry _ ih => exact ih
  | plain f _ _ ih => exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => exact tellLateReview_kept ih ti entry c row
  | pullRequest T commit pr _ ih => exact ih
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

private theorem Pre.running {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (h : Pre s t r st) (hr : (Case.task s r).state = TaskRunning) :
    (st.s.tasks.getD (Case.index s r) default).state = TaskRunning := by
  let i := Case.index s r
  have hs : (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := by
    have h1 := congrArg (fun l => l[i]?) h.kept.1
    simp only [Places, List.getElem?_map] at h1
    rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
    cases ha : st.s.tasks[i]? <;> cases hb : s.tasks[i]? <;> simp_all
  exact hs.trans hr

private theorem standing_no_move (T : Task) (hr : T.state ≠ TaskRunning) (hp : T.state ≠ TaskPassed) :
    (standing T == Planning || standing T == Retro) = false ∧ (standing T == Implementing) = false ∧
    (standing T == Testing || standing T == StepPhase) = false ∧ (standing T == Reviewing) = false := by
  have h : (T.state == TaskRunning || T.state == TaskPassed) = false :=
    Bool.or_eq_false_iff.mpr ⟨beq_eq_false_iff_ne.mpr hr, beq_eq_false_iff_ne.mpr hp⟩
  simp only [standing, h, Bool.false_eq_true, ↓reduceIte]
  by_cases hh : (T.state == TaskHeldForChildren || T.state == TaskHeld) = true
  · simp only [hh, ↓reduceIte] <;> decide
  by_cases hc : (T.state == TaskAwaitingChildren) = true
  · simp only [hh, hc, ↓reduceIte] <;> decide
  by_cases hv : (T.state == TaskVerifying) = true <;> simp only [hh, hc, hv, ↓reduceIte] <;> decide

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
    | some ``Workflow.moveOn, false => `(tactic|
        refine (fun hp => ReachAt.moveOn _ _ _ hp (Pre.running hp (by assumption))) ?_)
    | some ``Workflow.returnWork, false => `(tactic|
        refine (fun hp => ReachAt.returnWork _ _ _ _ hp (Pre.running hp (by assumption))) ?_)
    | some ``Workflow.settleRound, false => `(tactic|
        refine (fun hp => ReachAt.settleRound _ _ _ _ _ _ hp (Pre.running hp (by assumption))) ?_)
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

-- The second unfolding of `reportOn` carries the first's facts into a longer term; it needs the room.
set_option maxHeartbeats 2000000 in
/-- `reportOn_takenAt` where the report is of the task's current run. -/
theorem reportOn_takenAt_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    FinishesAt s t r (reportOn { s, effects := [], «at» := t } r).out := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  have noMove (hn : (Case.task s r).state ≠ TaskRunning) :=
    standing_no_move (Case.task s r) hn (beq_eq_false_iff_ne.mp g3)
  by_cases hrun : (Case.task s r).state = TaskRunning
  all_goals simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  all_goals simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Option.isSome_none, Option.any_none, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7,
    l8, fwk]
  all_goals try simp only [(noMove hrun).1, (noMove hrun).2.1, (noMove hrun).2.2.1,
    (noMove hrun).2.2.2, Bool.false_eq_true, ↓reduceIte]
  all_goals repeat' (with_reducible apply finishesAt_ite)
  all_goals first | with_reducible apply finishesAt_settle | with_reducible apply finishesAt_settle'
  all_goals repeat' reach_at_step
  all_goals (apply Pre.base'; rfl)

set_option maxHeartbeats 1000000 in
/-- `reportOn_takenAt` where the report is not of the task's current run. -/
theorem reportOn_takenAt_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesAt s t r (reportOn { s, effects := [], «at» := t } r).out := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Option.isSome_none, Option.any_none, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7,
    l8, fwk, hlf]
  repeat' (with_reducible apply finishesAt_ite)
  all_goals first | with_reducible apply finishesAt_settle | with_reducible apply finishesAt_settle'
  all_goals repeat' reach_at_step
  all_goals (apply Pre.base'; rfl)

/-- A taken report read on the input, with no group's take (`report`'s branch of a report of no member,
`C5Frames.report_branches`): a `ReachAt` stepping, settled. Its two cases are separate lemmas, so they elaborate in
parallel. -/
theorem reportOn_takenAt {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    FinishesAt s t r (reportOn { s, effects := [], «at» := t } r).out := by
  by_cases hC : Current s r
  · exact reportOn_takenAt_current h hC
  · exact reportOn_takenAt_left h hC

/-- A taken report of a task in no group reaches the same settled stepping as its report body. -/
theorem report_takenAt {s : State} {t : Core.Time} {r : Report} (hG : grouped (Case.task s r) = false)
    (h : Taken s r) : FinishesAt s t r (report s t r) := by
  rw [report_serial hG]
  exact reportOn_takenAt h

set_option maxHeartbeats 2000000 in
/-- `reportOn_takenAt_current` under the take of a group: the settle is owed to the take. -/
theorem reportOn_takenAtUnder_current {s : State} {t : Core.Time} {r : Report} (g : GroupTake)
    (h : Taken s r) (hC : Current s r) :
    FinishesAtUnder s t r (reportOn { s, effects := [], «at» := t, group := some g } r).out := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  have noMove (hn : (Case.task s r).state ≠ TaskRunning) :=
    standing_no_move (Case.task s r) hn (beq_eq_false_iff_ne.mp g3)
  by_cases hrun : (Case.task s r).state = TaskRunning
  all_goals simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  all_goals simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Option.isSome_some, Option.any_some, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6,
    l7, l8, fwk]
  all_goals try simp only [(noMove hrun).1, (noMove hrun).2.1, (noMove hrun).2.2.1,
    (noMove hrun).2.2.2, Bool.false_eq_true, ↓reduceIte]
  all_goals repeat' (with_reducible apply finishesAtUnder_ite)
  all_goals first | with_reducible apply finishesAtUnder_owed | with_reducible apply finishesAtUnder_owed'
  all_goals repeat' reach_at_step
  all_goals (apply Pre.base'; rfl)

set_option maxHeartbeats 1000000 in
/-- `reportOn_takenAt_left` under the take of a group: the settle is owed to the take. -/
theorem reportOn_takenAtUnder_left {s : State} {t : Core.Time} {r : Report} (g : GroupTake)
    (h : Taken s r) (hC : ¬ Current s r) :
    FinishesAtUnder s t r (reportOn { s, effects := [], «at» := t, group := some g } r).out := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Option.isSome_some, Option.any_some, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6,
    l7, l8, fwk, hlf]
  repeat' (with_reducible apply finishesAtUnder_ite)
  all_goals first | with_reducible apply finishesAtUnder_owed | with_reducible apply finishesAtUnder_owed'
  all_goals repeat' reach_at_step
  all_goals (apply Pre.base'; rfl)

/-- A taken report read under the take of a group: a `ReachAt` stepping, the settle owed to the take. -/
theorem reportOn_takenAtUnder {s : State} {t : Core.Time} {r : Report} (g : GroupTake)
    (h : Taken s r) :
    FinishesAtUnder s t r (reportOn { s, effects := [], «at» := t, group := some g } r).out := by
  by_cases hC : Current s r
  · exact reportOn_takenAtUnder_current g h hC
  · exact reportOn_takenAtUnder_left g h hC

/-! ## A move keeps the place of the task it holds -/

theorem passRecorded_at (st : Stepping) (j : Nat) :
    (SettleFrame.passRecorded st j).1.«at» = (st.s.tasks.getD j default).«at» := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- `passAttested` keeps the place of the task it passes. -/
theorem passAttested_at (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    ((passAttested st j).2.s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» := by
  have hr := passRecorded_at st j
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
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

theorem passRecorded_line (st : Stepping) (j : Nat) :
    (SettleFrame.passRecorded st j).1.line = (st.s.tasks.getD j default).line := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- `passAttested` keeps the line of the task it passes. -/
theorem passAttested_line (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    ((passAttested st j).2.s.tasks.getD j default).line = (st.s.tasks.getD j default).line := by
  have hr := passRecorded_line st j
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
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
  have hMat : (M.2.s.tasks.getD j default).line = t.line := by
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

/-- `T` runs and waits for its attestation only where a task of the input did, or as the task `src` names at its
place (a taken report's own task, `Case.task`; the task of a group a settle moves, at the place it moves it from). -/
def WaitOK (s : State) (src : Task) (T : Task) : Prop :=
  T.state = TaskRunning → T.wait = WaitAttestation →
    (∃ t0 ∈ s.tasks, t0.id = T.id ∧ t0.«at» = T.«at» ∧ t0.state = TaskRunning ∧ t0.wait = WaitAttestation) ∨
      T.id = src.id ∧ T.«at» = src.«at»

/-- Every task of `l` that runs and waits for its attestation is `WaitOK`. -/
def Waits (s : State) (src : Task) (l : List Task) : Prop := ∀ T ∈ l, WaitOK s src T

variable {s : State} {r : Report} {src : Task}

theorem WaitOK.of_wait {T : Task} (hw : T.wait ≠ WaitAttestation) : WaitOK s src T := fun _ h => absurd h hw

theorem WaitOK.of_state {T : Task} (hs : T.state ≠ TaskRunning) : WaitOK s src T := fun h => absurd h hs

theorem WaitOK.fields {t u : Task} (h : WaitOK s src t) (h1 : u.id = t.id) (h2 : u.«at» = t.«at»)
    (h3 : u.state = t.state) (h4 : u.wait = t.wait) : WaitOK s src u := by
  intro hs hw
  rw [h3] at hs
  rw [h4] at hw
  rw [h1, h2]
  exact h hs hw

theorem WaitOK.of_src {u : Task} (h1 : u.id = src.id) (h2 : u.«at» = src.«at») : WaitOK s src u :=
  fun _ _ => Or.inr ⟨h1, h2⟩

theorem waitOK_default : WaitOK s src (default : Task) := WaitOK.of_state (by decide)

theorem Waits.input : Waits s src s.tasks := fun T hT _ _ => by
  rename_i hs hw
  exact Or.inl ⟨T, hT, rfl, rfl, hs, hw⟩

theorem Waits.getD {l : List Task} (h : Waits s src l) (i : Nat) : WaitOK s src (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact waitOK_default
  | some T => exact h T (List.mem_of_getElem? hi)

theorem Waits.set {l : List Task} {i : Nat} {u : Task} (h : Waits s src l) (hu : WaitOK s src u) :
    Waits s src (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

/-- The tasks of `b` are `a`'s, or made done. -/
theorem Waits.whole {a b : Stepping} (h : Waits s src a.s.tasks) (hW : SettleFrame.Whole a b) :
    Waits s src b.s.tasks := by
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
theorem Waits.frame {a b : Stepping} {j : Nat} (h : Waits s src a.s.tasks) (hF : SettleFrame.Frame j a b)
    (hj : WaitOK s src (b.s.tasks.getD j default)) : Waits s src b.s.tasks := by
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

theorem mootAgentMember_tasks' (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember st task place by_).s.tasks = st.s.tasks := (SettleFrame.same_mootAgentMember st task place by_).1

theorem waitMember_tasks (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) : (waitMember st t place step start since).s.tasks = st.s.tasks :=
  (SettleFrame.same_waitMember st t place step start since).1

theorem doneState_ne (s' : State) (t : Task) : doneState s' t ≠ TaskRunning := by
  unfold doneState
  split <;> decide

theorem waits_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {rs : String} {n : Notice}
    (h : Waits s src x.s.tasks) (ht : WaitOK s src t) : Waits s src (holdsStart x t mb c rs n).2.s.tasks := by
  unfold holdsStart holdRetro awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals waits_close

theorem waits_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Waits s src x.s.tasks) : Waits s src (waitAgent x t step start since).s.tasks := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  waits_close

theorem waits_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : Waits s src x.s.tasks) : Waits s src (takeMerge x t step claim n).s.tasks := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  waits_close

set_option backward.split false in
theorem waits_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} {fresh : Bool} (h : Waits s src x.s.tasks) :
    Waits s src (enterReady x t step claim mb c reason n fromAgent failed fresh).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, remember_tasks,
    mootAgentTask_tasks', mootAgentMember_tasks'])
  all_goals first
    | exact h
    | exact waits_takeMerge (by (try simp only [mootOwed_tasks, mootAgentTask_tasks', mootAgentMember_tasks']); exact h)

theorem Waits.set' {l : List Task} {i : Nat} {u : Task} (h : Waits s src l) (hu : i < l.length → WaitOK s src u) :
    Waits s src (l.set i u) := by
  by_cases hi : i < l.length
  · exact h.set (hu hi)
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

set_option backward.split false in
theorem waits_enterMember {x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool} (h : Waits s src x.s.tasks) :
    Waits s src (enterMember x t p mb c reason told fa fd fresh).s.tasks := by
  unfold enterMember
  dsimp only [Id.run, pure, bind]
  split
  · split <;> simpa only [emit_tasks, tellEnded_tasks, clearSignOff_tasks, mootOwed_tasks, mootAgentMember_tasks'] using h
  · split
    · split <;> simpa only [tellEnded_tasks, waitMember_tasks, mootOwed_tasks] using h
    · exact waits_enterReady h

theorem waits_enterMembers {t : Task} {mb : Bool} {c : Handoff} {reason : String} {fresh : Bool} :
    ∀ (ps : List Int64) (x : Stepping) (told : Notice), Waits s src x.s.tasks →
      Waits s src (enterMembers x t mb c reason ps told fresh).s.tasks
  | [], _, _, h => h
  | _ :: ps, _, _, h => by
    simp only [enterMembers]
    exact waits_enterMembers ps _ default (waits_enterMember h)

/-- A group's entry writes its task's group record only, and starts its members. -/
theorem waits_enterGroup {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    {fresh : Bool} (h : Waits s src x.s.tasks) (ht : WaitOK s src t) :
    Waits s src (enterGroup x t mb c reason n fresh).s.tasks := by
  unfold enterGroup
  dsimp only
  refine waits_enterMembers _ _ _ ?_
  rw [mootAgentTask_tasks', Rows.endGroupEntryRuns_tasks]
  exact h.set' fun _ => ht

theorem Waits.getD' {l : List Task} (h : Waits s src l) (i : Nat) : WaitOK s src (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hx : l[i]? with
  | none => exact fun hr => absurd hr (by decide)
  | some u => exact h u (List.mem_of_getElem? hx)

theorem waits_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice} {fresh : Bool}
    (h : Waits s src x.s.tasks) (ht : WaitOK s src t) : Waits s src (enter x t mb c reason n fresh).s.tasks := by
  have h1 : Waits s src (holdsStart (clearSignOff (forgetRunningAgent x t.id) t) t mb c reason n).2.s.tasks :=
    waits_holdsStart (by rw [clearSignOff_tasks, forget_tasks]; exact h) ht
  unfold enter
  simp only []
  generalize holdsStart (clearSignOff (forgetRunningAgent x t.id) t) t mb c reason n = q at h1 ⊢
  obtain ⟨b, st'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks])
    all_goals first
      | with_reducible exact h1
      | with_reducible exact waits_waitAgent (by (try simp only [mootOwed_tasks]); exact h1)
      | with_reducible exact waits_enterReady h1
      | exact waits_enterGroup h1 (h1.getD' _)
  · simp only [↓reduceIte]
    rw [rememberHeld_tasks]
    exact h1

/-- `ti`'s task in `st`, if there is one, stands at the id and place of the task `src` names. -/
def SrcAt (_s : State) (src : Task) (st : Stepping) (ti : Nat) : Prop :=
  ti < st.s.tasks.length → (st.s.tasks.getD ti default).id = src.id ∧
    (st.s.tasks.getD ti default).«at» = src.«at»

theorem SrcAt.same {a b : Stepping} {ti : Nat} (h : SrcAt s src a ti) (ht : b.s.tasks = a.s.tasks) :
    SrcAt s src b ti := by
  unfold SrcAt
  rw [ht]
  exact h

theorem SrcAt.whole {a b : Stepping} {ti : Nat} (h : SrcAt s src a ti) (hW : SettleFrame.Whole a b) :
    SrcAt s src b ti := by
  intro hi
  have hi' : ti < a.s.tasks.length := by rw [← hW.1.length]; exact hi
  obtain ⟨h1, h2⟩ := h hi'
  rcases hW.2 ti with h0 | ⟨-, h0⟩ <;> rw [h0] <;> exact ⟨h1, h2⟩

theorem SrcAt.put {a b : Stepping} {ti : Nat} {u : Task} (h : SrcAt s src a ti)
    (hb : b.s.tasks = putTask a.s.tasks ti u)
    (hu : u.id = (a.s.tasks.getD ti default).id ∧ u.«at» = (a.s.tasks.getD ti default).«at») :
    SrcAt s src b ti := by
  intro hi
  rw [hb] at hi ⊢
  simp only [putTask, List.length_set] at hi
  rw [putTask, SettleFrame.getD_set_self hi, hu.1, hu.2]
  exact h hi

theorem SrcAt.waitOK {a : Stepping} {ti : Nat} {u : Task} (h : SrcAt s src a ti)
    (hu : u.id = (a.s.tasks.getD ti default).id ∧ u.«at» = (a.s.tasks.getD ti default).«at») :
    ti < a.s.tasks.length → WaitOK s src u := fun hi =>
  WaitOK.of_src (hu.1.trans (h hi).1) (hu.2.trans (h hi).2)

theorem waits_waitAttestation {st : Stepping} {ti : Nat} (h : Waits s src st.s.tasks) (hs : SrcAt s src st ti) :
    Waits s src (waitAttestation st ti).s.tasks ∧ SrcAt s src (waitAttestation st ti) ti := by
  unfold waitAttestation
  dsimp only
  split
  · refine ⟨?_, (hs.same (by rw [forget_tasks, mootOwed_tasks])).put rfl
      ⟨by rw [forget_tasks, mootOwed_tasks], by rw [forget_tasks, mootOwed_tasks]⟩⟩
    show Waits s src ((forgetRunningAgent _ _).s.tasks.set ti _)
    rw [forget_tasks, mootOwed_tasks]
    exact h.set' (hs.waitOK ⟨rfl, rfl⟩)
  · exact ⟨h, hs⟩

theorem waits_mergeAttested {Y : Stepping} {ti : Nat} (h : Waits s src Y.s.tasks) :
    Waits s src (mergeAttested Y ti).2.s.tasks := h.whole (SettleFrame.whole_mergeAttested Y ti)

theorem srcAt_mergeAttested {Y : Stepping} {ti : Nat} (h : SrcAt s src Y ti) :
    SrcAt s src (mergeAttested Y ti).2 ti :=
  h.whole (SettleFrame.whole_mergeAttested Y ti)

set_option backward.split false in
theorem waits_passAttested {st : Stepping} {ti : Nat} (h : Waits s src st.s.tasks) (hs : SrcAt s src st ti) :
    Waits s src (passAttested st ti).2.s.tasks := by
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
    (h : Waits s src st.s.tasks) (hs : SrcAt s src st ti) : Waits s src (moveOn st ti c n w).s.tasks := by
  by_cases hg : st.group = none
  rotate_left
  · cases hx : st.group with
    | none => exact absurd hx hg
    | some g => rw [moveOn_group st ti c n w hx]; exact h
  have hp := waits_passAttested h hs
  have hc := passAttested_clears st ti
  unfold moveOn
  simp only [hg]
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
  unfold returnAttested returnAttestedAt
  simp only []
  split
  · intro _; rfl
  · split
    · intro _; rfl
    · intro h; simp at h

theorem returnedInput_wait (s' : State) (id : String) : (returnedInput s' id).wait = "" := rfl

theorem waits_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {id : String}
    (h : Waits s src p.s.tasks) : Waits s src (returnInputStep p t row c id).s.tasks := by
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
    have h1 : Waits s src (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 mv } mv true c ""
        default).s.tasks :=
      waits_enter (by rw [hqt]; exact h.set (WaitOK.of_wait (by rw [hw]; decide))) (WaitOK.of_wait (by rw [hw]; decide))
    generalize enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 mv } mv true c "" default
      = P at h1 ⊢
    obtain ⟨ws, hws⟩ := markAgentWait_eq
      { P with effects := (oweFailedFrom P.effects q.effects.length id
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) (returnWhy p.s t row id)) }
      q.effects.length id (place := lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
      (returnWhy p.s t row id)
    rw [hws]
    exact h1

/-- The hold of a task for a verifying writes its wait, which is no wait for attestation. -/
theorem waits_waitVerifying {st : Stepping} {ti : Nat} (h : Waits s src st.s.tasks) :
    Waits s src (waitVerifying st ti).s.tasks := by
  rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e]
  · exact h
  · exact h.set (WaitOK.of_wait (by show WaitVerifying ≠ WaitAttestation; decide))

theorem waits_returnAttested {st : Stepping} {ti : Nat} {c : Handoff}
    (h : Waits s src st.s.tasks) (hs : SrcAt s src st ti) : Waits s src (returnAttested st ti c).2.s.tasks := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have htells : Waits s src (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).s.tasks := by
    unfold failedTells
    refine forIn_keep (fun q : Stepping => Waits s src q.s.tasks) (waits_waitAttestation h hs).1 fun _ _ p hp => ?_
    show Waits s src (tellInputHead p _ _ _ _).s.tasks
    rw [(SettleFrame.same_tellInputHead _ _ _ _ _).1]
    exact hp
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => Waits s src q.s.tasks) (fun _ _ hp => waits_waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' (Bool.of_not_eq_true hv), returnInputTrace_loop]
    exact forIn_keep (fun q : Stepping => Waits s src q.s.tasks) htells fun _ _ p hp => waits_returnInputStep hp

set_option backward.split false in
theorem waits_returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Waits s src st.s.tasks) (hs : SrcAt s src st ti) :
    Waits s src (returnWork st ti rt c reason n w).s.tasks := by
  by_cases hg : st.group = none
  rotate_left
  · cases hx : st.group with
    | none => exact absurd hx hg
    | some g => rw [returnWork_group st ti rt c reason n w hx]; exact h
  have hr := waits_returnAttested (c := c) h hs
  unfold returnWork
  simp only [hg]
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
      | with_reducible refine forIn_keep (fun q : Stepping => Waits s src q.s.tasks) ?_ (fun _ _ q hq => hq)
      | with_reducible refine forIn_keep' (fun q : Stepping => Waits s src q.s.tasks) ?_ ?_
      | (intro _ _ q hq; exact hq)
      | with_reducible refine waits_enter ?_ (by waitok)
      | with_reducible refine Waits.set' ?_ (fun _ => by waitok)
      | simp only [emit_tasks, putTask, leftFrom_tasks])
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hr

theorem waits_tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {rd : Round}
    (h : Waits s src st.s.tasks) : Waits s src (tellStuckMergeState st t row rd).s.tasks := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals waits_close

set_option backward.split false in
theorem waits_settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Waits s src st.s.tasks) (hs : SrcAt s src st ti) :
    Waits s src (settleRound st ti row before at' c n w).s.tasks := by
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

theorem Kept.waits {st : Stepping} (h : Kept s st) : Waits s src st.s.tasks := by
  intro T hT hs hw
  have hm : (T.id, T.«at», T.line, T.state, T.wait) ∈ Places s.tasks := by
    rw [← h.1]
    exact List.mem_map_of_mem (f := fun t : Task => (t.id, t.«at», t.line, t.state, t.wait)) hT
  obtain ⟨t0, ht0, he⟩ := List.mem_map.mp hm
  simp only [Prod.mk.injEq] at he
  exact Or.inl ⟨t0, ht0, he.1, he.2.1, he.2.2.2.1.trans hs, he.2.2.2.2.trans hw⟩

theorem Kept.srcAt {st : Stepping} (h : Kept s st) : SrcAt s (Case.task s r) st (Case.index s r) := fun _ =>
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
      { P with effects := (oweFailedFrom P.effects q.effects.length id
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) (returnWhy p.s t row id)) }
      q.effects.length id (place := lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
      (returnWhy p.s t row id)
    rw [hws]
    exact hE.trans h0

theorem ids_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) (hN : (ids st.s.tasks).Nodup) :
    ids (returnAttested st ti c).2.s.tasks = ids st.s.tasks := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
    simp only [Id.run_pure, hg, ↓reduceIte]
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested Workflow.returnAttestedAt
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
  by_cases hv : aTaskVerifies st.s.tasks = true
  -- while a task verifies the failed inputs are held, each hold keeping every task's id
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => ids q.s.tasks = ids st.s.tasks)
      (fun x ti' hx => (waitVerifying_tasks x ti').2.1.trans hx) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' (Bool.of_not_eq_true hv), returnInputTrace_loop]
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
  by_cases hg : st.group = none
  rotate_left
  · cases hx : st.group with
    | none => exact absurd hx hg
    | some g => rw [returnWork_group st ti rt c reason n w hx]
  have hr := ids_returnAttested st ti c hN
  unfold returnWork
  simp only [hg]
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

/-- What the report path's steppings keep: who waits for attestation, and with distinct ids, the ids. -/
theorem ReachAt.reached {t : Core.Time} {X : Stepping} (hT : Taken s r) (h : ReachAt s t r X) :
    Waits s (Case.task s r) X.s.tasks ∧ (C5Frames.DistinctTasks s → ids X.s.tasks = ids s.tasks) := by
  have hf := (OfTask.bools hT.1.1.1).2.1
  have hlt := (C5Frames.taskIndex_found hf).1
  induction h with
  | pre hp => exact ⟨hp.kept.waits, fun _ => hp.kept.ids⟩
  | moveOn c n w hp _ =>
    have hk := hp.kept
    refine ⟨waits_moveOn hk.waits hk.srcAt, fun hd => (ids_moveOn _ _ _ _ _ ?_ ?_).trans hk.ids⟩
    · show (List.map _ _).Nodup
      rw [hk.ids]; exact hd
    · rw [SettleFrame.length_of_ids hk.ids]; exact hlt
  | returnWork c reason n w hp _ =>
    have hk := hp.kept
    refine ⟨waits_returnWork hk.waits hk.srcAt, fun hd => (ids_returnWork _ _ _ _ _ _ _ ?_ ?_).trans hk.ids⟩
    · show (List.map _ _).Nodup
      rw [hk.ids]; exact hd
    · rw [SettleFrame.length_of_ids hk.ids]; exact hlt
  | settleRound row before at' c n w hp _ =>
    have hk := hp.kept
    refine ⟨waits_settleRound hk.waits hk.srcAt, fun hd => (ids_settleRound _ _ _ _ _ _ _ _ ?_ ?_).trans hk.ids⟩
    · show (List.map _ _).Nodup
      rw [hk.ids]; exact hd
    · rw [SettleFrame.length_of_ids hk.ids]; exact hlt
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-! ## A member's report under its group's take (`report`'s member branch)

`report` reads a standing member's report under its group's take (`Stepping.group`): its moves record the take in
place of moving (`moveOn_group`, `returnWork_group`), and its settle is owed to the take (`reportOn.settleOwed`).
`ReachG` is `ReachAt` whose steppings carry the take `G` the report started with, so a move of it is the take's record;
`reportOn_takenG` reads a taken report under a take as a `ReachG` stepping, the settle owed. -/

/-- A take a member's report came to: some take, whose step to return to is none or the report's own (`returnWork`
under a take records the report's `returnTo`; the review round's return records none). -/
def TakeOK (r : Report) (G : Option GroupTake) : Prop :=
  ∃ g, G = some g ∧ (g.returnTo = 0 ∨ g.returnTo = r.returnTo)

theorem closeOwed_group (st : Stepping) (m : Owed → Bool) (o : Core.Outcome) :
    (closeOwed st m o).group = st.group := by
  rw [closeOwed_eq]

theorem takenWith_group (s : State) (t : Core.Time) (r : Report) (row : Row) (g : Option GroupTake) :
    (takenWith s t r row g).group = g := by
  unfold takenWith
  rw [closeOwed_group]

theorem keepAttestations_group (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).group = st.group := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : X.group = st.group := by
    rw [← hX]
    exact forIn_keep (fun b : Stepping => b.group = st.group) rfl fun _ _ b hb => hb
  split
  · exact hX'
  · exact hX'

theorem mergerCompleted_group (st : Stepping) (r : Report) (entry : Run) :
    (mergerCompleted st r entry).group = st.group := rfl

theorem tellLateReview_group (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    (tellLateReview st ti entry c row).group = st.group := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine forIn_keep (fun b : Stepping => b.group = st.group) rfl ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

theorem tellPullRequestAtAnotherHead_group (st : Stepping) (T : Task) (commit : String) (pr : PullRequest) :
    (tellPullRequestAtAnotherHead st T commit pr).group = st.group := rfl

theorem rejectedAttestation_group (st : Stepping) (t : Task) (row : Row) :
    (rejectedAttestation st t row).2.group = st.group := by
  unfold rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · rfl
  split
  · rfl
  split
  · rfl
  split
  · refine bind_forIn_opt (c := (false, st)) (init := (none, ()))
      (Q := fun d : Bool × Stepping => d.2.group = st.group) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp] <;> rfl
  repeat' split
  all_goals rfl

theorem approveAttestation_group (st : Stepping) (t : Task) (row : Row) :
    (approveAttestation st t row).2.group = st.group := by
  unfold approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · rfl
  split
  · rfl
  · have hloop : ∀ l : List Attestation, ∀ init : Stepping, init.group = st.group →
        (Id.run (forIn l init fun a st' => pure (ForInStep.yield
          { st' with s.evidence := putAttestation st'.s.evidence a }))).group = st.group := by
      intro l init h0
      exact forIn_invariant l init _ (fun st' : Stepping => st'.group = st.group) h0 fun _ _ hb => hb
    refine bind_forIn_opt (c := (false, st)) (init := (none, []))
      (Q := fun d : Bool × Stepping => d.2.group = st.group) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first
        | exact Or.inr rfl
        | exact Or.inl rfl
        | exact hb
    · rintro p (hp | hp)
      · simp only [hp]
        exact hloop _ st rfl
      · simp only [hp] <;> rfl

theorem openRound_group (st : Stepping) (ti : Nat) (w : StepRecord) : (openRound st ti w).group = st.group := by
  unfold openRound
  split <;> rfl

theorem tellRejection_group (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    (tellRejection st t row other).group = st.group := by
  unfold tellRejection
  split
  · unfold tellReviewerOnce
    dsimp only [Id.run, pure, bind]
    split
    · rfl
    · split <;> rfl
  · rfl

theorem tellStuckMergeState_group (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    (tellStuckMergeState st t row rd).group = st.group := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals rfl

set_option backward.split false in
/-- The review round's answer to a reviewer's report under a take: the take is kept, or records the round's return
(to none) or pass, and no task is written. -/
theorem settleRound_take {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} {r : Report} {g : GroupTake} (hg : st.group = some g)
    (hrt : g.returnTo = 0 ∨ g.returnTo = r.returnTo) :
    TakeOK r (settleRound st ti row before at' c n w).group ∧
      (settleRound st ti row before at' c n w).s.tasks = st.s.tasks := by
  have hrg := rejectedAttestation_group st (st.s.tasks.getD ti default) row
  have hag := approveAttestation_group st (st.s.tasks.getD ti default) row
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrt' : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by rw [happ.2]
  unfold settleRound stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | (rw [returnWork_group _ _ _ _ _ _ _ (hrg.trans hg)]; exact ⟨⟨_, rfl, Or.inl rfl⟩, hrt'⟩)
    | (rw [moveOn_group _ _ _ _ _ (hag.trans hg)]; exact ⟨⟨_, rfl, hrt⟩, hat⟩)
    | (refine ⟨⟨g, ?_, hrt⟩, ?_⟩ <;>
        simp only [openRound_group, openRound_tasks, tellRejection_group, tellRejection_tasks, hrg, hrt', hag, hat,
          tellStuckMergeState_group, tellStuckMergeState_tasks, emit, hg])

/-! ### The take path keeps the agent queue

No step of a report read under a take writes a wait for an agent: its moves and its round's answer record the take,
and every other step writes rows, evidence, effects, receipts, the pull request or told records. -/

theorem keepAttestations_waiters (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.agentWaiters = st.s.agentWaiters := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : X.s.agentWaiters = st.s.agentWaiters := by
    rw [← hX]
    exact forIn_keep (fun b : Stepping => b.s.agentWaiters = st.s.agentWaiters) rfl fun _ _ b hb => hb
  split
  · exact hX'
  · exact hX'

theorem tellLateReview_waiters (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    (tellLateReview st ti entry c row).s.agentWaiters = st.s.agentWaiters := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine forIn_keep (fun b : Stepping => b.s.agentWaiters = st.s.agentWaiters) rfl ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

/-! ### The join fields a read writes -/

/-- A task but for the join fields a read writes (`joinedHead`, `joinedInputs`; `keepAttestations`). -/
def strip (t : Task) : Task := { t with joinedHead := "", joinedInputs := [] }

/-- `l'` is `l` but for the join fields of its tasks. -/
def JoinFrame (l l' : List Task) : Prop := l'.map strip = l.map strip

theorem JoinFrame.refl (l : List Task) : JoinFrame l l := rfl

theorem JoinFrame.trans {l l' l'' : List Task} (h1 : JoinFrame l l') (h2 : JoinFrame l' l'') : JoinFrame l l'' :=
  Eq.trans h2 h1

theorem map_strip_put {l : List Task} {i : Nat} {x : Task} (h : strip x = strip (l.getD i default)) :
    (putTask l i x).map strip = l.map strip := by
  unfold putTask
  rw [List.map_set, h]
  conv => rhs; rw [← C5Frames.set_getD_self l i, List.map_set]

theorem JoinFrame.getD {l l' : List Task} (h : JoinFrame l l') (i : Nat) :
    strip (l'.getD i default) = strip (l.getD i default) := by
  have h1 := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h1
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : l'[i]? <;> cases hb : l[i]? <;> simp_all

theorem JoinFrame.ids {l l' : List Task} (h : JoinFrame l l') : l'.map (·.id) = l.map (·.id) := by
  have h1 := congrArg (List.map (·.id)) h
  simpa only [List.map_map, Function.comp_def, strip] using h1

theorem JoinFrame.places {l l' : List Task} (h : JoinFrame l l') : Places l' = Places l := by
  have h1 := congrArg (List.map fun t => (t.id, t.«at», t.line, t.state, t.wait)) h
  simpa only [Places, List.map_map, Function.comp_def, strip] using h1

theorem JoinFrame.length {l l' : List Task} (h : JoinFrame l l') : l'.length = l.length := by
  have h1 := congrArg List.length h
  simpa only [List.length_map] using h1

/-- Two tasks alike but for their join fields: the first is the second with the first's join fields. -/
theorem eq_of_strip {a b : Task} (h : strip a = strip b) :
    a = { b with joinedHead := a.joinedHead, joinedInputs := a.joinedInputs } := by
  cases a
  cases b
  simp only [strip, Task.mk.injEq] at h ⊢
  simp_all

/-- A read's join writes only the join fields of the task it reads (`keepAttestations`). -/
theorem keepAttestations_join (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    JoinFrame st.s.tasks (keepAttestations st ti r kept).s.tasks := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : X.s.tasks = st.s.tasks := by
    rw [← hX]
    exact forIn_keep (fun b : Stepping => b.s.tasks = st.s.tasks) rfl fun _ _ b hb => hb
  split
  · show X.s.tasks.map strip = st.s.tasks.map strip
    rw [hX']
  · show (putTask X.s.tasks ti _).map strip = st.s.tasks.map strip
    rw [map_strip_put ?_, hX']
    refine forIn_keep (fun b : Task => strip b = strip (X.s.tasks.getD ti default)) rfl ?_
    intro _ _ b hb
    first
      | (split <;> exact hb)
      | exact hb
      | (simp only [Id.run, pure, bind, ForInStep.value] at hb ⊢; split <;> exact hb)

theorem tellLateReview_tasks (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    (tellLateReview st ti entry c row).s.tasks = st.s.tasks := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine forIn_keep (fun b : Stepping => b.s.tasks = st.s.tasks) rfl ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

theorem openRound_waiters (st : Stepping) (ti : Nat) (w : StepRecord) :
    (openRound st ti w).s.agentWaiters = st.s.agentWaiters := by
  unfold openRound
  split <;> rfl

theorem tellRejection_waiters (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    (tellRejection st t row other).s.agentWaiters = st.s.agentWaiters := by
  unfold tellRejection
  split
  · unfold tellReviewerOnce
    dsimp only [Id.run, pure, bind]
    split
    · rfl
    · split <;> rfl
  · rfl

theorem tellStuckMergeState_waiters (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    (tellStuckMergeState st t row rd).s.agentWaiters = st.s.agentWaiters := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals rfl

set_option backward.split false in
/-- The review round's answer under a take keeps the agent queue. -/
theorem settleRound_take_waiters {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} {g : GroupTake} (hg : st.group = some g) :
    (settleRound st ti row before at' c n w).s.agentWaiters = st.s.agentWaiters := by
  have hrg := rejectedAttestation_group st (st.s.tasks.getD ti default) row
  have hag := approveAttestation_group st (st.s.tasks.getD ti default) row
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hrw : (rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.agentWaiters = st.s.agentWaiters := by
    rw [hrej.2]
  have haw : (approveAttestation st (st.s.tasks.getD ti default) row).2.s.agentWaiters = st.s.agentWaiters := by
    rw [happ.2]
  unfold settleRound stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | (rw [returnWork_group _ _ _ _ _ _ _ (hrg.trans hg)]; exact hrw)
    | (rw [moveOn_group _ _ _ _ _ (hag.trans hg)]; exact haw)
    | (simp only [openRound_waiters, tellRejection_waiters, hrw, haw, tellStuckMergeState_waiters, emit]; done)
    | rfl

/-- `Pre` whose base took the report under the take `G`. -/
inductive PreG (s : State) (t : Core.Time) (r : Report) (G : Option GroupTake) : Stepping → Prop
  | base {st : Stepping} (row : Row) : st = takenWith s t r row G → PreG s t r G st
  | keep {st : Stepping} (ti : Nat) (kept : List Attestation) : PreG s t r G st →
      PreG s t r G (keepAttestations st ti r kept)
  | merger {st : Stepping} (entry : Run) : PreG s t r G st →
      PreG s t r G (mergerCompleted { st with s.mergerOwed := false } r entry)
  | plain {st : Stepping} (f : Effect) : Quiet f → PreG s t r G st → PreG s t r G (emit st f).2
  | rows {st : Stepping} (rows : List Row) : PreG s t r G st → PreG s t r G { st with s.rows := rows }
  | lateReview {st : Stepping} (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) : PreG s t r G st →
      PreG s t r G (tellLateReview st ti entry c row)
  | pullRequest {st : Stepping} (T : Task) (commit : String) (pr : PullRequest) : PreG s t r G st →
      PreG s t r G (tellPullRequestAtAnotherHead st T commit pr)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : PreG s t r G a → PreG s t r G b →
      PreG s t r G (if p then a else b)

/-- `ReachAt` whose `Pre` steppings carry the take `G`. -/
inductive ReachG (s : State) (t : Core.Time) (r : Report) (G : Option GroupTake) : Stepping → Prop
  | pre {st : Stepping} : PreG s t r G st → ReachG s t r G st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : PreG s t r G st →
      ReachG s t r G (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      PreG s t r G st → ReachG s t r G (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : PreG s t r G st → ReachG s t r G (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → ReachG s t r G st → ReachG s t r G (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : ReachG s t r G a → ReachG s t r G b →
      ReachG s t r G (if p then a else b)

theorem PreG.pre {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : PreG s t r G st) : Pre s t r st := by
  induction h with
  | base row h => exact Pre.base row G h
  | keep ti kept _ ih => exact Pre.keep ti kept ih
  | merger entry _ ih => exact Pre.merger entry ih
  | plain f hq _ ih => exact Pre.plain f hq ih
  | rows rows _ ih => exact Pre.rows rows ih
  | lateReview ti entry c row _ ih => exact Pre.lateReview ti entry c row ih
  | pullRequest T commit pr _ ih => exact Pre.pullRequest T commit pr ih
  | ite _ _ iha ihb => exact Pre.ite iha ihb

theorem PreG.group {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : PreG s t r G st) : st.group = G := by
  induction h with
  | base row h => rw [h]; exact takenWith_group _ _ _ _ _
  | keep ti kept _ ih => rw [keepAttestations_group]; exact ih
  | merger entry _ ih => rw [mergerCompleted_group]; exact ih
  | plain f _ _ ih => exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => rw [tellLateReview_group]; exact ih
  | pullRequest T commit pr _ ih => rw [tellPullRequestAtAnotherHead_group]; exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- A report under a take keeps a take it came to. -/
theorem ReachG.take {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (hG : TakeOK r G) (h : ReachG s t r G st) : TakeOK r st.group := by
  induction h with
  | pre hp => rw [hp.group]; exact hG
  | moveOn c n w hp =>
    obtain ⟨g, hg, hrt⟩ := hG
    rw [moveOn_group _ _ _ _ _ (hp.group.trans hg)]
    exact ⟨_, rfl, hrt⟩
  | returnWork c reason n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [returnWork_group _ _ _ _ _ _ _ (hp.group.trans hg)]
    exact ⟨_, rfl, Or.inr rfl⟩
  | settleRound row before at' c n w hp =>
    obtain ⟨g, hg, hrt⟩ := hG
    exact (settleRound_take (ti := Case.index s r) (row := row) (before := before) (at' := at') (c := c) (n := n)
      (w := w) (hp.group.trans hg) hrt).1
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- A report under a take moves no task: its moves are the take's records. -/
theorem ReachG.places {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (hG : TakeOK r G) (h : ReachG s t r G st) : Places st.s.tasks = Places s.tasks := by
  induction h with
  | pre hp => exact hp.pre.kept.1
  | moveOn c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [moveOn_group _ _ _ _ _ (hp.group.trans hg)]
    exact hp.pre.kept.1
  | returnWork c reason n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [returnWork_group _ _ _ _ _ _ _ (hp.group.trans hg)]
    exact hp.pre.kept.1
  | settleRound row before at' c n w hp =>
    obtain ⟨g, hg, hrt⟩ := hG
    rw [(settleRound_take (ti := Case.index s r) (row := row) (before := before) (at' := at') (c := c) (n := n)
      (w := w) (hp.group.trans hg) hrt).2]
    exact hp.pre.kept.1
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- A report read under a take writes no task but the join fields of the one a read joins (`keepAttestations`): its
moves and its round's answer record the take, and every other step of the reading writes rows, evidence, effects or
the pull request. -/
theorem PreG.tasks {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : PreG s t r G st) : JoinFrame s.tasks st.s.tasks := by
  induction h with
  | base row h =>
    rw [h]
    unfold takenWith
    rw [closeOwed_eq]
    try exact JoinFrame.refl _
  | keep ti kept _ ih => exact ih.trans (keepAttestations_join _ _ _ _)
  | merger entry _ ih => exact ih
  | plain f _ _ ih => rw [emit_tasks]; exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => rw [tellLateReview_tasks]; exact ih
  | pullRequest T commit pr _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

theorem ReachG.tasks {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (hG : TakeOK r G) (h : ReachG s t r G st) : JoinFrame s.tasks st.s.tasks := by
  induction h with
  | pre hp => exact hp.tasks
  | moveOn c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [moveOn_group _ _ _ _ _ (hp.group.trans hg)]
    exact hp.tasks
  | returnWork c reason n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [returnWork_group _ _ _ _ _ _ _ (hp.group.trans hg)]
    exact hp.tasks
  | settleRound row before at' c n w hp =>
    obtain ⟨g, hg, hrt⟩ := hG
    rw [(settleRound_take (ti := Case.index s r) (row := row) (before := before) (at' := at') (c := c) (n := n)
      (w := w) (hp.group.trans hg) hrt).2]
    exact hp.tasks
  | plain f _ _ ih => rw [emit_tasks]; exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- A report read under a take keeps the agent queue: no step of the reading writes a wait. -/
theorem PreG.waiters {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : PreG s t r G st) : st.s.agentWaiters = s.agentWaiters := by
  induction h with
  | base row h =>
    rw [h]
    unfold takenWith
    rw [closeOwed_eq]
  | keep ti kept _ ih => rw [keepAttestations_waiters]; exact ih
  | merger entry _ ih => exact ih
  | plain f _ _ ih => exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => rw [tellLateReview_waiters]; exact ih
  | pullRequest T commit pr _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

theorem ReachG.waiters {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (hG : TakeOK r G) (h : ReachG s t r G st) : st.s.agentWaiters = s.agentWaiters := by
  induction h with
  | pre hp => exact hp.waiters
  | moveOn c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [moveOn_group _ _ _ _ _ (hp.group.trans hg)]
    exact hp.waiters
  | returnWork c reason n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [returnWork_group _ _ _ _ _ _ _ (hp.group.trans hg)]
    exact hp.waiters
  | settleRound row before at' c n w hp =>
    obtain ⟨g, hg, -⟩ := hG
    rw [settleRound_take_waiters (hp.group.trans hg)]
    exact hp.waiters
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- What a taken report read under a take finishes with: some stepping `ReachG` reaches, the settle owed to the take. -/
def FinishesG (s : State) (t : Core.Time) (r : Report) (G : Option GroupTake) (X : Stepping) : Prop :=
  ∃ st, ReachG s t r G st ∧ X = reportOn.settleOwed st

theorem finishesG_ite {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {p : Prop} [Decidable p]
    {a b : Id Stepping} (ha : FinishesG s t r G (Id.run a)) (hb : FinishesG s t r G (Id.run b)) :
    FinishesG s t r G (Id.run (if p then a else b)) := by
  split
  · exact ha
  · exact hb

theorem finishesG_owed {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : ReachG s t r G st) : FinishesG s t r G (Id.run (pure (reportOn.settleOwed st) : Id Stepping)) :=
  ⟨st, h, rfl⟩

theorem finishesG_owed' {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping}
    (h : ReachG s t r G st) : FinishesG s t r G (reportOn.settleOwed st) := ⟨st, h, rfl⟩

theorem PreG.base' {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row G) : PreG s t r G st := PreG.base row h

theorem PreG.plain' {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping} {f : Effect}
    (h : PreG s t r G st) (hq : Quiet f) : PreG s t r G (emit st f).2 := PreG.plain f hq h

theorem ReachG.plain' {s : State} {t : Core.Time} {r : Report} {G : Option GroupTake} {st : Stepping} {f : Effect}
    (h : ReachG s t r G st) (hq : Quiet f) : ReachG s t r G (emit st f).2 := ReachG.plain f hq h

open Lean Elab Tactic Meta in
/-- One step of `ReachG` or `PreG` by the head of the stepping the goal names: `reach_at_step` for the take. -/
elab "reach_g_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.PreG
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine PreG.plain' (f := $f) ?_ (quiet_of rfl))
    else `(tactic| refine ReachG.plain' (f := $f) ?_ (quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply PreG.ite)
    | some ``ite, false => `(tactic| apply ReachG.ite)
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply ReachG.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply ReachG.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply ReachG.settleRound)
    | _, false => `(tactic| apply ReachG.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply PreG.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply PreG.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply PreG.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply PreG.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply PreG.rows)
    | _, true => throwError "reach_g_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

set_option maxHeartbeats 1000000 in
/-- `reportOn_takenAtUnder_current` as the stepping, its take carried. -/
theorem reportOn_takenG_current {s : State} {t : Core.Time} {r : Report} (g : GroupTake)
    (h : Taken s r) (hC : Current s r) :
    FinishesG s t r (some g) (reportOn { s, effects := [], «at» := t, group := some g } r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Option.isSome_some, Option.any_some, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6,
    l7, l8, fwk]
  repeat' (with_reducible apply finishesG_ite)
  all_goals first | with_reducible apply finishesG_owed | with_reducible apply finishesG_owed'
  all_goals repeat' reach_g_step
  all_goals (apply PreG.base'; rfl)

set_option maxHeartbeats 1000000 in
/-- `reportOn_takenAtUnder_left` as the stepping, its take carried. -/
theorem reportOn_takenG_left {s : State} {t : Core.Time} {r : Report} (g : GroupTake)
    (h : Taken s r) (hC : ¬ Current s r) :
    FinishesG s t r (some g) (reportOn { s, effects := [], «at» := t, group := some g } r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Option.isSome_some, Option.any_some, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6,
    l7, l8, fwk, hlf]
  repeat' (with_reducible apply finishesG_ite)
  all_goals first | with_reducible apply finishesG_owed | with_reducible apply finishesG_owed'
  all_goals repeat' reach_g_step
  all_goals (apply PreG.base'; rfl)

/-- A taken report read under a take: a `ReachG` stepping, the settle owed to the take. -/
theorem reportOn_takenG {s : State} {t : Core.Time} {r : Report} (g : GroupTake) (h : Taken s r) :
    FinishesG s t r (some g) (reportOn { s, effects := [], «at» := t, group := some g } r) := by
  by_cases hC : Current s r
  · exact reportOn_takenG_current g h hC
  · exact reportOn_takenG_left g h hC

/-! ## The axioms check, at the end: `#print axioms` waits for the proof it reads, and so would every command
after it. -/

/-- info: 'Workflow.C5Reach.reportOn_takenAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportOn_takenAt

/-- info: 'Workflow.C5Reach.report_takenAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_takenAt

end Workflow.C5Reach
