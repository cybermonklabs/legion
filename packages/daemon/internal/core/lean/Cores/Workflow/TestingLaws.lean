import Cores.Workflow.TestingRules

/-!
# What the testing decision leaves, read from doc.go

The clauses of doc.go's "The testing decision" on what a decision moves, asks, tells and holds: a report that does not
stand moves nothing, only the states at its tested head decide it, at the report a wait asks the bound of the report's
wait and holds it pending, a wait-bound tells once, and the rest. Each is a property of the function it constrains
(`FenceUnmetMovesNothing` and the rest, proved of the copy by `fence_unmet_moves_nothing` and the rest), so that a
plant of one changed condition, one `Faults/Testing*.lean` each, is refuted by a concrete run of
`Witnesses/Testing.lean`.
-/

namespace Workflow

open TestingRules

/-- doc.go: "Tested holds no entry of T at head, or its FenceReached is false: T waits for the fence", and "A wait
moves nothing". -/
def FenceUnmetMovesNothing (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (cause : String),
    (∀ ts, entryAt st.s.tested (st.s.tasks.getD ti default).id
      (reportRow st.s (st.s.tasks.getD ti default)).testedHead = some ts → ts.fenceReached = false) →
    (decideFn st ti cause).1 = false ∧ (decideFn st ti cause).2.s.tasks = st.s.tasks

/-- doc.go: only a tester's report that is completed, SerialKnown and with no verdict stands on the states, so a fail
state that arrives before the tester's report moves nothing and changes nothing. -/
def EarlyFailMovesNothing (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (cause : String), ¬ Stands st.s (st.s.tasks.getD ti default) →
    decideFn st ti cause = (false, st)

/-- doc.go: the decision "reads the states at head, the row's TestedHead": states held at any other head do not
change whether the task moves. -/
def TestedHeadOnly (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (cause : String) (tested : List TestedStates),
    entryAt tested (st.s.tasks.getD ti default).id (reportRow st.s (st.s.tasks.getD ti default)).testedHead =
      entryAt st.s.tested (st.s.tasks.getD ti default).id (reportRow st.s (st.s.tasks.getD ti default)).testedHead →
    (decideFn { st with s.tested := tested } ti cause).1 = (decideFn st ti cause).1

/-- doc.go: "A wait moves nothing. At the report it emits wait_bound with the report's wait": T, the Entry of the
tester's run, the row's Completed, Record and Serial. -/
def ReportAsksBound (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), Waits st.s (st.s.tasks.getD ti default) →
    (reportRow st.s (st.s.tasks.getD ti default)).testedHead ≠ "" →
    (ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
      (reportRow st.s (st.s.tasks.getD ti default)).testedHead).waitsFor ≠ "" →
    ∃ e ∈ (decideFn st ti testingCauseReport).2.effects, e.kind = EffectWaitBound ∧
      e.wait.task = (st.s.tasks.getD ti default).id ∧
      e.wait.entry = (reportRun st.s (st.s.tasks.getD ti default)).entry ∧
      e.wait.completed = (reportRow st.s (st.s.tasks.getD ti default)).completed ∧
      e.wait.record = (reportRow st.s (st.s.tasks.getD ti default)).record ∧
      e.wait.serial = (reportRow st.s (st.s.tasks.getD ti default)).serial

/-- doc.go: "at the first wait-bound of the report, any wait, Told marking it": while the report still waits, a second
wait-bound of it emits nothing. -/
def BoundToldOnce (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), Waits st.s (st.s.tasks.getD ti default) →
    (reportRow st.s (st.s.tasks.getD ti default)).testedHead ≠ "" →
    (ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
      (reportRow st.s (st.s.tasks.getD ti default)).testedHead).waitsFor ≠ "" →
    (decideFn (decideFn st ti CauseWaitBound).2 ti CauseWaitBound).2.effects =
      (decideFn st ti CauseWaitBound).2.effects

/-- doc.go: rule 17's row of a tester's report at testing on a serial record holds no verdict, and the evidence it
keeps is pending. -/
def SerialReportKeepsNoVerdict (recordFn : Task → Report → Phase → Row → List Attestation → Row × List Attestation) :
    Prop :=
  ∀ (t : Task) (r : Report) (row : Row) (kept : List Attestation), r.role = Tester → r.serialKnown = true →
    (recordFn t r Testing row kept).1.verdict = "" ∧ ∀ a ∈ (recordFn t r Testing row kept).2, a.verdict = ""

/-- doc.go: at the report a wait "emits wait_bound with the report's wait, adds that wait to WaitBounds": the report's
wait is the last pending bound, after every bound pending before. -/
def ReportHoldsBound (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), Waits st.s (st.s.tasks.getD ti default) →
    (reportRow st.s (st.s.tasks.getD ti default)).testedHead ≠ "" →
    (ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
      (reportRow st.s (st.s.tasks.getD ti default)).testedHead).waitsFor ≠ "" →
    (decideFn st ti testingCauseReport).2.s.waitBounds =
      st.s.waitBounds ++ [testingWaitOf (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
        (reportRun st.s (st.s.tasks.getD ti default)) (reportRow st.s (st.s.tasks.getD ti default)).testedHead]

/-- doc.go: "head is "": at the report, notice (phase-finished) tells Owner ..., and Told marks it under
"testing-wait-bound" for the report (its key)". -/
def NoHeadMarksBound (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), Stands st.s (st.s.tasks.getD ti default) →
    (reportRow st.s (st.s.tasks.getD ti default)).testedHead = "" →
    ({ kind := ToldTestingBound,
       key := testingReportKey st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default)) } :
      Told) ∈ (decideFn st ti testingCauseReport).2.s.told

/-- doc.go: "A wait-bound also drops every entry of WaitBounds equal to its Wait": after a wait-bound event no pending
bound equal to its wait stays, whatever the event decided. -/
def WaitBoundDropsItsWait (eventFn : State → Core.Time → TestingEvent → State × List Effect) : Prop :=
  ∀ (s : State) («at» : Core.Time) (w : TestingWait),
    w ∉ (eventFn s «at» { cause := CauseWaitBound, wait := w }).1.waitBounds

/-- doc.go: "T waits for something of its own, its join: nothing is decided. At the report the decision emits
wait_bound with the report's wait and adds it to WaitBounds": no cause moves T or changes a task, and only the report
holds a bound. A wait for the agent reaches no report of its own, since rule 9a refuses it. -/
def TaskWaitDecidesNothing (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (cause : String), Stands st.s (st.s.tasks.getD ti default) →
    (reportRow st.s (st.s.tasks.getD ti default)).testedHead ≠ "" → (st.s.tasks.getD ti default).wait ≠ "" →
    (decideFn st ti cause).1 = false ∧ (decideFn st ti cause).2.s.tasks = st.s.tasks ∧
    (decideFn st ti cause).2.s.waitBounds = st.s.waitBounds ++
      (if cause = testingCauseReport then
        [testingWaitOf (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
          (reportRun st.s (st.s.tasks.getD ti default)) (reportRow st.s (st.s.tasks.getD ti default)).testedHead]
      else [])

/-- doc.go: while T waits for something of its own, its join, "at the first wait-bound of the report, notice
(phase-finished) tells Owner, WaitsFor task-wait, what T waits for ..., and Told marks it under "testing-wait-bound"
for the report": the wait-bound of a standing report moves nothing and changes no task, leaves that mark, and a second
one changes nothing.
-/
def TaskWaitBoundMarks (stepFn : Stepping → Nat → TestingEvent → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (w : TestingWait), Stands st.s (st.s.tasks.getD ti default) →
    (st.s.tasks.getD ti default).wait ≠ "" → w.task = (st.s.tasks.getD ti default).id →
    w.completed = (reportRow st.s (st.s.tasks.getD ti default)).completed →
    w.record = (reportRow st.s (st.s.tasks.getD ti default)).record →
    w.serial = (reportRow st.s (st.s.tasks.getD ti default)).serial →
    (stepFn st ti { cause := CauseWaitBound, wait := w }).1 = false ∧
    (stepFn st ti { cause := CauseWaitBound, wait := w }).2.s.tasks = st.s.tasks ∧
    ({ kind := ToldTestingBound,
       key := testingReportKey st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default)) } :
      Told) ∈ (stepFn st ti { cause := CauseWaitBound, wait := w }).2.s.told ∧
    stepFn (stepFn st ti { cause := CauseWaitBound, wait := w }).2 ti { cause := CauseWaitBound, wait := w } =
      (false, (stepFn st ti { cause := CauseWaitBound, wait := w }).2)

namespace TestingRules

/-! ## What a decision leaves -/

theorem tellTestingBoundOnce_shape (st : Stepping) (t : Task) (row : Row) (entry : Run) (m : TestingMove) :
    ∃ (told : List Told) (le : Core.EffectID) (extra : List Effect),
      tellTestingBoundOnce st t row entry m =
        { st with s := { st.s with told, lastEffect := le }, effects := st.effects ++ extra } := by
  unfold tellTestingBoundOnce
  by_cases h : st.s.told.contains { kind := ToldTestingBound, key := testingReportKey st.s t row } = true
  · simp only [h, ↓reduceIte]
    exact ⟨st.s.told, st.s.lastEffect, [], by simp⟩
  · simp only [h, Bool.false_eq_true, ↓reduceIte]
    exact ⟨_, _, _, rfl⟩

theorem testingWaits_shape (st : Stepping) (t : Task) (row : Row) (entry : Run) (cause : String) (m : TestingMove) :
    ∃ (told : List Told) (le : Core.EffectID) (extra : List Effect),
      testingWaits st t row entry cause m =
        { st with s := { st.s with told, lastEffect := le }, effects := st.effects ++ extra } := by
  unfold testingWaits
  by_cases h1 : (cause == testingCauseReport) = true
  · simp only [h1, ↓reduceIte]
    exact ⟨st.s.told, _, _, rfl⟩
  by_cases h2 : (cause == CauseHeadUnread && m.waitsFor == WaitsForHead) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact ⟨st.s.told, _, _, rfl⟩
  by_cases h3 : (cause == CauseWaitBound) = true
  · by_cases hf : (m.waitsFor == WaitsForFence) = true <;>
      simp only [h1, h2, h3, hf, Bool.false_eq_true, ↓reduceIte] <;>
      exact tellTestingBoundOnce_shape _ _ _ _ _
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact ⟨st.s.told, st.s.lastEffect, [], by simp⟩

theorem tellTestingBoundOnce_tasks (st : Stepping) (t : Task) (row : Row) (entry : Run) (m : TestingMove) :
    (tellTestingBoundOnce st t row entry m).s.tasks = st.s.tasks := by
  obtain ⟨told, le, extra, h⟩ := tellTestingBoundOnce_shape st t row entry m
  rw [h]

theorem testingWaits_waitBounds (st : Stepping) (t : Task) (row : Row) (entry : Run) (cause : String)
    (m : TestingMove) : (testingWaits st t row entry cause m).s.waitBounds = st.s.waitBounds := by
  obtain ⟨told, le, extra, h⟩ := testingWaits_shape st t row entry cause m
  rw [h]

theorem testingWaits_tasks (st : Stepping) (t : Task) (row : Row) (entry : Run) (cause : String) (m : TestingMove) :
    (testingWaits st t row entry cause m).s.tasks = st.s.tasks := by
  obtain ⟨told, le, extra, h⟩ := testingWaits_shape st t row entry cause m
  rw [h]

theorem mem_testingWaits {st : Stepping} {t : Task} {row : Row} {entry : Run} {cause : String} {m : TestingMove}
    {e : Effect} (he : e ∈ st.effects) : e ∈ (testingWaits st t row entry cause m).effects := by
  obtain ⟨told, le, extra, h⟩ := testingWaits_shape st t row entry cause m
  rw [h]
  exact List.mem_append_left _ he

theorem mem_asked (st : Stepping) (kind : EffectKind) (w : TestingWait) :
    ∃ e ∈ (asked st kind w).effects, e.kind = kind ∧ e.wait = w :=
  ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

theorem mem_boundAsked (st : Stepping) (w : TestingWait) :
    ∃ e ∈ (boundAsked st w).effects, e.kind = EffectWaitBound ∧ e.wait = w :=
  mem_asked st EffectWaitBound w

theorem mem_put_self {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) : v ∈ put l v cmp := by
  unfold put
  have hb : (binarySearchFunc l v cmp).2 = true → (binarySearchFunc l v cmp).1 < l.length := by
    unfold binarySearchFunc
    dsimp only [Id.run, bind, pure]
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h
    exact h.1
  generalize binarySearchFunc l v cmp = r at hb
  obtain ⟨i, found⟩ := r
  cases found
  · simp
  · simp only [↓reduceIte]
    exact List.mem_iff_getElem.mpr ⟨i, by simpa using hb rfl, by simp⟩

/-- The once-only tell of a report marks it (`ToldTestingBound`, the report's key). -/
theorem tellTestingBoundOnce_marks (st : Stepping) (t : Task) (row : Row) (entry : Run) (m : TestingMove) :
    ({ kind := ToldTestingBound, key := testingReportKey st.s t row } : Told) ∈
      (tellTestingBoundOnce st t row entry m).s.told := by
  unfold tellTestingBoundOnce
  by_cases h : st.s.told.contains { kind := ToldTestingBound, key := testingReportKey st.s t row } = true
  · simp only [h, ↓reduceIte]
    exact List.contains_iff_mem.mp h
  · simp only [h, Bool.false_eq_true, ↓reduceIte]
    show _ ∈ putTold st.s.told _
    exact mem_put_self _ _ _

/-- A report's once-only tell that marked it tells nothing a second time. -/
theorem tellTestingBoundOnce_twice (st : Stepping) (t : Task) (row : Row) (entry : Run) (m : TestingMove) :
    tellTestingBoundOnce (tellTestingBoundOnce st t row entry m) t row entry m = tellTestingBoundOnce st t row entry m := by
  have hin := tellTestingBoundOnce_marks st t row entry m
  obtain ⟨told, le, extra, h⟩ := tellTestingBoundOnce_shape st t row entry m
  have hkey : testingReportKey (tellTestingBoundOnce st t row entry m).s t row = testingReportKey st.s t row := by
    rw [h]
    rfl
  generalize tellTestingBoundOnce st t row entry m = q at hin hkey ⊢
  unfold tellTestingBoundOnce
  simp only [hkey, List.contains_iff_mem.mpr hin, ↓reduceIte]

/-- A wait-bound of a report marks it once, so a second wait-bound of the same report tells nothing. -/
theorem testingWaits_bound_twice (st : Stepping) (t : Task) (row : Row) (entry : Run) (m : TestingMove) :
    testingWaits (testingWaits st t row entry CauseWaitBound m) t row entry CauseWaitBound m =
      testingWaits st t row entry CauseWaitBound m := by
  have h1 : (CauseWaitBound == testingCauseReport) = false := by decide
  have h2 : (CauseWaitBound == CauseHeadUnread && m.waitsFor == WaitsForHead) = false := by
    simp only [Bool.and_eq_false_iff]; left; decide
  have h3 : (CauseWaitBound == CauseWaitBound) = true := by decide
  by_cases hf : (m.waitsFor == WaitsForFence) = true <;>
    simp only [testingWaits, h1, h2, h3, hf, Bool.false_eq_true, ↓reduceIte, tellTestingBoundOnce_twice]

theorem early_fail_moves_nothing : EarlyFailMovesNothing decideTesting := by
  intro st ti cause h
  rw [testing_rule, decision_not_stands h]

theorem fence_unmet_moves_nothing : FenceUnmetMovesNothing decideTesting := by
  intro st ti cause hf
  rw [testing_rule]
  by_cases hS : Stands st.s (st.s.tasks.getD ti default)
  rotate_left
  · rw [decision_not_stands hS]
    exact ⟨rfl, rfl⟩
  by_cases hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead = ""
  · rw [decision_no_head hS hH]
    by_cases hc : cause = testingCauseReport
    · rw [if_pos hc]
      exact ⟨rfl, tellTestingBoundOnce_tasks st (st.s.tasks.getD ti default)
        (reportRow st.s (st.s.tasks.getD ti default)) (reportRun st.s (st.s.tasks.getD ti default))
        { waitsFor := WaitsForTestedHead, record := (reportRow st.s (st.s.tasks.getD ti default)).record }⟩
    · rw [if_neg hc]
      exact ⟨rfl, rfl⟩
  by_cases hw : (st.s.tasks.getD ti default).wait = ""
  rotate_left
  · rw [decision_task_wait hS hH hw]
    by_cases hc : cause = testingCauseReport
    · rw [if_pos hc]
      exact ⟨rfl, rfl⟩
    · rw [if_neg hc]
      exact ⟨rfl, rfl⟩
  rw [decision_waits ⟨hS, hw⟩ hH]
  generalize st.s.tasks.getD ti default = t at hf hS hH hw ⊢
  generalize reportRow st.s t = row at hf hH ⊢
  have hm : ruleMove st.s t row row.testedHead = fenceMove row row.testedHead := by
    unfold ruleMove
    cases he : entryAt st.s.tested t.id row.testedHead with
    | none => rfl
    | some ts => simp [hf ts he]
  rw [hm]
  unfold actOn
  have hw' : ((fenceMove row row.testedHead).waitsFor = "") = False := by
    simp only [fenceMove, eq_iff_iff, iff_false]; decide
  simp only [hw', ne_eq, not_false_eq_true, ↓reduceIte, testingWaits_tasks]
  refine ⟨trivial, ?_⟩
  split <;> split <;> rfl


theorem actOn_fst (st : Stepping) (ti : Nat) (cause : String) (t : Task) (row : Row) (entry : Run)
    (move : TestingMove) :
    (actOn st ti cause t row entry move).1 =
      decide (move.waitsFor = "" ∧ ¬ (move.failing ≠ [] ∧ FailsOnMain st.s t row)) := by
  unfold actOn
  by_cases hw : move.waitsFor = "" <;> by_cases hm : (move.failing ≠ [] ∧ FailsOnMain st.s t row) <;>
    simp only [hw, hm, ne_eq, not_true_eq_false, not_false_eq_true, ↓reduceIte, and_true, and_false,
      decide_true, decide_false]
  split <;> rfl

theorem tested_head_only : TestedHeadOnly decideTesting := by
  intro st ti cause tested h
  rw [testing_rule, testing_rule]
  by_cases hs : Stands st.s (st.s.tasks.getD ti default)
  rotate_left
  · rw [decision_not_stands hs, decision_not_stands (st := { st with s.tested := tested }) hs]
  by_cases hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead = ""
  · rw [decision_no_head hs hH, decision_no_head (st := { st with s.tested := tested }) hs hH]
  by_cases hw : (st.s.tasks.getD ti default).wait = ""
  rotate_left
  · rw [decision_task_wait hs hH hw, decision_task_wait (st := { st with s.tested := tested }) hs hH hw]
  rw [decision_waits ⟨hs, hw⟩ hH, decision_waits (st := { st with s.tested := tested }) ⟨hs, hw⟩ hH, actOn_fst,
    actOn_fst]
  dsimp only
  generalize st.s.tasks.getD ti default = t at h ⊢
  have hR : reportRow { st.s with tested := tested } t = reportRow st.s t := rfl
  simp only [hR]
  generalize reportRow st.s t = row at h ⊢
  have hM : ruleMove { st.s with tested := tested } t row row.testedHead = ruleMove st.s t row row.testedHead := by
    unfold ruleMove judgedMove OwesRead
    dsimp only
    rw [h]
  simp only [hM]
  all_goals try rfl

theorem report_asks_bound : ReportAsksBound decideTesting := by
  intro st ti hW hH hw
  rw [testing_rule, decision_waits hW hH]
  generalize st.s.tasks.getD ti default = t at hW hH hw ⊢
  unfold actOn
  simp only [hw, ne_eq, not_false_eq_true, ↓reduceIte]
  obtain ⟨e, he, hk, hwt⟩ := mem_boundAsked
    (if OwesRead st.s t (reportRow st.s t) (reportRow st.s t).testedHead ∧
        (testingCauseReport = testingCauseReport ∨ testingCauseReport = CauseHeadMove) then
      asked st EffectReadTestedHead (testingWaitOf t (reportRow st.s t) (reportRun st.s t) (reportRow st.s t).testedHead)
    else st) (testingWaitOf t (reportRow st.s t) (reportRun st.s t) (reportRow st.s t).testedHead)
  refine ⟨e, ?_, hk, ?_, ?_, ?_, ?_, ?_⟩
  · simp only [true_or, and_true] at he ⊢
    exact mem_testingWaits he
  all_goals rw [hwt]; rfl

theorem bound_told_once : BoundToldOnce decideTesting := by
  intro st ti hW hH hw
  have hc1 : ¬ (CauseWaitBound = testingCauseReport) := by decide
  have first : ∀ (q : Stepping), q.s.tasks = st.s.tasks → Waits q.s (st.s.tasks.getD ti default) →
      reportRow q.s (st.s.tasks.getD ti default) = reportRow st.s (st.s.tasks.getD ti default) →
      reportRun q.s (st.s.tasks.getD ti default) = reportRun st.s (st.s.tasks.getD ti default) →
      ruleMove q.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
          (reportRow st.s (st.s.tasks.getD ti default)).testedHead =
        ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
          (reportRow st.s (st.s.tasks.getD ti default)).testedHead →
      decision q ti CauseWaitBound =
        (false, testingWaits q (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
          (reportRun st.s (st.s.tasks.getD ti default)) CauseWaitBound
          (ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
            (reportRow st.s (st.s.tasks.getD ti default)).testedHead)) := by
    intro q hq hWq hRq hEq hMq
    unfold decision actOn
    dsimp only
    rw [hq]
    have hc3 : ¬ (CauseWaitBound = CauseHeadMove) := by decide
    simp only [hWq.1, hWq.2, hRq, hEq, hMq, hH, hw, hc1, hc3, false_or, or_false, and_false, not_true_eq_false,
      ne_eq, eq_self_iff_true, not_false_eq_true, ↓reduceIte]
  rw [testing_rule, testing_rule, first st rfl hW rfl rfl rfl]
  dsimp only
  obtain ⟨told, le, extra, hs⟩ := testingWaits_shape st (st.s.tasks.getD ti default)
    (reportRow st.s (st.s.tasks.getD ti default)) (reportRun st.s (st.s.tasks.getD ti default)) CauseWaitBound
    (ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
      (reportRow st.s (st.s.tasks.getD ti default)).testedHead)
  rw [first _ (by rw [hs]) (by rw [hs]; exact hW) (by rw [hs]; rfl) (by rw [hs]; rfl) (by rw [hs]; rfl),
    testingWaits_bound_twice]

theorem serial_report_keeps_no_verdict : SerialReportKeepsNoVerdict testerRecord := by
  intro t r row kept hr hk
  have h : (statesDecide r && Testing == Testing) = true := by simp [statesDecide, hr, hk]
  simp only [testerRecord, h, ↓reduceIte]
  exact ⟨trivial, fun a ha => by obtain ⟨b, -, rfl⟩ := List.mem_map.mp ha; rfl⟩

theorem report_holds_bound : ReportHoldsBound decideTesting := by
  intro st ti hW hH hw
  rw [testing_rule, decision_waits hW hH]
  generalize st.s.tasks.getD ti default = t at hW hH hw ⊢
  unfold actOn
  simp only [hw, ne_eq, not_false_eq_true, ↓reduceIte, testingWaits_waitBounds, eq_self_iff_true]
  unfold boundAsked asked
  split <;> rfl

theorem no_head_marks_bound : NoHeadMarksBound decideTesting := by
  intro st ti hS hH
  rw [testing_rule, decision_no_head hS hH, if_pos (rfl : testingCauseReport = testingCauseReport)]
  exact tellTestingBoundOnce_marks st (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
    (reportRun st.s (st.s.tasks.getD ti default))
    { waitsFor := WaitsForTestedHead, record := (reportRow st.s (st.s.tasks.getD ti default)).record }

theorem task_wait_decides_nothing : TaskWaitDecidesNothing decideTesting := by
  intro st ti cause hS hH hw
  rw [testing_rule, decision_task_wait hS hH hw]
  by_cases hc : cause = testingCauseReport
  · rw [if_pos hc, if_pos hc]
    exact ⟨rfl, rfl, rfl⟩
  · rw [if_neg hc, if_neg hc, List.append_nil]
    exact ⟨rfl, rfl, rfl⟩

/-- The wait-bound of a standing report whose task waits tells, once, what the task waits for. -/
theorem testingEventStep_taskWait (st : Stepping) (ti : Nat) (w : TestingWait)
    (hS : Stands st.s (st.s.tasks.getD ti default)) (hw : (st.s.tasks.getD ti default).wait ≠ "")
    (h1 : w.task = (st.s.tasks.getD ti default).id)
    (h2 : w.completed = (reportRow st.s (st.s.tasks.getD ti default)).completed)
    (h3 : w.record = (reportRow st.s (st.s.tasks.getD ti default)).record)
    (h4 : w.serial = (reportRow st.s (st.s.tasks.getD ti default)).serial) :
    testingEventStep st ti { cause := CauseWaitBound, wait := w } =
      (false, tellTestingBoundOnce st (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
        (reportRun st.s (st.s.tasks.getD ti default))
        (taskWaitMove (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default)))) := by
  have hc : (CauseWaitBound == CauseHeadUnread || CauseWaitBound == CauseWaitBound) = true := by decide
  have hwb : (CauseWaitBound == CauseWaitBound) = true := by decide
  have hs : (w.task != (st.s.tasks.getD ti default).id ||
      w.completed != (reportRow st.s (st.s.tasks.getD ti default)).completed ||
      w.record != (reportRow st.s (st.s.tasks.getD ti default)).record ||
      w.serial != (reportRow st.s (st.s.tasks.getD ti default)).serial) = false := by
    simp [h1, h2, h3, h4]
  have hb : ((st.s.tasks.getD ti default).wait != "") = true := by simpa using hw
  unfold testingEventStep
  simp only [Id.run, standingTester_pos hS, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hc, hwb, Bool.or_true,
    hs, hb, eq_self_iff_true]
  all_goals try rfl

/-- A standing report's wait-bound, while its task waits and the report is marked, changes nothing. -/
theorem testingEventStep_marked (q : Stepping) (ti : Nat) (w : TestingWait)
    (hS : Stands q.s (q.s.tasks.getD ti default)) (hw : (q.s.tasks.getD ti default).wait ≠ "")
    (h1 : w.task = (q.s.tasks.getD ti default).id)
    (h2 : w.completed = (reportRow q.s (q.s.tasks.getD ti default)).completed)
    (h3 : w.record = (reportRow q.s (q.s.tasks.getD ti default)).record)
    (h4 : w.serial = (reportRow q.s (q.s.tasks.getD ti default)).serial)
    (hin : ({ kind := ToldTestingBound,
              key := testingReportKey q.s (q.s.tasks.getD ti default) (reportRow q.s (q.s.tasks.getD ti default)) } :
      Told) ∈ q.s.told) :
    testingEventStep q ti { cause := CauseWaitBound, wait := w } = (false, q) := by
  rw [testingEventStep_taskWait q ti w hS hw h1 h2 h3 h4]
  unfold tellTestingBoundOnce
  simp only [List.contains_iff_mem.mpr hin, ↓reduceIte, eq_self_iff_true]

theorem task_wait_bound_marks : TaskWaitBoundMarks testingEventStep := by
  intro st ti w hS hw h1 h2 h3 h4
  rw [testingEventStep_taskWait st ti w hS hw h1 h2 h3 h4]
  obtain ⟨told, le, extra, h⟩ := tellTestingBoundOnce_shape st (st.s.tasks.getD ti default)
    (reportRow st.s (st.s.tasks.getD ti default)) (reportRun st.s (st.s.tasks.getD ti default))
    (taskWaitMove (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default)))
  have hin := tellTestingBoundOnce_marks st (st.s.tasks.getD ti default)
    (reportRow st.s (st.s.tasks.getD ti default)) (reportRun st.s (st.s.tasks.getD ti default))
    (taskWaitMove (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default)))
  refine ⟨rfl, tellTestingBoundOnce_tasks st (st.s.tasks.getD ti default)
    (reportRow st.s (st.s.tasks.getD ti default)) (reportRun st.s (st.s.tasks.getD ti default))
    (taskWaitMove (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))), hin, ?_⟩
  exact testingEventStep_marked _ ti w (by rw [h]; exact hS) (by rw [h]; exact hw) (by rw [h]; exact h1)
    (by rw [h]; exact h2) (by rw [h]; exact h3) (by rw [h]; exact h4) (by rw [h]; rw [h] at hin; exact hin)

theorem wait_bound_drops_its_wait : WaitBoundDropsItsWait testingEvent := by
  intro s «at» w
  have hc : (CauseWaitBound == CauseWaitBound) = true := by decide
  have key : ∀ l : List TestingWait, w ∉ l.filter (· != w) := by
    intro l hl
    simp [List.mem_filter] at hl
  unfold testingEvent
  simp only [hc, ↓reduceIte]
  exact key _

/-- info: 'Workflow.TestingRules.fence_unmet_moves_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fence_unmet_moves_nothing
/-- info: 'Workflow.TestingRules.early_fail_moves_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms early_fail_moves_nothing
/-- info: 'Workflow.TestingRules.tested_head_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tested_head_only
/-- info: 'Workflow.TestingRules.report_asks_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_asks_bound
/-- info: 'Workflow.TestingRules.bound_told_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms bound_told_once
/--
info: 'Workflow.TestingRules.serial_report_keeps_no_verdict' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms serial_report_keeps_no_verdict
/-- info: 'Workflow.TestingRules.report_holds_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_holds_bound
/-- info: 'Workflow.TestingRules.no_head_marks_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_head_marks_bound
/-- info: 'Workflow.TestingRules.wait_bound_drops_its_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wait_bound_drops_its_wait
/-- info: 'Workflow.TestingRules.task_wait_decides_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_wait_decides_nothing
/-- info: 'Workflow.TestingRules.task_wait_bound_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_wait_bound_marks

end Workflow.TestingRules
