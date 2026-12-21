import Cores.Workflow.TestingRules
import Cores.Workflow.Rows.Frame
import Lean.Meta.Tactic.Simp.Simproc
import Lean.Elab.Tactic.ElabTerm

/-!
# What the testing decision writes, for any property each of its writes keeps

The families of main's tree read a report, and every event, through the functions each calls. A tester's report at
testing on a test record that carries a check states serial, and the `testing` event, call the testing decision
(`decideTesting`, which is `TestingRules.decision`: `testing_rule`). This module states once what the decision writes
(`Keeps`): an effect of the kinds it emits beside its move (its notices, the read of the tested head and the wait's
bound), the told marks, the pending bounds, the tester's evidence, the time a task moved, and the move on or back of the
task it decides, which stands where it stood (its task list is the input's), and whose report waits
(`TestingRules.Waits`); a move back goes to a place the walk takes (`namedReturn`). A property each of these keeps
holds after the decision (`decideTesting_keeps`) and after the `testing` event (`testingEvent_keeps`), which decides
each waiting report, settles the attestations where a decision moved a task, and drops a wait's pending bound.
-/

namespace Workflow.TestingFrame

open Workflow TestingRules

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
the decision makes, from a stepping whose tasks are `st`'s. -/
structure Keeps (K : Stepping → Prop) (st : Stepping) (ti : Nat) : Prop where
  emit : ∀ (q : Stepping) (f : Effect), DecisionKind f.kind → K q → K (emit q f).2
  told : ∀ (q : Stepping) (told : List Told), K q → K { q with s.told := told }
  bounds : ∀ (q : Stepping) (ws : List TestingWait), K q → K { q with s.waitBounds := ws }
  evidence : ∀ (q : Stepping) (row : Row) (entry : Run) (fails : Bool), q.s.tasks = st.s.tasks → K q →
    K (settleTesterEvidence q ti row entry fails)
  movedAt : ∀ (q : Stepping) (m : Core.Time), K q → K { q with s.movedAt := m }
  moveOn : ∀ (q : Stepping) (c : Handoff) (n : Notice) (w : StepRecord), q.s.tasks = st.s.tasks →
    Waits st.s (st.s.tasks.getD ti default) → K q → K (moveOn q ti c n w)
  returnWork : ∀ (q : Stepping) (rt : Int64) (c : Handoff) (reason : String) (n : Notice) (w : StepRecord),
    q.s.tasks = st.s.tasks → Waits st.s (st.s.tasks.getD ti default) →
    (0 < rt → returnRefusal q.s.issue (q.s.tasks.getD ti default) (q.s.tasks.getD ti default).«at» Testing rt = "") →
    K q → K (returnWork q ti rt c reason n w)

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

theorem asked_tasks (st : Stepping) (k : EffectKind) (w : TestingWait) : (asked st k w).s.tasks = st.s.tasks := rfl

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

/-- A task whose report waits is one of the list. -/
theorem waits_lt {s : State} {l : List Task} {ti : Nat} (h : Waits s (l.getD ti default)) : ti < l.length := by
  refine Classical.byContradiction fun hn => ?_
  have hd : l.getD ti default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hn)]
    rfl
  rw [hd] at h
  exact absurd h.2.1 (by decide)

section
variable {K : Stepping → Prop} {st : Stepping} {ti : Nat} (hk : Keeps K st ti)
include hk

theorem asked_keeps {q : Stepping} {k : EffectKind} {w : TestingWait} (hd : DecisionKind k) (h : K q) :
    K (asked q k w) := by
  unfold asked
  exact hk.emit _ _ hd h

theorem boundAsked_keeps {q : Stepping} (h : K q) (w : TestingWait) : K (boundAsked q w) := by
  unfold boundAsked
  exact hk.bounds _ _ (asked_keeps hk (Or.inr (Or.inr rfl)) h)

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

theorem moved_moveOn (hW : Waits st.s (st.s.tasks.getD ti default)) {R : Stepping} (hR : K R)
    (hRt : R.s.tasks = st.s.tasks) (row : Row) (entry : Run) (fails : Bool) (c : Handoff) (n : Notice)
    (w : StepRecord) :
    K (moveOn { settleTesterEvidence R ti row entry fails with
      s.movedAt := (settleTesterEvidence R ti row entry fails).«at» } ti c n w) :=
  hk.moveOn _ c n w ((settleTesterEvidence_tasks R ti row entry fails).trans hRt) hW
    (hk.movedAt _ _ (hk.evidence _ row entry fails hRt hR))

