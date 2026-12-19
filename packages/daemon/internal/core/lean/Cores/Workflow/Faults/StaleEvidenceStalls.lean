import Cores.Workflow.StaleEvidenceRules

/-!
# StaleEvidenceStalls: the settle that does not rejoin an attester whose evidence failed the input's current work

ProgressProof's route (`ProgressCloseRoute.lean` and `ProgressCloseCx3.lean` on `infra-6532/progress-wip` feaeef22,
kernel-checked there on the copy before LEGION's decisions of 2026-12-18), ported here onto the copy:

1. `c`, which attests input `a`, has its reviewer report while the linked pull request #13 requests changes and `a` is
   not on main. `rejectedAttestation` writes a fail of `a` at `a1`, `returnWork` returns `a`, and `c` waits for its
   attestation (fact 1).
2. `a`'s implementer completes at the same commit `a1`, so `a` passes again at `a1` (fact 2).
3. Before LEGION's decision of 2026-12-18 07:39Z the settle did not rejoin `c`: its own row is approved at its head and
   its join is current. It moved `c` on to its gate, which waits for `a`; `a`'s finish waits for `c`'s cover of `a`,
   which needs a pass of `a` at `a1` that only `c`'s attesting step, run again, writes. No next move. With `a`'s own
   pull request merged (the finished form, row 8's state) `c`'s gate waits for that cover alone.

`oldSettleAttestations` is that settle (`Step.lean` at `infra-6532/row7-row8-fix` c777f042, the rest of the copy as it
is now). `waiting` and `finished` are the two forms of the state fact 2's settle reads where the old settle ran. The
rule, `RejoinsStale`, holds of the copy (`rejoin_rule`, from `StaleEvidence.settle_rejoins_stale`) and fails for
`oldSettleAttestations` at both (`refutes_open`, `refutes_finished`). `controls`: at both the copy rejoins `c`, its join
asked, where the old settle leaves every task as it was (`facts`); with `c`'s evidence a pass at `a1` the copy rejoins
nothing at either, so the rule does not fire on a current pass.

`route_open` and `route_finished` are the route on the copy's own step, as ProgressProof writes its facts (the fact's
acts, then its close: `Settle`, the engine's acts, `AgentAvailable`), carried on past the rejoin: the join's answer and
the start of `c`'s review, then the reviewer's approval. Each ends with `a` done through `c`'s pass at `a1`, `c` waiting
for the read of its own head (its next move), its own evidence no longer stale, and no second rerun.
-/

namespace Workflow.Faults.StaleEvidenceStalls

open Workflow Workflow.SettleAttest Workflow.StaleEvidence

/-! ## The planted settle -/

/-- The settle's pass (`settlePass`) before LEGION's decision of 2026-12-18 07:39Z: neither rejoin reads
`ownEvidenceStale`. -/
def oldSettlePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let mut st := finishAttested st
  let settled := st.s
  for t in settled.tasks do
    let (ti, _) := taskIndex st.s.tasks t.id
    let (_, ready) := joinInputs settled.tasks t
    if !implements t && !onMain t && ready &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
        !joinedCurrent settled.tasks t then
      st := rejoinAttester st ti
      continue
    let (step, ok) := stepAt t t.«at»
    if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
      continue
    let row := rowAt st.s.rows t.id t.«at» step.role
    if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
      continue
    let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
    if !implements t && !onMain t && (rejected || !joinedCurrent settled.tasks t) then
      st := rejoinAttester st ti
      continue
    if step.phase == Reviewing && !onMain t &&
        !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead) then
      continue
    let (word, writer) := handoffOf step.phase
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (ended, worked) := endingOf st.s t step.phase row entry
    st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                         verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return st

/-- The settle before the decision: the old pass repeated until a pass changes nothing, as `settleRounds` repeats the
copy's. -/
def oldRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := oldSettlePass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else oldRounds fuel next

def oldSettleAttestations (st : Stepping) : Stepping := oldRounds (st.s.tasks.length + 1) st

