import Cores.Workflow.Step

/-!
# The testing decision, read from doc.go

doc.go's section "The testing decision" states which tester's reports wait on Dispatch's check states, how the
decision of one reads the states held at its tested head, and what each outcome does. This module states those clauses
in their own words (`Waits`, `judge`, `ruleMove`, `actOn`, `decision`) and proves the copy's `decideTesting` follows
them (`testing_rule`), as `AttestRules.attestationOf_code` does for rule 14c; `testingMoveOf_rule` reads the copy's
move as the rule's. Each rule after it is a property of the function it constrains (`JudgeWaitsMissing` and the rest,
proved of the copy by `judge_waits_missing` and the rest), so that a plant of one changed condition, one
`Faults/Testing*.lean` each, is refuted by a concrete run of `Witnesses/Testing.lean`.
-/

namespace Workflow.TestingRules

/-! ## The rule's words -/

/-- doc.go: the state held of `check`, the first that names it. -/
def stateAt (states : List CheckState) (check : String) : Option CheckState :=
  states.find? (·.check == check)

/-- doc.go: "Tested holds ... an entry of T at head". -/
def entryAt (tested : List TestedStates) (task head : String) : Option TestedStates :=
  tested.find? fun ts => ts.task == task && ts.head == head

/-- doc.go: "a check whose state names a CICase, whose job has not Ended and whose Reason is no_result or
read_failed". -/
def Pending (c : CheckState) : Bool :=
  c.ciCase != "" && !c.ended && (c.reason == reasonNoResult || c.reason == reasonReadFailed)

/-- doc.go's judgement of one check of the set: `none` where it waits, `some none` where it passes or is not judged,
`some (some f)` where it fails as `f`. "a check with no state held waits; with LeavesCI, a check whose state names a
CICase is not judged; yes passes; a [Pending] check waits, but fails, naming former as its MovedTo, where observed;
every other state fails." `movedTo` is former where observed, else "". -/
def judge (states : List CheckState) (leavesCI : Bool) (movedTo : String) (check : String) :
    Option (Option FailingCheck) :=
  match stateAt states check with
  | none => none
  | some c =>
    if leavesCI && c.ciCase != "" then some none
    else if c.state == stateYes then some none
    else if Pending c then
      if movedTo == "" then none else some (some ⟨check, c.state, c.reason, movedTo⟩)
    else some (some ⟨check, c.state, c.reason, ""⟩)

/-- The checks of `checks`, in order, that wait. -/
def waitsIn (states : List CheckState) (leavesCI : Bool) (movedTo : String) (checks : List String) : List String :=
  checks.filter fun c => (judge states leavesCI movedTo c).isNone

/-- The checks of `checks`, in order, that fail. -/
def failsIn (states : List CheckState) (leavesCI : Bool) (movedTo : String) (checks : List String) :
    List FailingCheck :=
  checks.filterMap fun c => (judge states leavesCI movedTo c).join

/-- doc.go: "each of Checks in its order": the checks of the set held at the head that wait. -/
def waitsOn (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List String :=
  waitsIn ts.states leavesCI movedTo ts.checks

/-- The checks of the set held at the head that fail. -/
def failsOn (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List FailingCheck :=
  failsIn ts.states leavesCI movedTo ts.checks

/-! ## The copy's loops -/

theorem find_loop {α : Type} (c : α → Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option (α × Bool)), ()) fun w _ =>
      if c w = true then pure (ForInStep.done (some (w, true), ())) else pure (ForInStep.yield (none, ()))) =
      ((l.find? c).map (fun w => (w, true)), ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, List.find?_cons]
      exact find_loop c l

/-- The copy's `checkStateOf` is `stateAt`. -/
theorem checkStateOf_eq (states : List CheckState) (check : String) :
    checkStateOf states check = match stateAt states check with
      | some c => (c, true)
      | none => (default, false) := by
  unfold checkStateOf stateAt
  have h := find_loop (fun s : CheckState => s.check == check) states
  simp only [Id.run, h]
  cases states.find? (fun s => s.check == check) <;> rfl

/-- The copy's test that the set holds a check's state is the rule's. -/
theorem checkStateOf_held (states : List CheckState) (check : String) :
    (checkStateOf states check).2 = (stateAt states check).isSome := by
  rw [checkStateOf_eq]
  cases stateAt states check <;> rfl

