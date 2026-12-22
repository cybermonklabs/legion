import Cores.Workflow.Attest

/-!
# `Workflow` testing move: `internal/core/workflow/testing.go` and `words_testing.go`

The testing move of a tester's report whose test record carries a check states serial: the functions that move no
task. `decideTesting`, which moves the task on or back, and `testingEvent`, which calls it, are in `Step.lean`, after
`moveOn` and `returnWork`.
-/

namespace Workflow

/-! ## The words of `testing.go` and `words_testing.go` -/

def stateYes : String := "yes"
def reasonNoResult : String := "no_result"
def reasonReadFailed : String := "read_failed"

/-- Go's `causeReport`: the cause of the decision the tester's report makes itself. -/
def testingCauseReport : String := "report"

def ToldTestingOnMain : String := "testing-failure-on-main"
def ToldTestingBound : String := "testing-wait-bound"

def WaitsForFence : String := "fence"
def WaitsForSet : String := "set"
def WaitsForChecks : String := "checks"
def WaitsForHead : String := "head"
def WaitsForHeadUnread : String := "head-unread"
def WaitsForFenceUnmet : String := "fence-unmet"
def WaitsForTestedHead : String := "tested-head"
/-- Go's `WaitsForTaskWait`: a report whose task waits for something of its own, its join, which no check state ends:
the move decides the report once the task no longer waits. A wait for the agent reaches no report of its own, since
rule 9a refuses a report of a task that runs no step where it stands. -/
def WaitsForTaskWait : String := "task-wait"

/-- Go's `testingMove`: one wait or one move back of the testing move at the tested head. A wait for the checks names
those it waits for (`waiting`) and those of them whose CI job has not ended (`notEnded`; every other check of `waiting`
has no state). -/
structure TestingMove where
  head : String := ""
  waitsFor : String := ""
  serial : Int64 := 0
  record : String := ""
  waiting : List String := []
  notEnded : List String := []
  recorded : String := ""
  bound : Bool := false
  failing : List FailingCheck := []
  deriving DecidableEq, Repr, Inhabited

/-- Go's `failingWords`. -/
def failingWords (c : FailingCheck) : String :=
  if c.movedTo != "" then
    let separator := if c.reason != "" then "; " else ""
    c.check ++ ": " ++ c.state ++ " (" ++ c.reason ++ separator ++ "the pull request moved to " ++ c.movedTo ++ ")"
  else if c.reason == "" then c.check ++ ": " ++ c.state
  else c.check ++ ": " ++ c.state ++ " (" ++ c.reason ++ ")"

/-- Go's `testingMove.sentence` for a move whose bound has not passed. -/
def unboundSentence (m : TestingMove) : String :=
  if m.waitsFor == WaitsForFence then
    s!"the move waits for Dispatch's check states through serial {m.serial} at {m.head}"
  else if m.waitsFor == WaitsForSet then
    "the move waits for Dispatch's states at " ++ m.head
  else if m.waitsFor == WaitsForChecks then
    "the move waits for the states of " ++
      ", ".intercalate (m.waiting.map fun c =>
        if m.notEnded.contains c then c ++ " (CI job not ended)" else c ++ " (state missing)") ++
      " at " ++ m.head
  else if m.waitsFor == WaitsForHead then
    "the move waits for a read of the pull request after the tester's report: the tester tested " ++ m.head ++
      ", the record holds " ++ m.recorded ++ ", and " ++ ", ".intercalate m.waiting ++ " have not ended at " ++ m.head
  else if m.waitsFor == WaitsForHeadUnread then
    "the move could not read the pull request after the tester's report, so it holds the task: the tester tested " ++
      m.head ++ ", the record holds " ++ m.recorded ++ ", and " ++ ", ".intercalate m.waiting ++ " have not ended at " ++
      m.head
  else if m.waitsFor == WaitsForFenceUnmet then
    s!"the move holds the task in testing: test record {m.record} names check states serial {m.serial}, and at its bound the daemon still holds " ++
      s!"no state event of the issue through it, so nothing has decided the tester's step at {m.head}; an event that reaches serial {m.serial} decides it then"
  else if m.waitsFor == WaitsForTestedHead then
    s!"the move holds the task in testing: the tester's report on test record {m.record} named no commit, and the task's own pull request " ++
      "named no head when it was taken, so no head holds the check states that decide the step, and nothing moves the task"
  else if m.waitsFor == WaitsForTaskWait then
    s!"the task waits for {m.recorded}, and the check states at {m.head} decide the tester's report once it no longer does"
  else
    "these checks do not pass at " ++ m.head ++ ": " ++ "; ".intercalate (m.failing.map failingWords)