theorem moved_returnWork (hW : Waits st.s (st.s.tasks.getD ti default)) {R : Stepping} (hR : K R)
    (hRt : R.s.tasks = st.s.tasks) (row : Row) (entry : Run) (fails : Bool) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord) :
    K (returnWork { settleTesterEvidence R ti row entry fails with
      s.movedAt := (settleTesterEvidence R ti row entry fails).«at» } ti
      (namedReturn (settleTesterEvidence R ti row entry fails).s.issue
        ((settleTesterEvidence R ti row entry fails).s.tasks.getD ti default) row) c reason n w) :=
  hk.returnWork _ _ c reason n w ((settleTesterEvidence_tasks R ti row entry fails).trans hRt) hW
    (namedReturn_pos _ _ _) (hk.movedAt _ _ (hk.evidence _ row entry fails hRt hR))

set_option hygiene false in
/-- Closes `K q` where `q` is `st` or the read of the tested head asked of it, its tasks `st`'s. -/
macro "testing_kp" : tactic => `(tactic| first
  | exact h
  | rfl
  | exact asked_keeps hk (Or.inr (Or.inl rfl)) h
  | exact boundAsked_keeps hk h _
  | exact boundAsked_keeps hk (asked_keeps hk (Or.inr (Or.inl rfl)) h) _)

/-- The decision's acts on a report that waits and names a head keep every property each of its writes keeps. -/
theorem actOn_keeps (h : K st) (hW : Waits st.s (st.s.tasks.getD ti default)) (cause : String) (row : Row)
    (entry : Run) (move : TestingMove) : K (actOn st ti cause (st.s.tasks.getD ti default) row entry move).2 := by
  unfold actOn
  simp only [↓pairMatchT]
  repeat' split
  all_goals first
    | (apply testingWaits_keeps hk; testing_kp)
    | (apply tellTestingOnMain_keeps hk; testing_kp)
    | (apply moved_moveOn hk hW <;> testing_kp)
    | (apply moved_returnWork hk hW <;> testing_kp)

/-- The testing decision keeps every property each of its writes keeps. -/
theorem decision_keeps (h : K st) (cause : String) : K (decision st ti cause).2 := by
  unfold decision
  dsimp only
  by_cases hW : Waits st.s (st.s.tasks.getD ti default)
  · rw [if_neg (not_not_intro hW)]
    by_cases hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead = ""
    · rw [if_pos hH]
      by_cases hc : cause = testingCauseReport
      · rw [if_pos hc]
        exact tellTestingBoundOnce_keeps hk h _ _ _ _
      · rw [if_neg hc]
        exact h
    · rw [if_neg hH]
      exact actOn_keeps hk h hW _ _ _ _
  · rw [if_pos hW]
    exact h

theorem decideTesting_keeps (h : K st) (cause : String) : K (decideTesting st ti cause).2 := by
  rw [testing_rule]
  exact decision_keeps hk h cause

end

/-! ## The `testing` event -/

/-- A loop whose every pass keeps `K` of its stepping keeps it. -/
theorem keeps_forIn {α β : Type} {K : Stepping → Prop} {l : List α} {init : Stepping × β}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : K init.1)
    (hf : ∀ a (y : Stepping × β), K y.1 → K (Rows.ForInStep.val (f a y)).1) : K (forIn l init f).1 :=
  Rows.forIn_inv l init f (fun y => K y.1) h0 hf

/-- The `testing` event keeps every property its decisions, the settle of the attestations and the drop of a pending
bound keep: its output is some stepping's that keeps it. -/
theorem testingEvent_keeps (K : Stepping → Prop) (Q : State × List Effect → Prop) (s : State) («at» : Core.Time)
    (e : TestingEvent) (h0 : K { s, effects := [], «at» }) (hdec : ∀ st ti, K st → Keeps K st ti)
    (hsettle : ∀ st, K st → K (settleAttestations st))
    (hbounds : ∀ (st : Stepping) (ws : List TestingWait), K st → K { st with s.waitBounds := ws })
    (hQ : ∀ st, K st → Q (st.s, st.effects)) : Q (testingEvent s «at» e) := by
  unfold testingEvent
  simp only [Id.run_bind, Id.run_pure, Std.Legacy.Range.forIn_eq_forIn_range', ↓pairMatchT]
  repeat' split
  all_goals
    apply hQ
    first
    | (apply hbounds; apply hsettle; apply keeps_forIn)
    | (apply hbounds; apply keeps_forIn)
    | (apply hsettle; apply keeps_forIn)
    | apply keeps_forIn
  all_goals first
    | exact h0
    | (intro i y hy
       try simp only [↓pairMatchT]
       repeat' split
       all_goals first
         | exact hy
         | exact decideTesting_keeps (hdec _ i hy) hy _)

end Workflow.TestingFrame

/-- info: 'Workflow.TestingFrame.decideTesting_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.TestingFrame.decideTesting_keeps
/-- info: 'Workflow.TestingFrame.testingEvent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.TestingFrame.testingEvent_keeps
