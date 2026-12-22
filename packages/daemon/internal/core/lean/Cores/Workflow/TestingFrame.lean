import Cores.Workflow.Rows.Frame
import Lean.Meta.Tactic.Simp.Simproc
import Lean.Elab.Tactic.ElabTerm

/-!
# What the testing decision writes, for any property each of its writes keeps

The families of main's tree read a report, and every event, through the functions each calls. A tester's report at
testing on a test record that carries a check states serial, and the `testing` event, call the testing decision
(`decideTesting`). This module states once what the decision writes (`Keeps`): an effect of the kinds it emits beside
its move (its notices, the read of the tested head and the wait's bound), the told marks, the pending bounds, the
tester's evidence, the time a task moved, and the move on or back of the task it decides, which stands where it stood
(its task list is the input's), whose report stands (`standingTester`) and which waits on nothing else; a move back
goes to a place the walk takes (`namedReturn`). A property each of these keeps holds after the decision
(`decideTesting_keeps`), after one task's step of the `testing` event (`testingEventStep_keeps`), and after the event
(`testingEvent_keeps`), which steps each task, settles the attestations where a decision moved one, and drops a wait's
pending bound.
-/

namespace Workflow.TestingFrame

open Workflow

open Lean Meta in
/-- A `match` with one alternative on a pair, as the alternative of the pair's projections; on a pair whose second
component is a pair, matched as `(a, b, c)`, as the alternative of the three projections. -/
simproc_decl pairMatchT (_) := fun e => do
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

/-- The kinds of effect the testing decision emits beside its move. -/
abbrev DecisionKind (k : EffectKind) : Prop :=
  k = EffectNotice ∨ k = EffectReadTestedHead ∨ k = EffectWaitBound

/-- What a property of a stepping must keep for the testing decision of the task at `ti` of `st` to keep it: each write
the decision makes, from a stepping whose tasks are `st`'s. A move is of a task whose report stands and which waits on
nothing else. -/
structure Keeps (K : Stepping → Prop) (st : Stepping) (ti : Nat) : Prop where
  emit : ∀ (q : Stepping) (f : Effect), DecisionKind f.kind → K q → K (emit q f).2
  told : ∀ (q : Stepping) (told : List Told), K q → K { q with s.told := told }
  bounds : ∀ (q : Stepping) (ws : List TestingWait), K q → K { q with s.waitBounds := ws }
  evidence : ∀ (q : Stepping) (row : Row) (entry : Run) (fails : Bool), q.s.tasks = st.s.tasks → K q →
    K (settleTesterEvidence q ti row entry fails)
  movedAt : ∀ (q : Stepping) (m : Core.Time), K q → K { q with s.movedAt := m }
  moveOn : ∀ (q : Stepping) (c : Handoff) (n : Notice) (w : StepRecord), q.s.tasks = st.s.tasks →
    (standingTester st.s (st.s.tasks.getD ti default)).2.2 = true → (st.s.tasks.getD ti default).wait = "" →
    K q → K (moveOn q ti c n w)
  returnWork : ∀ (q : Stepping) (rt : Int64) (c : Handoff) (reason : String) (n : Notice) (w : StepRecord),
    q.s.tasks = st.s.tasks → (standingTester st.s (st.s.tasks.getD ti default)).2.2 = true →
    (st.s.tasks.getD ti default).wait = "" →
    (0 < rt → returnRefusal q.s.issue (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at» Testing rt = "") →
    onMain (st.s.tasks.getD ti default) = false →
    K q → K (returnWork q ti rt c reason n w)

/-! ## What a standing report says of its task -/

/-- A task whose tester's report stands runs at a step of testing. -/
theorem standingTester_ok {s : State} {t : Task} (h : (standingTester s t).2.2 = true) :
    (stepAt t t.«at»).2 = true ∧ t.state = TaskRunning ∧ (stepAt t t.«at»).1.phase = Testing := by
  unfold standingTester at h
  simp only [Id.run_bind, Id.run_pure, ↓pairMatchT] at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    refine ⟨?_, ?_, ?_⟩ <;> simp_all

/-- A task whose tester's report stands is one of the list. -/
theorem standing_lt {s : State} {l : List Task} {ti : Nat} (h : (standingTester s (l.getD ti default)).2.2 = true) :
    ti < l.length := by
  refine Classical.byContradiction fun hn => ?_
  have hd : l.getD ti default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hn)]
    rfl
  rw [hd] at h
  exact absurd (standingTester_ok h).2.1 (by decide)

theorem of_not_not_bool {b : Bool} (h : ¬ (!b) = true) : b = true := by simpa using h

theorem eq_of_not_bne {a b : String} (h : ¬ (a != b) = true) : a = b := by simpa using h

/-- The decision sends back no task on main: `failedOnMain` holds every task on main. -/
theorem off_of_failedOnMain {st : Stepping} {t : Task} {row : Row} (h : ¬ (failedOnMain st t row).2 = true) :
    onMain t = false := by
  cases hm : onMain t
  · rfl
  · exact absurd (by simp [failedOnMain, hm]) h

/-- The branch past a fail test that found no fail, and a zero test that found some. -/
theorem absurd_fails {n : Nat} {P : Prop} (h1 : ¬ n > 0) (h2 : ¬ (n == 0) = true) : P :=
  absurd (Nat.pos_of_ne_zero fun e => h2 (by simp [e])) h1

/-! ## The writes beside the move -/

/-- `settleTesterEvidence` writes the evidence alone. -/
theorem settleTesterEvidence_eq (st : Stepping) (ti : Nat) (row : Row) (entry : Run) (fails : Bool) :
    ∃ E, settleTesterEvidence st ti row entry fails = { st with s.evidence := E } := by
  unfold settleTesterEvidence
  simp only [Id.run_bind, Id.run_pure]
  refine Rows.forIn_inv (β := Stepping × Nat) _ _ _ (fun p => ∃ E, p.1 = { st with s.evidence := E })
    ⟨st.s.evidence, rfl⟩ ?_
  intro _ p hp
  obtain ⟨q, i⟩ := p
  obtain ⟨E, hE⟩ := hp
  change q = { st with s.evidence := E } at hE
  subst hE
  repeat' split
  all_goals exact ⟨_, rfl⟩

theorem settleTesterEvidence_tasks (st : Stepping) (ti : Nat) (row : Row) (entry : Run) (fails : Bool) :
    (settleTesterEvidence st ti row entry fails).s.tasks = st.s.tasks := by
  obtain ⟨E, hE⟩ := settleTesterEvidence_eq st ti row entry fails
  rw [hE]

/-- A positive named return is one the walk takes from the task's place. -/
theorem namedReturn_pos (issue : String) (t : Task) (row : Row) (h : 0 < namedReturn issue t row) :
    returnRefusal issue t t.«at» Testing (namedReturn issue t row) = "" := by
  unfold namedReturn at h ⊢
  by_cases hc : (row.returnTo <= 0 || returnRefusal issue t t.«at» Testing row.returnTo != "") = true
  · rw [if_pos hc] at h
    exact absurd h (by decide)
  · rw [if_neg hc]
    have h2 : ¬ (returnRefusal issue t t.«at» Testing row.returnTo != "") = true :=
      fun h' => hc (by rw [h', Bool.or_true])
    simpa using h2