/-- The copy's `testedStatesOf` is `entryAt`. -/
theorem testedStatesOf_eq (tested : List TestedStates) (task head : String) :
    testedStatesOf tested task head = match entryAt tested task head with
      | some ts => (ts, true)
      | none => (default, false) := by
  unfold testedStatesOf entryAt
  have h := find_loop (fun ts : TestedStates => ts.task == task && ts.head == head) tested
  simp only [Id.run, h]
  cases tested.find? (fun ts => ts.task == task && ts.head == head) <;> rfl

/-- One check's step of the copy's judging loop. -/
def judgeStep (states : List CheckState) (leavesCI : Bool) (movedTo : String) (check : String)
    (acc : List String × List FailingCheck) : List String × List FailingCheck :=
  match judge states leavesCI movedTo check with
  | none => (acc.1 ++ [check], acc.2)
  | some none => acc
  | some (some f) => (acc.1, acc.2 ++ [f])

theorem forIn_yield {β : Type} {B : String → β → Id (ForInStep β)} (g : String → β → β)
    (hB : ∀ c acc, B c acc = ForInStep.yield (g c acc)) :
    ∀ (cs : List String) (acc : β), forIn cs acc B = cs.foldl (fun acc c => g c acc) acc
  | [], _ => rfl
  | c :: cs, acc => by
    rw [List.forIn_cons, hB]
    exact forIn_yield g hB cs (g c acc)

theorem judge_foldl (states : List CheckState) (leavesCI : Bool) (movedTo : String) :
    ∀ (cs : List String) (w : List String) (f : List FailingCheck),
      cs.foldl (fun acc c => judgeStep states leavesCI movedTo c acc) (w, f) =
        (w ++ waitsIn states leavesCI movedTo cs, f ++ failsIn states leavesCI movedTo cs)
  | [], w, f => by simp [waitsIn, failsIn]
  | c :: cs, w, f => by
    rw [List.foldl_cons]
    rcases hj : judge states leavesCI movedTo c with _ | _ | x
    · have h : judgeStep states leavesCI movedTo c (w, f) = (w ++ [c], f) := by simp [judgeStep, hj]
      rw [h, judge_foldl states leavesCI movedTo cs]
      simp [waitsIn, failsIn, hj]
    · have h : judgeStep states leavesCI movedTo c (w, f) = (w, f) := by simp [judgeStep, hj]
      rw [h, judge_foldl states leavesCI movedTo cs]
      simp [waitsIn, failsIn, hj]
    · have h : judgeStep states leavesCI movedTo c (w, f) = (w, f ++ [x]) := by simp [judgeStep, hj]
      rw [h, judge_foldl states leavesCI movedTo cs]
      simp [waitsIn, failsIn, hj]