/-- Go's `testingMove.sentence`: a move whose bound passed says so before the sentence of the same move unbound. -/
def TestingMove.sentence (m : TestingMove) : String :=
  if m.bound then
    "at the bound of its wait the move still holds the task in testing, and nothing moves it until the wait ends: " ++
      unboundSentence { m with bound := false }
  else unboundSentence m

/-- Go's `testingOnMainWords`: the task's own work where `failed` is empty, else the failed inputs. -/
def testingOnMainWords (issue task : String) (failed : List String) (m : TestingMove) : String :=
  if failed.length == 0 then
    s!"the check states fail task {task} of {issue} at {m.head}, and its work is already on main, so it is not sent back and nothing moves: " ++
      m.sentence
  else
    let names := ", ".intercalate failed
    s!"the check states fail task {task} of {issue} at {m.head}, and the work of every input the fail names ({names}) is already on main, so no " ++
      "input is sent back and nothing moves: " ++ m.sentence

/-! ## The functions of `testing.go` that move no task -/

/-- Go's `statesDecide`. -/
def statesDecide (r : Report) : Bool :=
  r.role == Tester && r.serialKnown

/-- Go's `TestedHeadOf`. -/
def testedHeadOf (t : Task) (r : Report) : String :=
  if r.commit != "" then r.commit
  else if t.pullState == PullRequestOpen then t.pullHead
  else ""

/-- The row and the kept evidence of Go's `report` (`step.go`) for a taken report: a tester's report at testing on a
serial record keeps no verdict, holds the serial, the named return and the tested head, and its evidence waits for the
decision. Go writes these lines inline in `report`; the copy names them so that `TestingRules` can state them. -/
def testerRecord (t : Task) (r : Report) (reported : Phase) (row : Row) (kept : List Attestation) :
    Row × List Attestation :=
  let row := { row with serial := 0, serialKnown := false, returnTo := 0, testedHead := "" }
  if statesDecide r && reported == Testing then
    ({ row with verdict := "", serial := r.serial, serialKnown := true, returnTo := r.returnTo,
                testedHead := testedHeadOf t r }, kept.map fun a => { a with verdict := "" })
  else (row, kept)

def checkStateOf (states : List CheckState) (check : String) : CheckState × Bool := Id.run do
  for s in states do
    if s.check == check then
      return (s, true)
  return (default, false)

def testedStatesOf (tested : List TestedStates) (task head : String) : TestedStates × Bool := Id.run do
  for ts in tested do
    if ts.task == task && ts.head == head then
      return (ts, true)
  return (default, false)