/-- A branch of a decision, read case by case: `split` stalls on the whole term of `decideTesting`. -/
theorem keeps_ite_snd {K : Stepping → Prop} {c : Prop} [Decidable c] {a b : Id (Bool × Stepping)}
    (ha : c → K (Id.run a).2) (hb : ¬ c → K (Id.run b).2) : K (Id.run (if c then a else b)).2 := by
  by_cases hc : c
  · rw [if_pos hc]; exact ha hc
  · rw [if_neg hc]; exact hb hc

theorem keeps_run_snd {K : Stepping → Prop} {x : Id (Bool × Stepping)} (h : K x.2) : K (Id.run x).2 := h

theorem keeps_pure_snd {K : Stepping → Prop} {p : Bool × Stepping} (h : K p.2) :
    K (pure p : Id (Bool × Stepping)).2 := h

theorem keeps_pair_snd {K : Stepping → Prop} {b : Bool} {x : Stepping} (h : K x) : K (b, x).2 := h

section
variable {K : Stepping → Prop} {st : Stepping} {ti : Nat} (hk : Keeps K st ti)
include hk

theorem askTestingBound_keeps {q : Stepping} (h : K q) (w : TestingWait) : K (askTestingBound q w) := by
  unfold askTestingBound
  exact hk.bounds _ _ (hk.emit _ _ (Or.inr (Or.inr rfl)) h)

