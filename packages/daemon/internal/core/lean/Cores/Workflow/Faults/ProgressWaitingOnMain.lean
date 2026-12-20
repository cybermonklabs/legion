import Cores.Workflow.ProgressHeads

/-!
# ProgressWaitingOnMain: the settle's waiting rejoin before LEGION's rule of 2026-12-19 02:28:59Z

`settlePass` here is the copy's `settlePass` (`Step.lean`) with one change: the clause that rejoins a task waiting for
its attestation reads `!onMain t` beside `!implements t`, as the copy did before LEGION's rule of 2026-12-19
02:28:59Z (the 20:16Z form; main's `workflow/attestation.go:718` reads no own pull request there). So an attester that
implements nothing, whose own pull request merged to main, is not rejoined while it waits: the pass moves it on, and a
pass of a waiting task records no head (`passRecordsHead`), so it passes at `""`.

The route (`cx_ownMergeOnMain`'s before the rule, to the fact's close): from `before` (keeping `Inv`,
`Heads.HeadsKept` and `HeadsRecorded`), GitHub's write of `m`'s own pull request merged to main (`EngineWrite.gitHub`)
leaves `m` waiting on a fail of its own. In the close's settle the plant's first pass moves `m` on at `""` and, later
in the same pass, rejoins `m2`, an input of `m` whose own evidence is stale; so at every later pass `m`'s join is not
ready and the first clause leaves `m` passed at `""`. `w`, passed, needs `m`: `refutes`, `HeadsRecorded` fails at the
fact's close. `control`: the copy's `step` rejoins `m` in the first pass, and the fact's close keeps `HeadsRecorded`
and `Heads.HeadsKept`.
-/

namespace Workflow.Faults.ProgressWaitingOnMain

open Workflow Workflow.Progress
open Close (HeadsRecorded)

/-- The copy's `settlePass` with the waiting clause before the rule: `!onMain t` beside `!implements t`. -/
def settlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        (!joinedCurrent settled.tasks t || t.state == TaskPassed && ownEvidenceStale settled t) && t.«at» != 0 then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    let unstood := row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person)
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && !onMain t &&
        (unstood || rejected || !joinedCurrent settled.tasks t || ownEvidenceStale settled t) then
      st := rejoinAttester st ti
      continue
    if unstood then
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      st := reenterReview st ti
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- The copy's `settleRounds` over the planted pass. -/
def settleRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePass (rerunDone st)
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else settleRounds fuel next

/-- The copy's `settle` over the planted settle of the attestations. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleRounds (st.s.tasks.length + 1) st) none)))
  (st.s, st.effects)

/-- The copy's `step` with the planted `settle`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettle then settle s e.«at» else Workflow.step s e

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/impl", implements := true }
def testStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim, attests := true }

/-- `a` implements and passed at `a1`. -/
def passedA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1" }

/-- `m` tests `a`, needs `a` and `m2`, implements nothing, and waits for its attestation on its own fail of `a`, with no
passed head; its own pull request is `pull` at `m1`. -/
def waitingM (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [testStep "LEG-7/tester"], «at» := 1, state := TaskRunning, needs := ["a", "m2"],
    wait := WaitAttestation, joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }, { key := "m2", head := "m21" }],
    joinAttempt := 1, pullState := pull, pullHead := "m1" }

/-- `m2` tests `a`, needs `a`, and passed at `m21`; it holds no attestation of its own, so its own evidence is stale. -/
def passedM2 : Task :=
  { (default : Task) with
    id := "m2", line := [testStep "LEG-7/tester2"], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "m21",
    joinedHead := "m21", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

/-- `w` tests `m`, needs `m`, and passed at `w1`. -/
def passedW : Task :=
  { (default : Task) with
    id := "w", line := [testStep "LEG-7/tester3"], «at» := 1, state := TaskPassed, needs := ["m"], passedHead := "w1",
    joinedHead := "w1", joinAttempt := 1 }

/-- `m`'s tester completed its test with the verdict fail. -/
def failedRowM : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Tester, claim := "LEG-7/tester", commit := "m1", record := "rec-m",
    verdict := VerdictFail, completed := 5 }

def failOfA : Attestation :=
  { task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "a1",
    verdict := VerdictFail, report := "r" }

def state (pull : String) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [passedA, waitingM pull, passedM2, passedW], evidence := [failOfA], runningAgentsKnown := true,
    rows := [failedRowM] }

def before : State := state PullRequestOpen

def merged : State := state PullRequestMerged

def acts : List Act := [.write merged]

def rank (x : String) : Nat := if x = "w" then 3 else if x = "m" then 2 else if x = "m2" then 1 else 0

instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance

/-- **The route the rule closes**: from `before`, which keeps `Inv`, `Heads.HeadsKept` and `HeadsRecorded`, GitHub's
write of `m`'s own pull request merged to main is a write the contract admits, and the fact's close over the plant
leaves `m` passed at `""`, read by the open `w`: `HeadsRecorded` fails. -/
theorem refutes :
    Inv before ∧ Heads.HeadsKept before ∧ HeadsRecorded before ∧ (∀ u ∈ before.tasks, Heads.Shape u) ∧
      (∃ Q R, EngineWrite before merged Q R) ∧ Contract merged ∧ NoHolds merged ∧ Occupants merged ∧
      Heads.HeadsKept merged ∧
      ((factOf step before acts 300 [] []).tasks.getD 1 default).state = TaskPassed ∧
      ((factOf step before acts 300 [] []).tasks.getD 1 default).passedHead = "" ∧
      ¬ HeadsRecorded (factOf step before acts 300 [] []) := by
  refine ⟨by heads_inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel, ?_, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel⟩
  · refine ⟨_, _, EngineWrite.gitHub _ _ (fun _ h => absurd h (by decide)) ⟨fun h => h, fun _ _ _ => rfl, rfl, ?_, rfl⟩
      (by decide +kernel)⟩
    unfold MergedToMain
    decide +kernel
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩ <;> decide +kernel

/-- **The control**: the copy's `step` rejoins `m` in the close's first pass, and the fact's close keeps
`HeadsRecorded` and `Heads.HeadsKept`. -/
theorem control :
    ((Workflow.settlePass { s := merged, effects := [], «at» := 300 }).s.tasks.getD 1 default).state = TaskRunning ∧
      ((Workflow.settlePass { s := merged, effects := [], «at» := 300 }).s.tasks.getD 1 default).wait = WaitJoin ∧
      HeadsRecorded (factOf Workflow.step before acts 300 [] []) ∧
      Heads.HeadsKept (factOf Workflow.step before acts 300 [] []) := by
  decide +kernel

/--
info: 'Workflow.Faults.ProgressWaitingOnMain.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressWaitingOnMain.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressWaitingOnMain
