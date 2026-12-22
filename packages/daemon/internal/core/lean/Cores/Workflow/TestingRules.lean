import Cores.Workflow.TestingJudgement

/-!
# The testing decision, read from doc.go

doc.go's section "The testing decision" states which tester's reports wait on Dispatch's check states, how the
decision of one reads the states held at its tested head, and what each outcome does. This module states those clauses
in their own words (`Waits`, `ruleMove`, `actOn`, `decision`) over the judgement of the checks that
`TestingJudgement.lean` states, and proves the copy's `decideTesting` follows them (`testing_rule`), as
`AttestRules.attestationOf_code` does for rule 14c; `testingMoveOf_rule` reads the copy's move as the rule's.
`TestingLaws.lean` proves from them what a decision moves, asks, tells and holds.
-/

namespace Workflow.TestingRules

/-! ## Which reports wait, and what the decision reads -/

/-- The step `T` stands at. -/
def stepOf (t : Task) : LineStep := (stepAt t t.«at»).1

/-- doc.go: "that step's row": the row of `T`'s step, `rowOf`. -/
def reportRow (s : State) (t : Task) : Row := (rowOf s.rows t.id t.«at» (stepOf t).role).1

/-- doc.go: "the Entry of the tester's run": the run of `T`'s step of the highest entry, `entryRun`. -/
def reportRun (s : State) (t : Task) : Run := (entryRun s.runs t.id t.«at» (stepOf t).role).1