theorem tellTestingWait_keeps {q : Stepping} (h : K q) (t : Task) (row : Row) (m : TestingMove) :
    K (tellTestingWait q t row m) := by
  unfold tellTestingWait
  exact hk.emit _ _ (Or.inl rfl) h

theorem tellTestingBoundOnce_keeps {q : Stepping} (h : K q) (t : Task) (row : Row) (entry : Run)
    (m : TestingMove) : K (tellTestingBoundOnce q t row entry m) := by
  unfold tellTestingBoundOnce
  try dsimp only
  split
  · exact h
  · exact tellTestingWait_keeps hk (hk.told _ _ h) _ _ _

theorem testingWaits_keeps {q : Stepping} (h : K q) (t : Task) (row : Row) (entry : Run) (cause : String)
    (m : TestingMove) : K (testingWaits q t row entry cause m) := by
  unfold testingWaits
  repeat' split
  all_goals first
    | exact h
    | exact tellTestingWait_keeps hk h _ _ _
    | exact tellTestingBoundOnce_keeps hk h _ _ _ _

theorem tellTestingOnMain_keeps {q : Stepping} (h : K q) (t : Task) (row : Row) (entry : Run) (m : TestingMove)
    (failed : List String) : K (tellTestingOnMain q t row entry m failed) := by
  unfold tellTestingOnMain
  try dsimp only
  split
  · exact h
  · exact hk.emit _ _ (Or.inl rfl) (hk.told _ _ h)

/-! ## The move -/

theorem moved_moveOn (hS : (standingTester st.s (st.s.tasks.getD ti default)).2.2 = true)
    (hw : (st.s.tasks.getD ti default).wait = "") {R : Stepping} (hR : K R) (hRt : R.s.tasks = st.s.tasks)
    (row : Row) (entry : Run) (fails : Bool) (c : Handoff) (n : Notice) (w : StepRecord) :
    K (moveOn { settleTesterEvidence R ti row entry fails with
      s.movedAt := (settleTesterEvidence R ti row entry fails).«at» } ti c n w) :=
  hk.moveOn _ c n w ((settleTesterEvidence_tasks R ti row entry fails).trans hRt) hS hw
    (hk.movedAt _ _ (hk.evidence _ row entry fails hRt hR))

theorem moved_returnWork (hS : (standingTester st.s (st.s.tasks.getD ti default)).2.2 = true)
    (hw : (st.s.tasks.getD ti default).wait = "") (hm : onMain (st.s.tasks.getD ti default) = false) {R : Stepping}
    (hR : K R) (hRt : R.s.tasks = st.s.tasks) (row : Row) (entry : Run) (fails : Bool) (c : Handoff)
    (reason : String) (n : Notice) (w : StepRecord) :
    K (returnWork { settleTesterEvidence R ti row entry fails with
      s.movedAt := (settleTesterEvidence R ti row entry fails).«at» } ti
      (namedReturn (settleTesterEvidence R ti row entry fails).s.issue
        ((settleTesterEvidence R ti row entry fails).s.tasks.getD ti default) row) c reason n w) :=
  hk.returnWork _ _ c reason n w ((settleTesterEvidence_tasks R ti row entry fails).trans hRt) hS hw
    (namedReturn_pos _ _ _) hm (hk.movedAt _ _ (hk.evidence _ row entry fails hRt hR))