/-- The rule over a settle of the attestations `p` (`StaleEvidence.settle_rejoins_stale`): the settle asks the join of
every attester of its input that implements nothing, that holds stale own evidence for an input it reads, and whose
first attesting place is on its line, where either its own work is not on main and it passed past its first step
(LEGION 15:28Z) or waits for its attestation where its work stands and its join is ready on the state the rerun of the
done attesters leaves (LEGION
15:08Z (b)), or it is done, its join is ready, and its issue is in the workflow with no task verifying (LEGION 08:34Z,
15:08Z (a); on main or not, LEGION 20:55Z (a)). -/
def RejoinsStale (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      ((onMain (st.s.tasks.getD j default) = false ∧ JoinReady (rerunDone st).s (st.s.tasks.getD j default) ∧
          ((st.s.tasks.getD j default).state = TaskPassed ∧ (st.s.tasks.getD j default).«at» ≠ 0 ∨
            WaitsSettled st.s (st.s.tasks.getD j default))) ∨
        ((st.s.tasks.getD j default).state = TaskDone ∧ JoinReady st.s (st.s.tasks.getD j default) ∧
          st.s.outOfWorkflow = false ∧ ∀ u ∈ st.s.tasks, u.state ≠ TaskVerifying)) →
      ∃ m, (p st).effects = st.effects ++ m ∧ AsksJoin (st.s.tasks.getD j default) m

/-- The copy keeps it. -/
theorem rejoin_rule : RejoinsStale settleAttestations := fun st hN ha hl => settle_rejoins_stale st hN ha hl

/-! ## ProgressProof's fixture -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: implements, passed at `a1`, its own pull request open at `a1`: not on main. The read of its head compared the
inputs it needs now, none (main's `read:a` digest, #9982). -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1",
    readComparedKnown := true }

/-- `c`: implements nothing, needs `a`, reviews (attesting) then merges; its join took `a1` into `c1`, its own pull
request #12 open at `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "c1" }

/-- `c`'s own pull request #12, the issue's. -/
def ownPull : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := "clean" }

/-- The linked pull request #13, open, with changes requested at `l1`. -/
def linkedRejected : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "l1", repo := "o/r", number := 13, mergeState := "clean",
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "l1", body := "L: fix this" } }

/-- `c`'s reviewer's run at place 1, open in the issue's generation. -/
def reviewerRun : OpenRun :=
  { generation := 3, task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, retroOpen := false }

/-- row8-check.md's case (b1) with `a` not on main: `c`'s reviewer row holds the reviewer's own approval at `c1`, the
linked pull request requests changes; `c`'s reviewer's report is owed. -/
def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, pullRequest := ownPull, tasks := [aTask, cTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with
      task := "c", place := 1, role := Reviewer,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "review body" } }],
    linked := [linkedRejected], openRuns := [reviewerRun] }

/-! ## The facts, as ProgressProof's `Fact.lean` writes them -/

/-- An act of a fact: an event, or the engine's write of a state. -/
inductive Act
  | event (e : Event)
  | write (s : State)

def applyAct (s : State) : Act → State
  | .event e => (step s e).1
  | .write s' => s'

def runActs (s : State) (acts : List Act) : State := acts.foldl applyAct s

/-- The close of a fact: `Settle`, then `AgentAvailable` at the issue's generation. -/
def closeFact (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

def factOf (s : State) (acts : List Act) («at» : Core.Time) : State := closeFact (runActs s acts) «at»

/-- `c`'s reviewer's completion at `c1`, naming no task. -/
def reviewerReport : Report :=
  { (default : Report) with
    key := "rev-1", claim := "v", role := Reviewer, task := "c", generation := 3, serving := 3, entry := 1,
    commit := "c1", summary := "review", body := "{\"review\":1}", write := WriteWritten, record := "rec-rev",
    version := 1, session := "s-rev" }

/-- Fact 1: the reviewer's report; then its close. -/
def r1 : State := factOf r0 [.event (NewReport 200 reviewerReport)] 210

/-- `a`'s implementer's run at place 1, entry 2, in the generation. -/
def aRun : OpenRun :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2, retroOpen := false }

/-- `a`'s implementer's completion of entry 2 at the same commit `a1`. -/
def implReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "a1", summary := "again", body := "{\"impl\":2}", write := WriteWritten, record := "rec-impl",
    version := 1, session := "s-impl" }

/-- Fact 2's state before its report: the engine's start of `a`'s run and the start's delivery. -/
def beforeImpl : State :=
  runActs r1 [.write { r1 with openRuns := r1.openRuns ++ [aRun] }, .event (NewDelivered 250 1)]