/-- The copy's `judgeStates` is the rule's judgement: the checks that wait and the checks that fail. -/
theorem judgeStates_eq (ts : TestedStates) (leavesCI : Bool) (movedTo : String) :
    judgeStates ts leavesCI movedTo = (waitsOn ts leavesCI movedTo, failsOn ts leavesCI movedTo) := by
  unfold judgeStates
  simp only [Id.run_bind]
  rw [forIn_yield (judgeStep ts.states leavesCI movedTo)]
  · rw [judge_foldl]
    rfl
  · intro c acc
    rcases acc with ⟨w, f⟩
    simp only
    rw [checkStateOf_eq]
    unfold judgeStep judge
    rcases hs : stateAt ts.states c with _ | x
    · simp <;> rfl
    · simp only [Pending]
      by_cases h1 : (leavesCI && x.ciCase != "") = true
      · simp [h1] <;> rfl
      · by_cases h2 : (x.state == stateYes) = true
        · simp [h1, h2] <;> rfl
        · by_cases h3 : (x.ciCase != "" && !x.ended && (x.reason == reasonNoResult || x.reason == reasonReadFailed)) = true
          · by_cases h4 : (movedTo == "") = true
            · simp [h1, h2, h3, h4] <;> rfl
            · simp [h1, h2, h3, h4] <;> rfl
          · simp [h1, h2, h3] <;> rfl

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
no standing report either (Go's `standingTester`). -/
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

/-- doc.go: "a check with no state held waits". -/
def JudgeWaitsMissing (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) : Prop :=
  ∀ (ts : TestedStates) (leavesCI : Bool) (movedTo check : String), check ∈ ts.checks →
    stateAt ts.states check = none → check ∈ (judgeFn ts leavesCI movedTo).1

/-- doc.go: "yes passes", and every other state of a judged check waits or fails: a judged check is neither waited
on nor failed exactly where its state is yes. -/
def JudgePassIffYes (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) : Prop :=
  ∀ (ts : TestedStates) (leavesCI : Bool) (movedTo check : String) (c : CheckState), check ∈ ts.checks →
    stateAt ts.states check = some c → ¬ (leavesCI = true ∧ c.ciCase ≠ "") →
    ((check ∉ (judgeFn ts leavesCI movedTo).1 ∧ ∀ f ∈ (judgeFn ts leavesCI movedTo).2, f.check ≠ check) ↔
      c.state = stateYes)

/-- doc.go: "with LeavesCI, a check whose state names a CICase is not judged". -/
def JudgeLeavesCISkipsCI (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) : Prop :=
  ∀ (ts : TestedStates) (movedTo check : String) (c : CheckState), stateAt ts.states check = some c → c.ciCase ≠ "" →
    check ∉ (judgeFn ts true movedTo).1 ∧ ∀ f ∈ (judgeFn ts true movedTo).2, f.check ≠ check

/-- doc.go: a judged check that is not yes and whose CI job has not ended with no result "waits, but fails, naming
former as its MovedTo, where observed": it waits where MovedTo is "", and fails naming MovedTo otherwise. -/
def JudgeFormerHeadFailsNotEnded (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) :
    Prop :=
  ∀ (ts : TestedStates) (leavesCI : Bool) (movedTo check : String) (c : CheckState), check ∈ ts.checks →
    stateAt ts.states check = some c → ¬ (leavesCI = true ∧ c.ciCase ≠ "") → c.state ≠ stateYes →
    Pending c = true →
    (movedTo = "" → check ∈ (judgeFn ts leavesCI movedTo).1) ∧
    (movedTo ≠ "" → ⟨check, c.state, c.reason, movedTo⟩ ∈ (judgeFn ts leavesCI movedTo).2)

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

theorem waitingTester_pos {s : State} {t : Task} (h : Waits s t) :
    waitingTester s t = (reportRow s t, reportRun s t, true) := by
  unfold waitingTester
  rw [standingTester_pos h.1]
  simp [h.2]

theorem waitingTester_neg {s : State} {t : Task} (h : ¬ Waits s t) :
    waitingTester s t = (default, default, false) := by
  unfold waitingTester
  by_cases hS : Stands s t
  · have hw : t.wait ≠ "" := fun hw => h ⟨hS, hw⟩
    rw [standingTester_pos hS]
    simp [hw]
  · rw [standingTester_neg hS]
    simp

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

/-! ## The judgement -/

theorem mem_waitsOn {ts : TestedStates} {l : Bool} {m c : String} :
    c ∈ waitsOn ts l m ↔ c ∈ ts.checks ∧ (judge ts.states l m c).isNone = true := by
  unfold waitsOn waitsIn
  exact List.mem_filter

theorem mem_failsOn {ts : TestedStates} {l : Bool} {m : String} {f : FailingCheck} :
    f ∈ failsOn ts l m ↔ ∃ c ∈ ts.checks, (judge ts.states l m c).join = some f := by
  unfold failsOn failsIn
  exact List.mem_filterMap

theorem judge_check {states : List CheckState} {l : Bool} {m c : String} {f : FailingCheck}
    (h : (judge states l m c).join = some f) : f.check = c := by
  unfold judge at h
  cases hs : stateAt states c with
  | none => simp [hs] at h
  | some x =>
    simp only [hs] at h
    by_cases h1 : (l && x.ciCase != "") = true
    · simp [h1] at h
    · by_cases h2 : (x.state == stateYes) = true
      · simp [h1, h2] at h
      · by_cases h3 : Pending x = true
        · by_cases h4 : (m == "") = true
          · simp [h1, h2, h3, h4] at h
          · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte, Option.join_some, Option.some.injEq] at h
            rw [← h]
        · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte, Option.join_some, Option.some.injEq] at h
          rw [← h]