open Lean Elab Tactic Meta in
/-- One write of the testing decision, chosen by the head of the stepping `x` of the goal `K x`, with the section's
`hk : Keeps K st ti`; `exact h` where no write applies. Choosing by the head keeps each step from unfolding the copy. -/
elab "testing_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let x := tgt.appArg!
  let inner : Option Expr := match x with
    | .proj ``Prod 1 e => some e
    | _ => if x.isAppOfArity ``Prod.snd 3 then some x.appArg! else none
  let head := match inner with
    | some e => e.getAppFn.constName?
    | none => x.getAppFn.constName?
  let hk := mkIdent `hk
  let lemma (n : Name) : TacticM (TSyntax `tactic) := `(tactic| apply $(mkIdent n) $hk)
  let plain (n : Name) : TacticM (TSyntax `tactic) := `(tactic| apply $(mkIdent n))
  let tac ← (match inner.isSome, head with
    | true, some ``Id.run => plain `Workflow.TestingFrame.keeps_run_snd
    | true, some ``Pure.pure => plain `Workflow.TestingFrame.keeps_pure_snd
    | true, some ``Prod.mk => plain `Workflow.TestingFrame.keeps_pair_snd
    | true, some ``Workflow.decideTesting => lemma `Workflow.TestingFrame.decideTesting_keeps
    | true, some ``Workflow.emit => lemma `Workflow.TestingFrame.Keeps.emit
    | false, some ``Workflow.tellTestingBoundOnce => lemma `Workflow.TestingFrame.tellTestingBoundOnce_keeps
    | false, some ``Workflow.askTestingBound => lemma `Workflow.TestingFrame.askTestingBound_keeps
    | false, some ``Workflow.testingWaits => lemma `Workflow.TestingFrame.testingWaits_keeps
    | false, some ``Workflow.tellTestingOnMain => lemma `Workflow.TestingFrame.tellTestingOnMain_keeps
    | false, some ``Workflow.moveOn => lemma `Workflow.TestingFrame.moved_moveOn
    | false, some ``Workflow.returnWork => lemma `Workflow.TestingFrame.moved_returnWork
    | _, _ => `(tactic| exact $(mkIdent `h)) : TacticM (TSyntax `tactic))
  evalTactic tac

set_option hygiene false in
/-- Closes every goal the writes of the decision leave: the facts the branches that reach a move tested, an emitted
effect's kind, a stepping's tasks, and `K` of each write by its head (`testing_step`). -/
macro "testing_close" : tactic => `(tactic| repeat' (first
  | exact of_not_not_bool ‹_›
  | exact eq_of_not_bne ‹_›
  | exact Or.inl rfl
  | exact Or.inr (Or.inl rfl)
  | exact Or.inr (Or.inr rfl)
  | rfl
  | exact off_of_failedOnMain ‹_›
  | exact absurd_fails ‹_› ‹_›
  | testing_step))

/-- The testing decision keeps every property each of its writes keeps. -/
theorem decideTesting_keeps (h : K st) (cause : String) : K (decideTesting st ti cause).2 := by
  unfold decideTesting
  simp only [Id.run_bind, Id.run_pure, ↓pairMatchT]
  repeat' (apply keeps_ite_snd <;> intro)
  all_goals try simp only [Id.run_pure]
  all_goals testing_close

/-- One task's step of the `testing` event keeps every property each write of its decision keeps. -/
theorem testingEventStep_keeps (h : K st) (e : TestingEvent) : K (testingEventStep st ti e).2 := by
  unfold testingEventStep
  simp only [Id.run_bind, Id.run_pure, ↓pairMatchT]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals testing_close

end

/-! ## The `testing` event -/

theorem val_pure_yield {β : Type} (b : β) : Rows.ForInStep.val (pure (ForInStep.yield b) : Id (ForInStep β)) = b :=
  rfl

/-- A loop whose every pass keeps `K` of its stepping keeps it. -/
theorem keeps_forIn {α β : Type} {K : Stepping → Prop} {l : List α} {init : Stepping × β}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : K init.1)
    (hf : ∀ a (y : Stepping × β), K y.1 → K (Rows.ForInStep.val (f a y)).1) : K (forIn l init f).1 :=
  Rows.forIn_inv l init f (fun y => K y.1) h0 hf