/-- Fact 2's report, and what it emits. -/
def implOut : State × List Effect := step beforeImpl (NewReport 260 implReport)

/-- Fact 2: the start of `a`'s run, its delivery, `a`'s implementer's report at `a1`; then its close. -/
def r2 : State := closeFact implOut.1 300

/-- The engine's answer to `c`'s join (`EngineWrite.joinAnswer`, `workflow/task_copy.go` `taskJoined`): its joined head
and inputs, its wait for the join ended. -/
def joinAnswer (s : State) : State :=
  { s with
    tasks := s.tasks.set 1
      { (s.tasks.getD 1 default) with wait := "", joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }] } }

/-- The start of `c`'s review the join gives in the same fact (`startWaited`): the core's `AwaitAgent` door. -/
def cStart : Owe :=
  { (default : Owe) with claim := "v", role := Reviewer, task := "c", place := 1, phase := Reviewing }

/-- A fact that answers `c`'s join and starts its review; then its close. -/
def joinFact (s : State) («at» : Core.Time) : State := closeFact (step (joinAnswer s) (NewAwaitAgent «at» cStart)).1 («at» + 10)

/-- `c`'s reviewer's run at place 1, entry 2, in the generation. -/
def cRun : OpenRun :=
  { generation := 3, task := "c", place := 1, role := Reviewer, claim := "v", entry := 2, retroOpen := false }

/-- GitHub's write of the reviewer's approvals (`EngineWrite.gitHub`): `c`'s own pull request at `c1`, and the linked
pull requests at their heads. -/
def approvals (s : State) : State :=
  { s with
    rows := s.rows.map fun r =>
      if r.task == "c" && r.role == Reviewer then
        { r with decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "again" } }
      else r
    linked := s.linked.map fun pr =>
      { pr with decision := { (default : ReviewDecision) with state := DecisionApproved, head := pr.head, body := "fixed" } } }

/-- `c`'s reviewer's completion of entry 2 at `c1`, naming no task. -/
def reviewerReport2 : Report :=
  { (default : Report) with
    key := "rev-2", claim := "v", role := Reviewer, task := "c", generation := 3, serving := 3, entry := 2,
    commit := "c1", summary := "review again", body := "{\"review\":2}", write := WriteWritten, record := "rec-rev-2",
    version := 1, session := "s-rev" }

/-- A fact that starts `c`'s reviewer run (entry 2), delivers its owed start (effect `owed`), writes the approvals, and
takes the reviewer's report: its state before the report. -/
def beforeReview (s : State) (owed : Core.EffectID) : State :=
  approvals (runActs s [.write { s with openRuns := s.openRuns ++ [cRun] }, .event (NewDelivered (s.movedAt + 1) owed)])

/-- The rerun's pass of `a` by `c` at `a1`: entry 2, join attempt 2, read at `c1`. -/
def rerunPass : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 2, attempt := 2, sourceHead := "a1", readHead := "c1",
    verdict := VerdictPass, report := "rec-rev-2" }

/-! ## The route, open form -/

def r3 : State := joinFact r2 310
def reviewOut : State × List Effect := step (beforeReview r3 10) (NewReport 340 reviewerReport2)
def r4 : State := closeFact reviewOut.1 350

