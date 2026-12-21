import Cores.ProgressLine.Workflow.C5Frames
import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.ProofsReturn
import Cores.ProgressLine.Workflow.Rows.Return

namespace ProgressLine
open _root_.Workflow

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
    FinishesAt s t r (if p then a else b).run := by sorry

theorem finishesAt_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAt s t r (pure (report.settleStep st) : Id (State × List Effect)).run := by sorry

theorem finishesAt_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : ReachAt s t r st) :
    FinishesAt s t r (report.settleStep st) := by sorry

theorem Pre.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row) : Pre s t r st := by sorry

theorem Pre.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : Pre s t r st)
    (hq : Quiet f) : Pre s t r (emit st f).2 := by sorry

theorem ReachAt.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : ReachAt s t r st) (hq : Quiet f) : ReachAt s t r (emit st f).2 := by sorry

open Lean Elab Tactic Meta in
/-- One step of `ReachAt` or `Pre` by the head of the stepping the goal names. -/
elab "reach_at_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.C5Reach.Pre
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
    FinishesAt s t r (report s t r) := by sorry

set_option maxHeartbeats 1000000 in
/-- `report_takenAt` where the report is not of the task's current run. -/
theorem report_takenAt_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    FinishesAt s t r (report s t r) := by sorry

/-- `report_taken`, with the task each move moves: a taken report's output is a `ReachAt` stepping,
settled. Its two cases are separate lemmas, so they elaborate in parallel. -/
theorem report_takenAt {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : FinishesAt s t r (report s t r) := by sorry

/-! ## A `Pre` stepping moves no task -/

/-- Each task's id, place, line, state and wait. -/
def Places (l : List Task) : List (String × Int64 × List LineStep × TaskState × String) :=
  l.map fun t => (t.id, t.«at», t.line, t.state, t.wait)

theorem forIn_keep {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by sorry

theorem places_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id ∧
    (l.getD i default).«at» = x.«at» ∧ (l.getD i default).line = x.line ∧ (l.getD i default).state = x.state ∧
      (l.getD i default).wait = x.wait) : Places (l.set i x) = Places l := by sorry

/-- What a `Pre` stepping keeps of the input: each task's id, place, line, state and wait, and the plan's
settings. -/
def Kept (s : State) (st : Stepping) : Prop :=
  Places st.s.tasks = Places s.tasks ∧ st.s.attests = s.attests ∧ st.s.lingers = s.lingers

theorem keepAttestations_kept {s : State} {st : Stepping} (h : Kept s st) (ti : Nat) (r : Report)
    (kept : List Attestation) : Kept s (keepAttestations st ti r kept) := by sorry

theorem tellLateReview_kept {s : State} {st : Stepping} (h : Kept s st) (ti : Nat) (entry : Int64) (c : Handoff)
    (row : Row) : Kept s (tellLateReview st ti entry c row) := by sorry

theorem Pre.kept {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Pre s t r st) : Kept s st := by sorry

theorem Kept.getD {s : State} {st : Stepping} (h : Kept s st) (i : Nat) :
    (st.s.tasks.getD i default).id = (s.tasks.getD i default).id ∧
      (st.s.tasks.getD i default).«at» = (s.tasks.getD i default).«at» ∧
      (st.s.tasks.getD i default).line = (s.tasks.getD i default).line := by sorry

theorem Kept.ids {s : State} {st : Stepping} (h : Kept s st) : st.s.tasks.map (·.id) = s.tasks.map (·.id) := by sorry

/-! ## A move keeps the place of the task it holds -/

theorem passRecorded_at (st : Stepping) (j : Nat) :
    (SettleFrame.passRecorded st j).1.«at» = (st.s.tasks.getD j default).«at» := by sorry

/-- `passAttested` keeps the place of the task it passes. -/
theorem passAttested_at (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    ((passAttested st j).2.s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» := by sorry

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

theorem WaitOK.of_wait {T : Task} (hw : T.wait ≠ WaitAttestation) : WaitOK s r T := by sorry

theorem WaitOK.of_state {T : Task} (hs : T.state ≠ TaskRunning) : WaitOK s r T := by sorry

theorem WaitOK.fields {t u : Task} (h : WaitOK s r t) (h1 : u.id = t.id) (h2 : u.«at» = t.«at») (h3 : u.state = t.state)
    (h4 : u.wait = t.wait) : WaitOK s r u := by sorry

theorem WaitOK.src {u : Task} (h1 : u.id = (Case.task s r).id) (h2 : u.«at» = (Case.task s r).«at») : WaitOK s r u := by sorry

theorem waitOK_default : WaitOK s r (default : Task) := by sorry

theorem Waits.input : Waits s r s.tasks := by sorry

theorem Waits.getD {l : List Task} (h : Waits s r l) (i : Nat) : WaitOK s r (l.getD i default) := by sorry

theorem Waits.set {l : List Task} {i : Nat} {u : Task} (h : Waits s r l) (hu : WaitOK s r u) :
    Waits s r (l.set i u) := by sorry

/-- The tasks of `b` are `a`'s, or made done. -/
theorem Waits.whole {a b : Stepping} (h : Waits s r a.s.tasks) (hW : SettleFrame.Whole a b) : Waits s r b.s.tasks := by sorry

/-- The tasks of `b` are `a`'s, or made done, but for `j`'s, which is `WaitOK`. -/
theorem Waits.frame {a b : Stepping} {j : Nat} (h : Waits s r a.s.tasks) (hF : SettleFrame.Frame j a b)
    (hj : WaitOK s r (b.s.tasks.getD j default)) : Waits s r b.s.tasks := by sorry

theorem emit_tasks (st : Stepping) (f : Effect) : (emit st f).2.s.tasks = st.s.tasks := by sorry

theorem tellEnded_tasks (st : Stepping) (n : Notice) : (tellEnded st n).s.tasks = st.s.tasks := by sorry

theorem mootOwed_tasks (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.tasks = st.s.tasks := by sorry

theorem leftFrom_tasks (st : Stepping) (t : Task) (dest : Int64) :
    (leftFrom st t dest).s.tasks = st.s.tasks := by sorry

theorem owe_tasks (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.tasks = st.s.tasks := by sorry

theorem forget_tasks (st : Stepping) (task : String) : (forgetRunningAgent st task).s.tasks = st.s.tasks := by sorry

theorem remember_tasks (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.tasks = st.s.tasks := by sorry

theorem rememberHeld_tasks (st : Stepping) (task : String) : (rememberHeldRetroAgent st task).s.tasks = st.s.tasks := by sorry

theorem mootAgentTask_tasks' (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := by sorry

theorem doneState_ne (s' : State) (t : Task) : doneState s' t ≠ TaskRunning := by sorry

theorem waits_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Waits s r x.s.tasks) (ht : WaitOK s r t) : Waits s r (holdsStart x t mb c n).2.s.tasks := by sorry

theorem waits_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Waits s r x.s.tasks) : Waits s r (waitAgent x t step start since).s.tasks := by sorry

theorem waits_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : Waits s r x.s.tasks) : Waits s r (takeMerge x t step claim n).s.tasks := by sorry

set_option backward.split false in
theorem waits_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Waits s r x.s.tasks) :
    Waits s r (enterReady x t step claim mb c reason n fromAgent failed).s.tasks := by sorry

theorem waits_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Waits s r x.s.tasks) (ht : WaitOK s r t) : Waits s r (enter x t mb c reason n).s.tasks := by sorry

theorem Waits.set' {l : List Task} {i : Nat} {u : Task} (h : Waits s r l) (hu : i < l.length → WaitOK s r u) :
    Waits s r (l.set i u) := by sorry

/-- `ti`'s task in `st`, if there is one, stands at the report task's id and place. -/
def SrcAt (s : State) (r : Report) (st : Stepping) (ti : Nat) : Prop :=
  ti < st.s.tasks.length → (st.s.tasks.getD ti default).id = (Case.task s r).id ∧
    (st.s.tasks.getD ti default).«at» = (Case.task s r).«at»

theorem SrcAt.same {a b : Stepping} {ti : Nat} (h : SrcAt s r a ti) (ht : b.s.tasks = a.s.tasks) : SrcAt s r b ti := by sorry

theorem SrcAt.whole {a b : Stepping} {ti : Nat} (h : SrcAt s r a ti) (hW : SettleFrame.Whole a b) :
    SrcAt s r b ti := by sorry

theorem SrcAt.put {a b : Stepping} {ti : Nat} {u : Task} (h : SrcAt s r a ti) (hb : b.s.tasks = putTask a.s.tasks ti u)
    (hu : u.id = (a.s.tasks.getD ti default).id ∧ u.«at» = (a.s.tasks.getD ti default).«at») : SrcAt s r b ti := by sorry

theorem SrcAt.waitOK {a : Stepping} {ti : Nat} {u : Task} (h : SrcAt s r a ti)
    (hu : u.id = (a.s.tasks.getD ti default).id ∧ u.«at» = (a.s.tasks.getD ti default).«at») :
    ti < a.s.tasks.length → WaitOK s r u := by sorry

theorem waits_waitAttestation {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (waitAttestation st ti).s.tasks ∧ SrcAt s r (waitAttestation st ti) ti := by sorry

theorem waits_mergeAttested {Y : Stepping} {ti : Nat} (h : Waits s r Y.s.tasks) :
    Waits s r (mergeAttested Y ti).2.s.tasks := by sorry

theorem srcAt_mergeAttested {Y : Stepping} {ti : Nat} (h : SrcAt s r Y ti) : SrcAt s r (mergeAttested Y ti).2 ti := by sorry

set_option backward.split false in
theorem waits_passAttested {st : Stepping} {ti : Nat} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (passAttested st ti).2.s.tasks := by sorry

theorem eq_of_not_bne' {a b : String} (h : ¬ (a != b) = true) : a = b := by sorry

theorem wait_set_self {l : List Task} {i : Nat} {R : Task} (hR : R.wait = "") :
    ((l.set i R).getD i default).wait = "" := by sorry

set_option backward.split false in
/-- A move that does not hold the task for its attestation leaves the task waiting for nothing. -/
theorem passAttested_clears (st : Stepping) (ti : Nat) :
    (passAttested st ti).1 = false → ((passAttested st ti).2.s.tasks.getD ti default).wait = "" := by sorry

set_option backward.split false in
theorem waits_moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (moveOn st ti c n w).s.tasks := by sorry

theorem forIn_keep' {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (forIn l init f) := by sorry

theorem returnAttested_false {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) : (returnAttested st ti c).2 = st := by sorry

theorem returnedInput_wait (s' : State) (id : String) : (returnedInput s' id).wait = "" := by sorry

theorem waits_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {id : String}
    (h : Waits s r p.s.tasks) : Waits s r (returnInputStep p t row c id).s.tasks := by sorry

theorem waits_returnAttested {st : Stepping} {ti : Nat} {c : Handoff}
    (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) : Waits s r (returnAttested st ti c).2.s.tasks := by sorry

set_option backward.split false in
theorem waits_returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (returnWork st ti rt c reason n w).s.tasks := by sorry

theorem waits_tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {rd : Round} (h : Waits s r st.s.tasks) :
    Waits s r (tellStuckMergeState st t row rd).s.tasks := by sorry

set_option backward.split false in
theorem waits_settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Waits s r st.s.tasks) (hs : SrcAt s r st ti) :
    Waits s r (settleRound st ti row before at' c n w).s.tasks := by sorry

theorem Kept.waits {st : Stepping} (h : Kept s st) : Waits s r st.s.tasks := by sorry

theorem Kept.srcAt {st : Stepping} (h : Kept s st) : SrcAt s r st (Case.index s r) := by sorry

/-! ## The ids the report path keeps -/

/-- The ids of a list's tasks. -/
abbrev ids (l : List Task) : List String := l.map (·.id)

theorem returnedInput_id (s' : State) (id : String) :
    (returnedInput s' id).id = (s'.tasks.getD (taskIndex s'.tasks id).1 default).id := by sorry

theorem ids_returnInputStep (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String)
    (hfound : id ∈ ids p.s.tasks) (hN : (ids p.s.tasks).Nodup) :
    ids (returnInputStep p t row c id).s.tasks = ids p.s.tasks := by sorry

theorem ids_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) (hN : (ids st.s.tasks).Nodup) :
    ids (returnAttested st ti c).2.s.tasks = ids st.s.tasks := by sorry

theorem found_at {l : List Task} {i : Nat} (hi : i < l.length) : (taskIndex l (l.getD i default).id).2 = true := by sorry

theorem ids_put {l : List Task} {i : Nat} {u : Task} {X : List String} (hu : u.id = (l.getD i default).id)
    (h : ids l = X) : ids (putTask l i u) = X := by sorry

theorem found_put {l : List Task} {i : Nat} {u : Task} (hu : u.id = (l.getD i default).id) (hi : i < l.length) :
    (taskIndex (putTask l i u) u.id).2 = true := by sorry

theorem nodup_put {l : List Task} {i : Nat} {u : Task} (hu : u.id = (l.getD i default).id) (hN : (ids l).Nodup) :
    (ids (putTask l i u)).Nodup := by sorry

theorem ids_enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (hf : (taskIndex st.s.tasks t.id).2 = true) (hN : (ids st.s.tasks).Nodup) :
    ids (enter st t mb c reason n).s.tasks = ids st.s.tasks := by sorry

theorem ids_moveOn (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (moveOn st ti c n w).s.tasks = ids st.s.tasks := by sorry

set_option backward.split false in
theorem ids_returnWork (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (returnWork st ti rt c reason n w).s.tasks = ids st.s.tasks := by sorry

theorem tellStuckMergeState_tasks (st : Stepping) (t : Task) (row : Row) (rd : Round) :
    (tellStuckMergeState st t row rd).s.tasks = st.s.tasks := by sorry

set_option backward.split false in
theorem ids_settleRound (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at' : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord) (hN : (ids st.s.tasks).Nodup) (hti : ti < st.s.tasks.length) :
    ids (settleRound st ti row before at' c n w).s.tasks = ids st.s.tasks := by sorry

/-- What the report path's steppings keep: who waits for attestation, and with distinct ids, the ids. -/
theorem ReachAt.reached {t : Core.Time} {X : Stepping} (hT : Taken s r) (h : ReachAt s t r X) :
    Waits s r X.s.tasks ∧ (C5Frames.DistinctTasks s → ids X.s.tasks = ids s.tasks) := by sorry

/-! ## The axioms check, at the end: `#print axioms` waits for the proof it reads, and so would every command
after it. -/


end Workflow.C5Reach

end ProgressLine