/-- Go's `judgeStates`: the checks it waits for and the checks that fail, each in the set's order. -/
def judgeStates (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List String × List FailingCheck := Id.run do
  let mut waiting : List String := []
  let mut failing : List FailingCheck := []
  for check in ts.checks do
    let (state, held) := checkStateOf ts.states check
    if !held then
      waiting := waiting ++ [check]
    else if leavesCI && state.ciCase != "" then
      pure ()
    else if state.state == stateYes then
      pure ()
    else if state.ciCase != "" && !state.ended && (state.reason == reasonNoResult || state.reason == reasonReadFailed) then
      if movedTo == "" then
        waiting := waiting ++ [check]
      else
        failing := failing ++ [{ check, state := state.state, reason := state.reason, movedTo }]
    else
      failing := failing ++ [{ check, state := state.state, reason := state.reason, movedTo := "" }]
  return (waiting, failing)

/-- Go's `formerHead`. -/
def formerHead (t : Task) (row : Row) (tested : String) : String × Bool :=
  if t.pullState != PullRequestOpen || t.pullHead == "" || t.pullHead == tested then ("", false)
  else (t.pullHead, t.pullReadAt > row.completed)

/-- Go's `standingTester`: the tester's row and run of the step `t` stands at where its report waits on the check
states, whatever else `t` waits for: `t` runs at a step of testing, that step's row is completed with a serial and no
verdict, and `t` waits neither on its attestation, which a decided report holds at its gate, nor on a verifying, which
the return of a task's inputs holds it at in place of that wait (`returnLacking`) and leaves only back to it. Its bound
belongs to the report, so a report stands through `t`'s wait for its join, and the bound tells the owner even then. -/
def standingTester (s : State) (t : Task) : Row × Run × Bool := Id.run do
  let (step, ok) := stepAt t t.«at»
  if !ok || t.state != TaskRunning || t.wait == WaitAttestation || t.wait == WaitVerifying || step.phase != Testing then
    return (default, default, false)
  let (row, held) := rowOf s.rows t.id t.«at» step.role
  if !held || row.completed == 0 || !row.serialKnown || row.verdict != "" then
    return (default, default, false)
  let (entry, _) := entryRun s.runs t.id t.«at» step.role
  return (row, entry, true)

/-- Go's `waitingTester`: a standing report whose task waits on nothing else. -/
def waitingTester (s : State) (t : Task) : Row × Run × Bool :=
  let (row, entry, ok) := standingTester s t
  if !ok || t.wait != "" then (default, default, false) else (row, entry, true)

/-- Go's `testingWaitOf`. -/
def testingWaitOf (t : Task) (row : Row) (entry : Run) (head : String) : TestingWait :=
  { task := t.id, entry := entry.entry, completed := row.completed, record := row.record, serial := row.serial,
    tested := head, repo := t.pullRepo, number := t.pullNumber }

/-- Go's `askTestingBound`: the bound of the report `w` names, asked and held pending. -/
def askTestingBound (st : Stepping) (w : TestingWait) : Stepping :=
  let st := (emit st { (default : Effect) with kind := EffectWaitBound, wait := w }).2
  { st with s.waitBounds := st.s.waitBounds ++ [w] }

/-- The move Go's `decideTesting` computes from the states held at `head` for a waiting report's `row`: a wait (its
`waitsFor`), a return (its `failing`), or a pass (neither). Go computes it inline; the copy names it so that
`TestingRules.testingMoveOf_rule` can read it. -/
def testingMoveOf (s : State) (t : Task) (row : Row) (head : String) : TestingMove := Id.run do
  let (former, observed) := formerHead t row head
  let owesRead := former != "" && !observed && !s.leavesCI
  let (ts, held) := testedStatesOf s.tested t.id head
  if !held || !ts.fenceReached then
    return { head, waitsFor := WaitsForFence, serial := row.serial, record := row.record }
  if !ts.setKnown then
    return { head, waitsFor := WaitsForSet }
  let movedTo := if observed then former else ""
  let (waiting, failing) := judgeStates ts s.leavesCI movedTo
  if waiting.length > 0 then
    let notEnded := waiting.filter (fun c => (checkStateOf ts.states c).2)
    if owesRead && (judgeStates ts s.leavesCI former).1.length == 0 then
      return { head, waitsFor := WaitsForHead, waiting, notEnded, recorded := former }
    return { head, waitsFor := WaitsForChecks, waiting, notEnded }
  if failing.length > 0 then
    return { head, failing }
  return {}

/-- Go's `tellTestingWait`. -/
def tellTestingWait (st : Stepping) (t : Task) (row : Row) (move : TestingMove) : Stepping :=
  (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := row.role, phase := Testing,
      summary := row.summary, why := move.sentence, head := move.head, waitsFor := move.waitsFor,
      waiting := move.waiting } }).2