/-- **(iii) The route ends with `a` done through `c`'s pass.** Fact 1 writes the fail of `a` at `a1` by `c` and returns
`a`; `c` waits for its attestation. Fact 2 passes `a` at `a1` again, and the copy's settle rejoins `c`: its report asks
`c`'s join, attempt 2 at its attesting place 1. Fact 3 answers the join and starts `c`'s review; fact 4 takes the
reviewer's approval: `c`'s evidence for `a` is now the rerun's pass at `a1`, and the settle of the attestations makes
`a` done with it. `c` waits at its gate for the read of its own head, which the report asked (its next move), its own
evidence no longer stale; a further close rejoins nothing (one rerun at `a1`). -/
theorem route_open :
    r1.evidence = [{ task := "a", attester := "c", position := 1, entry := 1, attempt := 1, sourceHead := "a1",
                     readHead := "c1", verdict := VerdictFail, report := "rec-rev" }] ∧
      (r1.tasks.getD 0 default).state = TaskRunning ∧ (r1.tasks.getD 1 default).wait = WaitAttestation ∧
      implOut.2.any (fun e => e.kind == EffectJoin && e.join.task == "c" && e.join.attempt == 2 &&
        e.join.place == 1) = true ∧
      (r2.tasks.getD 0 default).state = TaskPassed ∧ (r2.tasks.getD 0 default).passedHead = "a1" ∧
      (r2.tasks.getD 1 default).wait = WaitJoin ∧ (r2.tasks.getD 1 default).joinAttempt = 2 ∧
      (r4.tasks.getD 0 default).state = TaskDone ∧ r4.evidence = [rerunPass] ∧
      (r4.tasks.getD 1 default).wait = WaitAttestation ∧ (r4.tasks.getD 1 default).joinAttempt = 2 ∧
      ownEvidenceStale r4 (r4.tasks.getD 1 default) = false ∧
      reviewOut.2.any (fun e => e.kind == EffectReadInputs && e.inputs.task == "c") = true ∧
      ((closeFact r4 400).tasks.getD 1 default).joinAttempt = 2 ∧
      ((closeFact r4 400).tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-! ## A second rerun at the same passed head -/

/-- GitHub's write of the rerun reviewer's request for changes on `c`'s own pull request at `c1`. -/
def changesAgain (s : State) : State :=
  { s with
    rows := s.rows.map fun r =>
      if r.task == "c" && r.role == Reviewer then
        { r with decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "c1", body := "still" } }
      else r }

/-- `a`'s implementer's run at place 1, entry 3. -/
def aRun3 : OpenRun :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 3, retroOpen := false }

/-- `a`'s implementer's completion of entry 3, again at `a1`. -/
def implReport3 : Report :=
  { (default : Report) with
    key := "impl-3", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 3,
    commit := "a1", summary := "same again", body := "{\"impl\":3}", write := WriteWritten, record := "rec-impl-3",
    version := 1, session := "s-impl" }

/-- From `r3` (`c` rejoined, its review started at attempt 2) the rerun's reviewer requests changes instead. -/
def failAgainOut : State × List Effect :=
  step (changesAgain (runActs r3 [.write { r3 with openRuns := r3.openRuns ++ [cRun] }, .event (NewDelivered 330 10)]))
    (NewReport 340 reviewerReport2)

def s5 : State := closeFact failAgainOut.1 350

/-- `a`'s implementer completes again at the same commit `a1`. -/
def passAgainOut : State × List Effect :=
  step (runActs s5 [.write { s5 with openRuns := s5.openRuns ++ [aRun3] }, .event (NewDelivered 360 13)])
    (NewReport 370 implReport3)

/-- **The per-head wording is false.** "At most one rerun per input per passed head" fails: the rerun's reviewer fails
`a` at `a1` again (`a` is not on main, so R7 does not refuse it), the copy writes that fail and returns `a`; `a`'s
implementer completes at the same commit, so `a` passes at `a1` again, and the settle rejoins `c` a second time
(attempt 3) at the same passed head. Each extra rerun follows a return and a pass of `a`, agent work, never the core
alone: the bound is one rerun per pass of an input. -/
theorem second_rerun_same_head :
    ((failAgainOut.1.tasks.getD 0 default).state = TaskRunning ∧ (failAgainOut.1.tasks.getD 0 default).pass = 2) ∧
      failAgainOut.1.evidence = [{ rerunPass with verdict := VerdictFail }] ∧
      (passAgainOut.1.tasks.getD 0 default).state = TaskPassed ∧ (passAgainOut.1.tasks.getD 0 default).passedHead = "a1" ∧
      (passAgainOut.1.tasks.getD 1 default).wait = WaitJoin ∧ (passAgainOut.1.tasks.getD 1 default).joinAttempt = 3 ∧
      passAgainOut.2.any (fun e => e.kind == EffectJoin && e.join.task == "c" && e.join.attempt == 3) = true := by
  decide +kernel

/--
info: 'Workflow.Faults.StaleEvidenceStalls.second_rerun_same_head' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms second_rerun_same_head

/-! ## The settle's input in fact 2, open and finished, the planted settle, and the controls -/