/-- A failing check of the judgement at `check` is judged there. -/
theorem failsOn_at {ts : TestedStates} {l : Bool} {m check : String} {f : FailingCheck} (hf : f ∈ failsOn ts l m)
    (heq : f.check = check) : (judge ts.states l m check).join = some f := by
  obtain ⟨c', -, hj⟩ := mem_failsOn.mp hf
  rwa [← (judge_check hj).symm.trans heq]

theorem judge_waits_missing : JudgeWaitsMissing judgeStates := by
  intro ts l m check hmem hnone
  rw [judgeStates_eq]
  exact mem_waitsOn.mpr ⟨hmem, by simp [judge, hnone]⟩

theorem judge_leavesCI_skips_ci : JudgeLeavesCISkipsCI judgeStates := by
  intro ts m check c hs hci
  rw [judgeStates_eq]
  have hj : judge ts.states true m check = some none := by simp [judge, hs, hci]
  refine ⟨fun h => ?_, fun f hf heq => ?_⟩
  · have := (mem_waitsOn.mp h).2
    simp [hj] at this
  · have := failsOn_at hf heq
    simp [hj] at this

theorem judge_pass_iff_yes : JudgePassIffYes judgeStates := by
  intro ts l m check c hmem hs hskip
  rw [judgeStates_eq]
  have hl : (l && c.ciCase != "") = false := by
    cases l <;> simp only [Bool.false_and, Bool.true_and, bne_eq_false_iff_eq] <;> simp_all
  constructor
  · rintro ⟨hw, hf⟩
    apply Classical.byContradiction
    intro hy
    have hy' : (c.state == stateYes) = false := by simpa using hy
    by_cases hp : Pending c = true
    · by_cases hm : (m == "") = true
      · exact hw (mem_waitsOn.mpr ⟨hmem, by simp [judge, hs, hl, hy', hp, hm]⟩)
      · have hm' : (m == "") = false := by simpa using hm
        exact hf ⟨check, c.state, c.reason, m⟩ (mem_failsOn.mpr ⟨check, hmem, by simp [judge, hs, hl, hy', hp, hm']⟩) rfl
    · have hp' : Pending c = false := by simpa using hp
      exact hf ⟨check, c.state, c.reason, ""⟩ (mem_failsOn.mpr ⟨check, hmem, by simp [judge, hs, hl, hy', hp']⟩) rfl
  · intro hy
    have hj : judge ts.states l m check = some none := by simp [judge, hs, hl, hy]
    refine ⟨fun h => ?_, fun f hf heq => ?_⟩
    · have := (mem_waitsOn.mp h).2
      simp [hj] at this
    · have := failsOn_at hf heq
      simp [hj] at this

theorem judge_former_head_fails_not_ended : JudgeFormerHeadFailsNotEnded judgeStates := by
  intro ts l m check c hmem hs hskip hny hp
  rw [judgeStates_eq]
  have hl : (l && c.ciCase != "") = false := by
    cases l <;> simp only [Bool.false_and, Bool.true_and, bne_eq_false_iff_eq] <;> simp_all
  have hy : (c.state == stateYes) = false := by simpa using hny
  refine ⟨fun hm => mem_waitsOn.mpr ⟨hmem, by simp [judge, hs, hl, hy, hp, hm]⟩, fun hm => ?_⟩
  have hm' : (m == "") = false := by simpa using hm
  exact mem_failsOn.mpr ⟨check, hmem, by simp [judge, hs, hl, hy, hp, hm']⟩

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

/-- info: 'Workflow.TestingRules.testing_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms testing_rule
/-- info: 'Workflow.TestingRules.testingMoveOf_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms testingMoveOf_rule
/-- info: 'Workflow.TestingRules.judge_waits_missing' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms judge_waits_missing
/-- info: 'Workflow.TestingRules.judge_pass_iff_yes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judge_pass_iff_yes
/-- info: 'Workflow.TestingRules.judge_leavesCI_skips_ci' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms judge_leavesCI_skips_ci
/--
info: 'Workflow.TestingRules.judge_former_head_fails_not_ended' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms judge_former_head_fails_not_ended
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