/-- The decisions of the `testing` event, where the settle of the attestations reaches a property `R` the loop's own
steppings reach: each task's step keeps `K`, and `R` holds of a stepping that keeps `K` and of its settle. -/
theorem testingDecisions_settles (K R : Stepping → Prop) (s : State) («at» : Core.Time) (e : TestingEvent)
    (h0 : K (settleCI { s, effects := [], «at» })) (hdec : ∀ st ti, K st → Keeps K st ti)
    (hsettle : ∀ st, K st → R (settleAttestations st)) (hR : ∀ st, K st → R st) : R (testingDecisions s «at» e) := by
  unfold testingDecisions
  simp only [Id.run_bind, Id.run_pure, Std.Legacy.Range.forIn_eq_forIn_range', ↓pairMatchT]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals first
    | (apply hsettle; apply keeps_forIn)
    | (apply hR; apply keeps_forIn)
  all_goals first
    | exact h0
    | (intro i y hy
       try simp only [↓pairMatchT]
       repeat' split
       all_goals try simp only [val_pure_yield]
       all_goals first
         | exact hy
         | exact testingEventStep_keeps (hdec _ i hy) hy _)

/-- The decisions of the `testing` event keep every property each task's step and the settle of the attestations
keep. -/
theorem testingDecisions_keeps (K : Stepping → Prop) (s : State) («at» : Core.Time) (e : TestingEvent)
    (h0 : K (settleCI { s, effects := [], «at» })) (hdec : ∀ st ti, K st → Keeps K st ti)
    (hsettle : ∀ st, K st → K (settleAttestations st)) : K (testingDecisions s «at» e) :=
  testingDecisions_settles K K s «at» e h0 hdec hsettle fun _ h => h

/-- The `testing` event, where the settle of the attestations reaches a property `R` the drop of a pending bound
keeps: its output is some stepping's that meets `R`. -/
theorem testingEvent_settles (K R : Stepping → Prop) (Q : State × List Effect → Prop) (s : State)
    («at» : Core.Time) (e : TestingEvent) (h0 : K (settleCI { s, effects := [], «at» }))
    (hdec : ∀ st ti, K st → Keeps K st ti)
    (hsettle : ∀ st, K st → R (settleAttestations st)) (hR : ∀ st, K st → R st)
    (hMerge : e.cause = CauseMergeReturn → R (ciMergeReturn { s, effects := [], «at» } e.wait))
    (hReview : e.cause = CauseCIReview → R (ciReviewResult { s, effects := [], «at» } e.wait.task))
    (hReturn : e.cause = CauseCIStepReturn → R (ciStepReturn { s, effects := [], «at» } e.wait))
    (hFixBound : ∀ st, R st → R (ciFixBound st e.wait))
    (hbounds : ∀ (st : Stepping) (ws : List TestingWait), R st → R { st with s.waitBounds := ws })
    (hQ : ∀ st, R st → Q (st.s, st.effects)) : Q (testingEvent s «at» e) := by
  have hD : R (testingDispatch s «at» e) := by
    unfold testingDispatch
    split
    · exact hMerge (by simpa using ‹(e.cause == CauseMergeReturn) = true›)
    · split
      · exact hReview (by simpa using ‹(e.cause == CauseCIReview) = true›)
      · split
        · exact hReturn (by simpa using ‹(e.cause == CauseCIStepReturn) = true›)
        · exact testingDecisions_settles K R s «at» e h0 hdec hsettle hR
  unfold testingEvent
  dsimp only
  split
  · apply hQ
    apply hbounds
    split
    · exact hFixBound _ hD
    · exact hD
  · exact hQ _ hD

/-- The `testing` event keeps every property its decisions, the settle of the attestations and the drop of a pending
bound keep: its output is some stepping's that keeps it. -/
theorem testingEvent_keeps (K : Stepping → Prop) (Q : State × List Effect → Prop) (s : State) («at» : Core.Time)
    (e : TestingEvent) (h0 : K (settleCI { s, effects := [], «at» })) (hdec : ∀ st ti, K st → Keeps K st ti)
    (hsettle : ∀ st, K st → K (settleAttestations st))
    (hMerge : e.cause = CauseMergeReturn → K (ciMergeReturn { s, effects := [], «at» } e.wait))
    (hReview : e.cause = CauseCIReview → K (ciReviewResult { s, effects := [], «at» } e.wait.task))
    (hReturn : e.cause = CauseCIStepReturn → K (ciStepReturn { s, effects := [], «at» } e.wait))
    (hFixBound : ∀ st, K st → K (ciFixBound st e.wait))
    (hbounds : ∀ (st : Stepping) (ws : List TestingWait), K st → K { st with s.waitBounds := ws })
    (hQ : ∀ st, K st → Q (st.s, st.effects)) : Q (testingEvent s «at» e) :=
  testingEvent_settles K K Q s «at» e h0 hdec hsettle (fun _ h => h) hMerge hReview hReturn hFixBound hbounds hQ

end Workflow.TestingFrame

/-- info: 'Workflow.TestingFrame.decideTesting_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.TestingFrame.decideTesting_keeps
/-- info: 'Workflow.TestingFrame.testingEvent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.TestingFrame.testingEvent_keeps