/-- What fact 2's settle reads where the old settle ran (ProgressProof's `r2`, `fact2_route`, `failOpen`): `a` passed
at `a1` after its return, its own pull request open; `c` waits for its attestation at its review, its row approved at
its pull request's head `c1` and completed, its join current, its evidence the fail of `a` at `a1`. -/
def waiting : State :=
  { r0 with
    tasks := [{ aTask with pass := 1 }, { cTask with wait := WaitAttestation }],
    rows := [{ (default : Row) with
      task := "c", place := 1, role := Reviewer, claim := "v", commit := "c1", completed := 200, record := "rec-rev",
      version := 1, session := "s-rev", summary := "review", report := "{\"review\":1}",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "review body" } }],
    evidence := [{ task := "a", attester := "c", position := 1, entry := 1, attempt := 1, sourceHead := "a1",
                   readHead := "c1", verdict := VerdictFail, report := "rec-rev" }],
    linked := [], openRuns := [] }

/-- The finished form (ProgressProof's `r4`, `failFinished`, row 8's state): `a`'s own pull request merged to main, so
`a` stands on main; `c` waits at its gate with the fail of `a` at `a1`, the read of its own head answered, having
compared `a` at `a1` (main's `read:c` digest, #9982). -/
def finished : State :=
  { waiting with
    tasks := [{ aTask with pass := 1, pullState := PullRequestMerged },
              { cTask with wait := WaitAttestation,
                           joinedInputs := [{ key := "a", head := "a1" }, { key := "head:c", head := "c1" }],
                           readCompared := [{ key := "a", head := "a1" }], readComparedKnown := true }] }

def at300 (s : State) : Stepping := { s, effects := [], «at» := 300 }

/-- `s` with `c`'s evidence a pass of `a` at `a1`. -/
def passed (s : State) : State := { s with evidence := s.evidence.map fun a => { a with verdict := VerdictPass } }

/-! ## The route, finished form -/

def g1 : State := closeFact finished 300
def g2 : State := joinFact g1 310
def g3 : State := closeFact (step (beforeReview g2 2) (NewReport 340 reviewerReport2)).1 350

/-- **(iii), finished form.** From row 8's state the close rejoins `c` (its own evidence for `a`, on main, is the fail
at `a1`); the join's answer and the start rerun its review; the reviewer's approval writes the rerun's pass of `a` at
`a1`, and `a` is done with it. `c` waits for the read of its own head, its own evidence no longer stale. -/
theorem route_finished :
    onMain (finished.tasks.getD 0 default) = true ∧
      (g1.tasks.getD 1 default).wait = WaitJoin ∧ (g1.tasks.getD 1 default).joinAttempt = 2 ∧
      (g3.tasks.getD 0 default).state = TaskDone ∧ g3.evidence = [rerunPass] ∧
      (g3.tasks.getD 1 default).wait = WaitAttestation ∧ (g3.tasks.getD 1 default).joinAttempt = 2 ∧
      ownEvidenceStale g3 (g3.tasks.getD 1 default) = false := by
  decide +kernel

theorem facts :
    (waiting.tasks.map (·.id)).Nodup ∧ waiting.attests = true ∧ waiting.lingers = false ∧
      implements (waiting.tasks.getD 1 default) = false ∧ onMain (waiting.tasks.getD 1 default) = false ∧
      JoinReady waiting (waiting.tasks.getD 1 default) ∧ WaitsSettled waiting (waiting.tasks.getD 1 default) ∧
      ownEvidenceStale waiting (waiting.tasks.getD 1 default) = true ∧
      (stepAt (waiting.tasks.getD 1 default) (firstAttesting (waiting.tasks.getD 1 default))).2 = true ∧
      (oldSettleAttestations (at300 waiting)).s.tasks = waiting.tasks ∧
      (oldSettleAttestations (at300 waiting)).effects = [] ∧
    (finished.tasks.map (·.id)).Nodup ∧ finished.attests = true ∧ finished.lingers = false ∧
      implements (finished.tasks.getD 1 default) = false ∧ onMain (finished.tasks.getD 1 default) = false ∧
      JoinReady finished (finished.tasks.getD 1 default) ∧ WaitsSettled finished (finished.tasks.getD 1 default) ∧
      ownEvidenceStale finished (finished.tasks.getD 1 default) = true ∧
      (stepAt (finished.tasks.getD 1 default) (firstAttesting (finished.tasks.getD 1 default))).2 = true ∧
      (oldSettleAttestations (at300 finished)).s.tasks = finished.tasks ∧
      (oldSettleAttestations (at300 finished)).effects = [] ∧
    JoinReady (rerunDone (at300 waiting)).s (waiting.tasks.getD 1 default) ∧
      JoinReady (rerunDone (at300 finished)).s (finished.tasks.getD 1 default) := by
  decide +kernel