/-- Go's `testingReportKey`: one tester's report of `t`'s step, for a once-only notice. It names no run's entry: a new
run of the step leaves the report that waits as it is. -/
def testingReportKey (s : State) (t : Task) (row : Row) : String :=
  s!"{s.issue}:{s.generation}:{t.id}:{row.completed}"

/-- Go's `tellTestingBoundOnce`: the tell of the wait's bound, or the tell at a report that has no tested head, which
stands in for it, once per report (`ToldTestingBound`). -/
def tellTestingBoundOnce (st : Stepping) (t : Task) (row : Row) (_entry : Run) (move : TestingMove) : Stepping :=
  let told : Told := { kind := ToldTestingBound, key := testingReportKey st.s t row }
  if st.s.told.contains told then st
  else tellTestingWait { st with s.told := putTold st.s.told told } t row move

/-- Go's `testingWaits`. -/
def testingWaits (st : Stepping) (t : Task) (row : Row) (entry : Run) (cause : String) (move : TestingMove) :
    Stepping :=
  if cause == testingCauseReport then tellTestingWait st t row move
  else if cause == CauseHeadUnread && move.waitsFor == WaitsForHead then
    tellTestingWait st t row { move with waitsFor := WaitsForHeadUnread }
  else if cause == CauseWaitBound then
    if move.waitsFor == WaitsForFence then tellTestingBoundOnce st t row entry { move with waitsFor := WaitsForFenceUnmet }
    else tellTestingBoundOnce st t row entry { move with bound := true }
  else st

/-- Go's `failedOnMain`: a fail of the check states sends back only work already on main, the task's own (no failed
inputs named) or every input the report names as failed (every input it attests, where it names none). -/
def failedOnMain (st : Stepping) (t : Task) (row : Row) : List String × Bool :=
  if onMain t then ([], true)
  else if !st.s.attests || !isStepPlace t t.«at» then ([], false)
  else
    let failed := if row.failedTasks.length == 0 then attestedInputs st.s t t.«at» else row.failedTasks
    (failed, onMainFailure st.s failed)

/-- Go's `tellTestingOnMain`. -/
def tellTestingOnMain (st : Stepping) (t : Task) (row : Row) (_entry : Run) (move : TestingMove)
    (failed : List String) : Stepping :=
  let told : Told := { kind := ToldTestingOnMain, key := testingReportKey st.s t row }
  if st.s.told.contains told then st
  else
    let st := { st with s.told := putTold st.s.told told }
    (emit st { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := st.s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := row.role,
        phase := Testing, summary := row.summary, why := testingOnMainWords st.s.issue t.id failed move,
        head := move.head, failing := move.failing } }).2

/-- Go's `namedReturn`. -/
def namedReturn (issue : String) (t : Task) (row : Row) : Int64 :=
  if row.returnTo <= 0 || returnRefusal issue t t.«at» Testing row.returnTo != "" then 0
  else row.returnTo

/-- Go's `settleTesterEvidence`: it reads the attester's pending rows at the step of any entry, since only the standing
report keeps rows pending there and a later run of the step, which leaves that report standing, has a later entry. -/
def settleTesterEvidence (st : Stepping) (ti : Nat) (row : Row) (_entry : Run) (fails : Bool) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  let mut i := 0
  for a in st.s.evidence do
    if a.attester != t.id || a.position != t.«at» || a.verdict != "" then
      i := i + 1
      continue
    let verdict :=
      if fails && (row.failedTasks.length == 0 || row.failedTasks.contains a.task) then VerdictFail else VerdictPass
    st := { st with s.evidence := st.s.evidence.set i { a with verdict } }
    i := i + 1
  return st

end Workflow