/-- doc.go: "A tester's report of T stands on the check states where T runs at a step of testing and does not wait for
its attestation, and that step's row is completed, SerialKnown and with no Verdict". A wait for a verifying stands for
that wait while the return of a task's inputs holds T at one (`returnLacking`, which leaves only back to it), so it is
no standing report either (Go's `StandingTester`). -/
def Stands (s : State) (t : Task) : Prop :=
  (stepAt t t.«at»).2 = true ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ t.wait ≠ WaitVerifying ∧
    (stepOf t).phase = Testing ∧
    (rowOf s.rows t.id t.«at» (stepOf t).role).2 = true ∧ (reportRow s t).completed ≠ 0 ∧
    (reportRow s t).serialKnown = true ∧ (reportRow s t).verdict = ""

instance (s : State) (t : Task) : Decidable (Stands s t) := by unfold Stands; infer_instance

/-- doc.go: a standing report "waits on them where T, besides, waits on nothing (Wait "")". -/
def Waits (s : State) (t : Task) : Prop := Stands s t ∧ t.wait = ""

instance (s : State) (t : Task) : Decidable (Waits s t) := by unfold Waits; infer_instance

/-- doc.go: "former is the head of T's own pull request where it is open at another head than head". -/
def former (t : Task) (head : String) : String :=
  if t.pullState = PullRequestOpen ∧ t.pullHead ≠ "" ∧ t.pullHead ≠ head then t.pullHead else ""

/-- doc.go: "observed says PullReadAt is after the row's Completed". -/
def Observed (t : Task) (row : Row) (head : String) : Prop := former t head ≠ "" ∧ row.completed < t.pullReadAt

instance (t : Task) (row : Row) (head : String) : Decidable (Observed t row head) := by
  unfold Observed; infer_instance

/-- doc.go: "A read is owed where former is set, observed is false and LeavesCI is false". -/
def OwesRead (s : State) (t : Task) (row : Row) (head : String) : Prop :=
  former t head ≠ "" ∧ ¬ Observed t row head ∧ s.leavesCI = false

instance (s : State) (t : Task) (row : Row) (head : String) : Decidable (OwesRead s t row head) := by
  unfold OwesRead; infer_instance

/-- doc.go: "every input the fail names (row's FailedTasks), or every input it attests where it names none". -/
def failNames (s : State) (t : Task) (row : Row) : List String :=
  if row.failedTasks = [] then attestedInputs s t t.«at» else row.failedTasks

/-- The tasks `ids` are some, and the work of each is on main (`onMain`). -/
def InputsOnMain (s : State) (ids : List String) : Prop :=
  ids ≠ [] ∧ ∀ id ∈ ids, onMain (taskOf s.tasks id).1 = true

instance (s : State) (ids : List String) : Decidable (InputsOnMain s ids) := by unfold InputsOnMain; infer_instance

/-- doc.go: "No return takes work on main back. Where T's work is on main (onMain), or where T's step attests inputs
and every input the fail names ... is on main". -/
def FailsOnMain (s : State) (t : Task) (row : Row) : Prop :=
  onMain t = true ∨ s.attests = true ∧ isStepPlace t t.«at» = true ∧ InputsOnMain s (failNames s t row)

instance (s : State) (t : Task) (row : Row) : Decidable (FailsOnMain s t row) := by
  unfold FailsOnMain; infer_instance

/-- doc.go: the notice of a fail on main names "those inputs": none where T's own work is on main. -/
def mainNames (s : State) (t : Task) (row : Row) : List String :=
  if onMain t = true then [] else failNames s t row

/-! ## The move the states at head decide -/

/-- doc.go: "T waits for the fence". -/
def fenceMove (row : Row) (head : String) : TestingMove :=
  { head, waitsFor := WaitsForFence, serial := row.serial, record := row.record }

/-- doc.go, the set held at head known: "A check that waits makes T wait for the checks, naming each of those checks
and whether its state is missing or its CI job has not ended, or for the head where a read is owed and the same
judgement with former as MovedTo leaves no check waiting. Else a check that fails returns the work. Else every judged
check passes." MovedTo is former where observed, and a waiting check whose state the set holds is one whose CI job has
not ended. -/
def judgedMove (s : State) (t : Task) (row : Row) (head : String) (ts : TestedStates) : TestingMove :=
  let movedTo := if Observed t row head then former t head else ""
  let notEnded := (waitsOn ts s.leavesCI movedTo).filter fun c => (stateAt ts.states c).isSome
  if waitsOn ts s.leavesCI movedTo ≠ [] then
    if OwesRead s t row head ∧ waitsOn ts s.leavesCI (former t head) = [] then
      { head, waitsFor := WaitsForHead, waiting := waitsOn ts s.leavesCI movedTo, notEnded, recorded := former t head }
    else { head, waitsFor := WaitsForChecks, waiting := waitsOn ts s.leavesCI movedTo, notEnded }
  else if failsOn ts s.leavesCI movedTo ≠ [] then { head, failing := failsOn ts s.leavesCI movedTo }
  else {}

/-- doc.go's clauses after "head is """: "Tested holds no entry of T at head, or its FenceReached is false: T waits
for the fence. SetKnown is false: T waits for the set." Else the checks are judged (`judgedMove`). -/
def ruleMove (s : State) (t : Task) (row : Row) (head : String) : TestingMove :=
  match entryAt s.tested t.id head with
  | none => fenceMove row head
  | some ts =>
    if ts.fenceReached = false then fenceMove row head
    else if ts.setKnown = false then { head, waitsFor := WaitsForSet }
    else judgedMove s t row head ts

/-! ## What the decision does -/

/-- An effect of `kind` naming the wait `w`. -/
def asked (st : Stepping) (kind : EffectKind) (w : TestingWait) : Stepping :=
  (emit st { (default : Effect) with kind, wait := w }).2

/-- doc.go: "At the report it emits wait_bound with the report's wait, adds that wait to WaitBounds". -/
def boundAsked (st : Stepping) (w : TestingWait) : Stepping :=
  let st := asked st EffectWaitBound w
  { st with s.waitBounds := st.s.waitBounds ++ [w] }

/-- doc.go: while T waits for something of its own, its join, "at the first wait-bound of the report, notice
(phase-finished) tells Owner, WaitsFor task-wait, what T waits for, in the bound's words". -/
def taskWaitMove (t : Task) (row : Row) : TestingMove :=
  { head := row.testedHead, waitsFor := WaitsForTaskWait, recorded := t.wait, bound := true }

/-- doc.go: "carrying the row's report with no verdict". -/
def carriedOf (row : Row) : Handoff :=
  { word := (handoffOf Testing).1, version := row.version, role := row.role, session := row.session, head := row.commit,
    verdict := "", summary := row.summary, body := row.report }

/-- What doc.go says the decision does with `move`, for a report of `T` (its `row`, the tester's run `entry`) that
waits and names a head: first the read it owes "at the report and at a head-move"; then "A wait moves nothing. At the
report it emits wait_bound with the report's wait, adds that wait to WaitBounds", its notices told as `testingWaits`
tells them; a fail whose work is on main moves nothing and tells once (`tellTestingOnMain`); a pass and a return
"first decide the evidence the report kept pending", then MovedAt is t and T moves on, or goes back to the ReturnTo
the walk still takes, the decision's words its reason, its notice naming head and each failing check. -/
def actOn (st : Stepping) (ti : Nat) (cause : String) (t : Task) (row : Row) (entry : Run) (move : TestingMove) :
    Bool × Stepping :=
  let head := row.testedHead
  let read := if OwesRead st.s t row head ∧ (cause = testingCauseReport ∨ cause = CauseHeadMove) then
      asked st EffectReadTestedHead (testingWaitOf t row entry head) else st
  if move.waitsFor ≠ "" then
    (false, testingWaits (if cause = testingCauseReport then boundAsked read (testingWaitOf t row entry head)
      else read) t row entry cause move)
  else if move.failing ≠ [] ∧ FailsOnMain st.s t row then
    (false, tellTestingOnMain read t row entry move (mainNames st.s t row))
  else
    let settled := settleTesterEvidence read ti row entry (decide (move.failing ≠ []))
    let (ended, worked) := endingOf settled.s (settled.s.tasks.getD ti default) Testing row entry
    let moved := { settled with s.movedAt := settled.«at» }
    if move.failing = [] then (true, moveOn moved ti (carriedOf row) ended worked)
    else (true, returnWork moved ti (namedReturn moved.s.issue (moved.s.tasks.getD ti default) row) (carriedOf row)
      move.sentence { ended with why := move.sentence, head := move.head, failing := move.failing } worked)

/-- doc.go's "The testing decision" for the report of the task at `ti`, for `cause`: a report that does not stand is
not decided; at "head is """ only the report tells, and Told marks that tell as the bound's; while T waits for
something of its own, its join, "nothing is decided", and at the report the bound of the report's wait is asked and
held pending; otherwise the move the states at head decide is acted on. A wait for the agent reaches no report of its
own: rule 9a refuses a report of a task that runs no step where it stands, which a wait for the agent leaves it. -/
def decision (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  let t := st.s.tasks.getD ti default
  let row := reportRow st.s t
  if ¬ Stands st.s t then (false, st)
  else if row.testedHead = "" then
    (false, if cause = testingCauseReport then
      tellTestingBoundOnce st t row (reportRun st.s t) { waitsFor := WaitsForTestedHead, record := row.record }
      else st)
  else if t.wait ≠ "" then
    (false, if cause = testingCauseReport then boundAsked st (testingWaitOf t row (reportRun st.s t) row.testedHead)
      else st)
  else actOn st ti cause t row (reportRun st.s t) (ruleMove st.s t row row.testedHead)

end TestingRules

open TestingRules

/-- doc.go's "The testing decision" over a decision function: it decides as `TestingRules.decision` does. -/
def TestingRule (decideFn : Stepping → Nat → String → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (cause : String), decideFn st ti cause = decision st ti cause

namespace TestingRules

/-! ## The copy meets the rule -/

theorem standingTester_pos {s : State} {t : Task} (h : Stands s t) :
    standingTester s t = (reportRow s t, reportRun s t, true) := by
  unfold standingTester
  unfold Stands reportRow reportRun stepOf at *
  generalize hs : stepAt t t.«at» = p at h ⊢
  rcases p with ⟨step, ok⟩
  dsimp only at h ⊢
  obtain ⟨a1, a2, a3, av, a4, a5, a6, a7, a8⟩ := h
  have a3' : (t.wait == WaitAttestation) = false := by simpa using a3
  have av' : (t.wait == WaitVerifying) = false := by simpa using av
  rcases hr : rowOf s.rows t.id t.«at» step.role with ⟨row, held⟩
  rw [hr] at a5 a6 a7 a8
  simp only at a5 a6 a7 a8
  simp [Id.run, a1, a2, a3', av', a4, a5, a6, a7, a8]
  all_goals try rfl

theorem standingTester_neg {s : State} {t : Task} (h : ¬ Stands s t) :
    standingTester s t = (default, default, false) := by
  unfold standingTester
  simp only [Stands, reportRow, stepOf] at h
  generalize hs : stepAt t t.«at» = p at h ⊢
  rcases p with ⟨step, ok⟩
  dsimp only at h ⊢
  rcases hr : rowOf s.rows t.id t.«at» step.role with ⟨row, held⟩
  rw [hr] at h
  simp only at h
  simp only [Id.run, hr]
  by_cases h1 : (!ok || t.state != TaskRunning || t.wait == WaitAttestation || t.wait == WaitVerifying ||
      step.phase != Testing) = true
  · simp only [h1, ↓reduceIte]; rfl
  · simp only [h1, Bool.false_eq_true, ↓reduceIte]
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
    by_cases h2 : (!held || row.completed == 0 || !row.serialKnown || row.verdict != "") = true
    · simp only [h2, ↓reduceIte]; rfl
    · exfalso
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, beq_iff_eq, not_or,
        Decidable.not_not] at h2
      exact h ⟨by simpa using h1.1.1.1.1, h1.1.1.1.2, by simpa using h1.1.1.2, by simpa using h1.1.2, h1.2,
        by simpa using h2.1.1.1, h2.1.1.2, by simpa using h2.1.2, h2.2⟩

/-! The four cases of `decision`. -/

theorem decision_not_stands {st : Stepping} {ti : Nat} {cause : String}
    (h : ¬ Stands st.s (st.s.tasks.getD ti default)) : decision st ti cause = (false, st) := by
  unfold decision
  dsimp only
  rw [if_pos h]

theorem decision_no_head {st : Stepping} {ti : Nat} {cause : String}
    (hS : Stands st.s (st.s.tasks.getD ti default))
    (hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead = "") :
    decision st ti cause = (false, if cause = testingCauseReport then
      tellTestingBoundOnce st (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
        (reportRun st.s (st.s.tasks.getD ti default))
        { waitsFor := WaitsForTestedHead, record := (reportRow st.s (st.s.tasks.getD ti default)).record }
      else st) := by
  unfold decision
  dsimp only
  rw [if_neg (not_not_intro hS), if_pos hH]

theorem decision_task_wait {st : Stepping} {ti : Nat} {cause : String}
    (hS : Stands st.s (st.s.tasks.getD ti default))
    (hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead ≠ "")
    (hw : (st.s.tasks.getD ti default).wait ≠ "") :
    decision st ti cause = (false, if cause = testingCauseReport then
      boundAsked st (testingWaitOf (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
        (reportRun st.s (st.s.tasks.getD ti default)) (reportRow st.s (st.s.tasks.getD ti default)).testedHead)
      else st) := by
  unfold decision
  dsimp only
  rw [if_neg (not_not_intro hS), if_neg hH, if_pos hw]

theorem decision_waits {st : Stepping} {ti : Nat} {cause : String}
    (hW : Waits st.s (st.s.tasks.getD ti default))
    (hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead ≠ "") :
    decision st ti cause =
      actOn st ti cause (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
        (reportRun st.s (st.s.tasks.getD ti default))
        (ruleMove st.s (st.s.tasks.getD ti default) (reportRow st.s (st.s.tasks.getD ti default))
          (reportRow st.s (st.s.tasks.getD ti default)).testedHead) := by
  unfold decision
  dsimp only
  rw [if_neg (not_not_intro hW.1), if_neg hH, if_neg (not_not_intro hW.2)]

theorem formerHead_eq (t : Task) (row : Row) (head : String) :
    formerHead t row head = (former t head, decide (Observed t row head)) := by
  unfold formerHead Observed former
  by_cases h : t.pullState = PullRequestOpen ∧ t.pullHead ≠ "" ∧ t.pullHead ≠ head
  · have hb : ¬ ((t.pullState != PullRequestOpen || t.pullHead == "" || t.pullHead == head) = true) := by
      simp only [Bool.or_eq_true, bne_iff_ne, beq_iff_eq, not_or, Decidable.not_not]
      exact ⟨⟨h.1, h.2.1⟩, h.2.2⟩
    simp [hb, h]
  · have hb : (t.pullState != PullRequestOpen || t.pullHead == "" || t.pullHead == head) = true := by
      simp only [Bool.or_eq_true, bne_iff_ne, beq_iff_eq]
      by_cases a : t.pullState = PullRequestOpen
      · by_cases b : t.pullHead = ""
        · exact Or.inl (Or.inr b)
        · by_cases c : t.pullHead = head
          · exact Or.inr c
          · exact absurd ⟨a, b, c⟩ h
      · exact Or.inl (Or.inl a)
    simp [hb, h]

theorem onMainFailure_iff (s : State) (ids : List String) : onMainFailure s ids = true ↔ InputsOnMain s ids := by
  unfold onMainFailure InputsOnMain
  simp [List.all_eq_true]

theorem onMainFailure_eq (s : State) (ids : List String) : onMainFailure s ids = decide (InputsOnMain s ids) := by
  by_cases h : InputsOnMain s ids
  · rw [decide_eq_true h]
    exact (onMainFailure_iff s ids).mpr h
  · rw [decide_eq_false h]
    cases h2 : onMainFailure s ids
    · rfl
    · exact absurd ((onMainFailure_iff s ids).mp h2) h

theorem failedOnMain_snd (st : Stepping) (t : Task) (row : Row) :
    (failedOnMain st t row).2 = decide (FailsOnMain st.s t row) := by
  unfold failedOnMain FailsOnMain failNames
  by_cases h0 : onMain t = true
  · simp [h0]
  · by_cases h1 : (!st.s.attests || !isStepPlace t t.«at») = true
    · have : ¬ (st.s.attests = true ∧ isStepPlace t t.«at» = true) := by
        simp only [Bool.or_eq_true, Bool.not_eq_true'] at h1
        rcases h1 with h1 | h1 <;> simp [h1]
      simp only [h0, h1, Bool.false_eq_true, ↓reduceIte, false_or]
      rw [decide_eq_false]
      intro h
      exact this ⟨h.1, h.2.1⟩
    · simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at h1
      simp only [h0, Bool.false_eq_true, ↓reduceIte, h1, Bool.not_true, Bool.or_self, false_or, true_and]
      by_cases hf : row.failedTasks = []
      · simp [hf, onMainFailure_eq]
      · simp [hf, onMainFailure_eq]

theorem failedOnMain_fst (st : Stepping) (t : Task) (row : Row) (h : FailsOnMain st.s t row) :
    (failedOnMain st t row).1 = mainNames st.s t row := by
  unfold failedOnMain mainNames failNames
  by_cases h0 : onMain t = true
  · simp [h0]
  · have h1 : st.s.attests = true ∧ isStepPlace t t.«at» = true := by
      rcases h with h | h
      · exact absurd h h0
      · exact ⟨h.1, h.2.1⟩
    by_cases hf : row.failedTasks = []
    · simp [h0, h1, hf]
    · simp [h0, h1, hf]

theorem failedOnMain_of {st : Stepping} {t : Task} {row : Row} (h : FailsOnMain st.s t row) :
    failedOnMain st t row = (mainNames st.s t row, true) := by
  rw [← failedOnMain_fst st t row h, ← decide_eq_true h, ← failedOnMain_snd]

theorem failedOnMain_of_not {st : Stepping} {t : Task} {row : Row} (h : ¬ FailsOnMain st.s t row) :
    failedOnMain st t row = ((failedOnMain st t row).1, false) := by
  rw [← decide_eq_false h, ← failedOnMain_snd]

theorem owes_eq (s : State) (t : Task) (row : Row) (head : String) :
    (former t head != "" && !decide (Observed t row head) && !s.leavesCI) = decide (OwesRead s t row head) := by
  unfold OwesRead
  by_cases h1 : former t head = "" <;> by_cases h2 : Observed t row head <;>
    rcases Bool.eq_false_or_eq_true s.leavesCI with h3 | h3 <;> simp [h1, h2, h3]

theorem readOwed_eq (s : State) (t : Task) (row : Row) (head cause : String) :
    (former t head != "" && !decide (Observed t row head) && !s.leavesCI &&
      (cause == testingCauseReport || cause == CauseHeadMove)) =
      decide (OwesRead s t row head ∧ (cause = testingCauseReport ∨ cause = CauseHeadMove)) := by
  rw [owes_eq]
  by_cases h : OwesRead s t row head <;> by_cases h3 : cause = testingCauseReport <;>
    by_cases h4 : cause = CauseHeadMove <;> simp [h, h3, h4]

/-- The copy's move is the rule's: `testingMoveOf` decides as `ruleMove` does. -/
theorem testingMoveOf_rule (s : State) (t : Task) (row : Row) (head : String) :
    testingMoveOf s t row head = ruleMove s t row head := by
  unfold testingMoveOf ruleMove
  simp only [Id.run, formerHead_eq, testedStatesOf_eq, owes_eq]
  cases entryAt s.tested t.id head with
  | none => rfl
  | some ts =>
    by_cases hf : ts.fenceReached = false
    · simp [hf, fenceMove]; rfl
    · by_cases hs : ts.setKnown = false
      · simp [hf, hs]; rfl
      · simp only [hf, hs, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte, judgeStates_eq,
          decide_eq_true_eq]
        unfold judgedMove
        dsimp only
        simp only [checkStateOf_held]
        generalize waitsOn ts s.leavesCI (if Observed t row head then former t head else "") = w
        generalize failsOn ts s.leavesCI (if Observed t row head then former t head else "") = f
        generalize waitsOn ts s.leavesCI (former t head) = w0
        cases w <;> cases f <;> cases w0 <;> by_cases ho : OwesRead s t row head <;> simp [ho] <;> rfl

theorem failedOnMain_emit (st : Stepping) (e : Effect) (t : Task) (row : Row) :
    failedOnMain (emit st e).2 t row = failedOnMain st t row := rfl

theorem testing_rule : TestingRule decideTesting := by
  intro st ti cause
  by_cases hS : Stands st.s (st.s.tasks.getD ti default)
  rotate_left
  · rw [decision_not_stands hS]
    unfold decideTesting
    simp only [Id.run, standingTester_neg hS, Bool.not_false, ↓reduceIte]
    all_goals try rfl
  by_cases hH : (reportRow st.s (st.s.tasks.getD ti default)).testedHead = ""
  · rw [decision_no_head hS hH]
    unfold decideTesting
    by_cases hc : cause = testingCauseReport
    · simp only [Id.run, standingTester_pos hS, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hH, hc,
        beq_self_eq_true]
      all_goals try rfl
    · simp only [Id.run, standingTester_pos hS, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hH, hc,
        beq_self_eq_true, beq_iff_eq]
      all_goals try rfl
  by_cases hw : (st.s.tasks.getD ti default).wait = ""
  rotate_left
  · rw [decision_task_wait hS hH hw]
    unfold decideTesting
    have hb : ((st.s.tasks.getD ti default).wait != "") = true := by simpa using hw
    by_cases hc : cause = testingCauseReport
    · simp only [Id.run, standingTester_pos hS, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hH, hb, hc,
        beq_self_eq_true, beq_iff_eq]
      all_goals try rfl
    · simp only [Id.run, standingTester_pos hS, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hH, hb, hc,
        beq_iff_eq]
      all_goals try rfl
  rw [decision_waits ⟨hS, hw⟩ hH]
  unfold decideTesting
  have hb : ((st.s.tasks.getD ti default).wait != "") = false := by rw [hw]; decide
  simp only [Id.run, standingTester_pos hS, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hH, hb, beq_iff_eq,
    formerHead_eq, testingMoveOf_rule, readOwed_eq, decide_eq_true_eq]
  generalize st.s.tasks.getD ti default = t at hS hH hw ⊢
  generalize reportRow st.s t = row at hH ⊢
  generalize reportRun st.s t = entry
  generalize ruleMove st.s t row row.testedHead = move
  unfold actOn boundAsked asked
  simp only [failedOnMain_emit]
  by_cases hR : OwesRead st.s t row row.testedHead ∧ (cause = testingCauseReport ∨ cause = CauseHeadMove)
  all_goals first | simp only [hR, and_self, ↓reduceIte] | simp only [hR, ↓reduceIte]
  all_goals
    by_cases hw : move.waitsFor = ""
    · have hb : (move.waitsFor != "") = false := by simp [hw]
      simp only [hb, hw, ne_eq, not_true_eq_false, Bool.false_eq_true, ↓reduceIte]
      by_cases hm : FailsOnMain st.s t row
      · cases hfl : move.failing <;> simp [failedOnMain_snd, failedOnMain_fst _ _ _ hm, hm] <;> rfl
      · cases hfl : move.failing <;> simp [failedOnMain_snd, hm] <;> rfl
    · have hb : (move.waitsFor != "") = true := by simpa using hw
      simp only [hb, hw, ne_eq, not_false_eq_true, ↓reduceIte]
      by_cases hc : cause = testingCauseReport
      · simp only [hc, ↓reduceIte]; rfl
      · simp only [hc, ↓reduceIte]; rfl

/-- info: 'Workflow.TestingRules.testing_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms testing_rule
/-- info: 'Workflow.TestingRules.testingMoveOf_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms testingMoveOf_rule

end Workflow.TestingRules