/-- The controls: at both forms the copy rejoins `c`, its join asked, where the old settle leaves every task as it was
(`facts`); with `c`'s evidence a pass at `a1`, `c` holds no stale evidence and the copy rejoins nothing, at both forms
(at the finished form `c`'s gate opens and it moves on to its merge). -/
theorem controls :
    (settleAttestations (at300 waiting)).s.tasks.getD 1 default = Rejoined (waiting.tasks.getD 1 default) ∧
      (settleAttestations (at300 waiting)).effects.map (·.kind) = [EffectJoin] ∧
      (settleAttestations (at300 finished)).s.tasks.getD 1 default = Rejoined (finished.tasks.getD 1 default) ∧
      (settleAttestations (at300 finished)).effects.map (·.kind) = [EffectJoin] ∧
      ownEvidenceStale (passed waiting) ((passed waiting).tasks.getD 1 default) = false ∧
      ((settleAttestations (at300 (passed waiting))).s.tasks.getD 1 default).wait = WaitAttestation ∧
      ((settleAttestations (at300 (passed waiting))).effects.map (·.kind)).contains EffectJoin = false ∧
      ownEvidenceStale (passed finished) ((passed finished).tasks.getD 1 default) = false ∧
      ((settleAttestations (at300 (passed finished))).s.tasks.getD 1 default).«at» = 2 ∧
      ((settleAttestations (at300 (passed finished))).effects.map (·.kind)).contains EffectJoin = false := by
  decide +kernel

/-- The old settle asks no join at all where `c` waits with the fail of `a` at `a1`, `a` open: it breaks the rule. -/
theorem refutes_open : ¬ RejoinsStale oldSettleAttestations := by
  intro h
  obtain ⟨hN, ha, hl, hi, hm, -, hw, hs, hok, -, he, -, -, -, -, -, -, -, -, -, -, -, hjr, -⟩ := facts
  obtain ⟨m, hm', f, hf, -⟩ := h (at300 waiting) hN ha hl 1 (by decide) hi ((ownEvidenceStale_iff _ _).mp hs) hok
    (Or.inl ⟨hm, hjr, Or.inr hw⟩)
  have hm0 : m = [] := by
    rw [he] at hm'
    simpa [at300] using hm'.symm
  rw [hm0] at hf
  cases hf

/-- The old settle asks no join where `c` waits with the fail of `a` at `a1`, `a` on main (row 8's state): it breaks the
rule. -/
theorem refutes_finished : ¬ RejoinsStale oldSettleAttestations := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, hN, ha, hl, hi, hm, -, hw, hs, hok, -, he, -, hjr⟩ := facts
  obtain ⟨m, hm', f, hf, -⟩ := h (at300 finished) hN ha hl 1 (by decide) hi ((ownEvidenceStale_iff _ _).mp hs) hok
    (Or.inl ⟨hm, hjr, Or.inr hw⟩)
  have hm0 : m = [] := by
    rw [he] at hm'
    simpa [at300] using hm'.symm
  rw [hm0] at hf
  cases hf

/-- info: 'Workflow.Faults.StaleEvidenceStalls.rejoin_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_rule
/-- info: 'Workflow.Faults.StaleEvidenceStalls.route_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_open
/--
info: 'Workflow.Faults.StaleEvidenceStalls.route_finished' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms route_finished
/-- info: 'Workflow.Faults.StaleEvidenceStalls.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.StaleEvidenceStalls.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/--
info: 'Workflow.Faults.StaleEvidenceStalls.refutes_open' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_open
/--
info: 'Workflow.Faults.StaleEvidenceStalls.refutes_finished' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_finished

end Workflow.Faults.StaleEvidenceStalls
