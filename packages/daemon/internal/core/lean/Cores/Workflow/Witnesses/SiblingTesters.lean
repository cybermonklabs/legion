import Cores.Workflow.Step

/-!
# Two sibling testers of one input: the route to ProgressProof's `MissingAttestationHead`, and its finish (INFRA-6532)

ProgressProof's exclusion `MissingAttestationHead` (the sheet `progress-open-exclusions-2026-12-18`, item 5; the state
`sD`, `ProgressCloseCx2.lean:360-367` at `infra-6532/progress` 248b4b43), a stall of #10082's copy, had no fact. The
sheet names a route, read from the code: two attesters of one input that do not read
each other. This module builds it as facts on the copy's own step, as `Fact.lean` writes its facts: a fact's acts,
each a core event or an engine write, then its close (`Settle`, then `AgentAvailable` at the issue's generation).

The plan attests. `w` implements. `t` and `v` test `w`: each needs only `w` and attests it. `m` needs `t` and `v`, and
merges. `p0`: `w` passed at `hw` and the read of its own head stands; `t` and `v` joined `w` at `hw` and run their
tests, each with its run open in generation 3, so each one's report is owed.

1. Fact 1: `t`'s tester completes at its own commit `rt`, with the ancestry read the completion route attaches (`w` at
   `hw`). The copy keeps `t`'s pass of `w` (read head `rt`) and moves `t` to passed. `w` is not done (`v`'s cover is
   missing), so `t`'s read is not due.
2. Fact 2: `v`'s tester completes at its own commit `r` in the same way. The close makes `w` done (both testers cover
   it) and asks the read of `t`'s and of `v`'s own head.
3. Fact 3: the engine answers both reads (`readAnswer`): each task's joined inputs, in key order as the loader gives
   them (`corerun/workflowcore/report.go:35-43` at daemon-cutover 3e5132c7), are its own head read and its join's input
   `w`. Neither holds the other's attestation key: the outbox writes an `attestation:` key only where the read head
   holds that commit (`daemon/outbox_task_attestations.go:88-106`), and `t`'s head `rt` does not hold `v`'s commit `r`,
   nor `r` hold `rt` (each tester commits on its own branch, `record/plan_tasks.go:24`).

On #10082's copy, whose fence read every task, after fact 3 `t` and `v` stayed passed: every part of their finish held
but the attestation-head fence (each one's head had to hold the other's read head, as the other does not read it), and
one more close changed nothing, effects included; `m` waited on `t` and `v`, which nothing moved. This was `sD` with
the merge task the plan needs (`plan.Supported` refuses two sinks, `plan/validate.go:831-835`).
`Faults/SiblingHeadsWait.lean` plants that finish.

LEGION's ruling of 2026-12-18 08:34Z (#10082), in its words: "the attestation-head check applies only to a task that
implements or merges" (`AttestHeadScope.lean`). `route_finishes`: fact 3's close makes `t` and `v` done, though neither
head holds the other's read head (the unscoped fence, `heldAttestationHeads`, is false for each), and `m`, not started,
has every need done: its next move is its start (M9, `startReady`). `sD_finishes`: the sheet's own state `sD` (ported
from `ProgressCloseCx2.lean:353-367` at `infra-6532/progress` 248b4b43), whose close left `t` passed, now makes `t`
done. The read of `t`'s head stands there for the inputs main's record gives it, the sibling's attestation head among
them (`neededAttestationHeads` is not scoped): the scope changes the finish alone, and the read the loader reads back
keeps standing.
-/

namespace Workflow.Witnesses.SiblingTesters

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `w` implements, passed at `hw`; the read of its own head stands, having compared the inputs it needs now (none); its
own pull request open at `hw`. -/
def wTask : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "hw", joinedHead := "hw",
  joinedInputs := [{ key := "head:w", head := "hw" }], pullState := PullRequestOpen, pullHead := "hw",
  readComparedKnown := true }

/-- A tester of `w`: needs `w`, runs its test at place 1, its join at `j` holding `w` at `hw`. -/
def tester (id j : String) : Task := { (default : Task) with
  id := id, line := [testStep], «at» := 1, state := TaskRunning, needs := ["w"], attestationTargets := some ["w"], joinedHead := j,
  joinedInputs := [{ key := "w", head := "hw" }], joinAttempt := 1 }

/-- `m` needs `t` and `v`, and merges; it has not started. -/
def mTask : Task := { (default : Task) with id := "m", line := [mergeStep], needs := ["t", "v"] }

/-- Before the facts: each tester's run open in generation 3, its report owed. -/
def p0 : State := { (default : State) with
  issue := "L-7", tree := "L-7", generation := 3, owner := "L-7/architect", attests := true, movedAt := 100,
  runningAgentsKnown := true, tasks := [wTask, tester "t" "jt", tester "v" "jv", mTask],
  runs := [{ (default : Run) with task := "w", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
           { (default : Run) with task := "t", place := 1, role := Tester, claim := "q", entry := 2, given := true },
           { (default : Run) with task := "v", place := 1, role := Tester, claim := "q", entry := 3, given := true }],
  openRuns := [{ generation := 3, task := "t", place := 1, role := Tester, claim := "q", entry := 2, retroOpen := false },
               { generation := 3, task := "v", place := 1, role := Tester, claim := "q", entry := 3, retroOpen := false }] }

/-- The close of a fact with no engine acts: `Settle`, then `AgentAvailable` at the generation the `Settle` left. -/
def closeFact (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

/-- A tester's completion of `entry` at its own `commit`, passing, with the ancestry read the completion route attaches:
its own task, place 1, the entry, join attempt 1, the commit, and the input `w` at `hw`. -/
def testerReport (id : String) (entry : Int64) (commit : String) : Report :=
  { (default : Report) with
    key := id ++ "-1", claim := "q", role := Tester, task := id, generation := 3, serving := 3, entry := entry,
    commit := commit, verdict := VerdictPass, summary := "tested", body := "{}", record := "rec-" ++ id, version := 1,
    session := "s-" ++ id,
    read := { task := id, position := 1, entry := entry, attempt := 1, head := commit,
              inputs := [{ key := "w", head := "hw" }] } }

/-- The engine's answer of the read of task `i`'s own head `own` (`EngineWrite.readAnswer`, `Fact.lean`): its
joined inputs, in key order, are its own head read and its join's input `w`; no `attestation:` key, its head holding no
sibling's commit. Beside it the engine writes the digest of the inputs the read compared (main's `read:<task>`,
cybermonklabs/legion#9982 at 22fa0ba1), which the loader reads back as `readCompared`: `compared`, main's unscoped
`ReadInputs`, written as the loader gives it (its join's input `w` and the sibling's attestation head). -/
def readAnswer (s : State) (i : Nat) (own : String) (compared : List Input) : State :=
  let t := s.tasks.getD i default
  let t' := { t with joinedInputs := [{ key := "head:" ++ t.id, head := own }, { key := "w", head := "hw" }],
                     readCompared := compared, readComparedKnown := true }
  { s with tasks := s.tasks.set i t' }

/-- Fact 1: `t`'s report at `rt`, then its close. -/
def tOut : State × List Effect := step p0 (NewReport 200 (testerReport "t" 2 "rt"))
def p1 : State := closeFact tOut.1 210

/-- Fact 2: `v`'s report at `r`, then its close. -/
def vOut : State × List Effect := step p1 (NewReport 220 (testerReport "v" 3 "r"))
def p2 : State := closeFact vOut.1 230

/-- Fact 3's acts: the engine's answers of both reads, before the close. -/
def q3 : State :=
  readAnswer (readAnswer p2 1 "rt" [{ key := "attestation:w:v:1", head := "r" }, { key := "w", head := "hw" }]) 2 "r"
    [{ key := "attestation:w:t:1", head := "rt" }, { key := "w", head := "hw" }]

/-- Fact 3: its acts, then the close. -/
def p3 : State := closeFact q3 300

/-- The unscoped fence of task `i` in fact 3's state before its close. -/
def oldFence (i : Nat) : Bool := heldAttestationHeads q3 (q3.tasks.getD i default)

/-- **The route, with the decided rule.** `p0`: each tester runs at its test, its run open, its report owed. Fact 1
keeps `t`'s pass of `w` at `hw` (read head `rt`) and moves `t` to passed. Fact 2 keeps `v`'s at `r`; its close makes
`w` done and asks the read of both testers' heads. Fact 3 answers the reads; its close makes `t` and `v` done, though
the unscoped fence is false for each, and leaves `m` not started with every need done (M9). -/
theorem route_finishes :
    ((p0.tasks.getD 1 default).state = TaskRunning ∧ (p0.tasks.getD 1 default).wait = "" ∧
      (p0.tasks.getD 2 default).state = TaskRunning ∧ (p0.tasks.getD 2 default).wait = "") ∧
    (p1.tasks.getD 1 default).state = TaskPassed ∧ (p1.tasks.getD 0 default).state = TaskPassed ∧
    p1.evidence = [{ task := "w", attester := "t", position := 1, entry := 2, attempt := 1, sourceHead := "hw",
                     readHead := "rt", verdict := VerdictPass, report := "rec-t" }] ∧
    (p2.tasks.getD 0 default).state = TaskDone ∧ (p2.tasks.getD 1 default).state = TaskPassed ∧
    (p2.tasks.getD 2 default).state = TaskPassed ∧
    (step vOut.1 (NewSettle 230)).2.map (·.kind) = [EffectReadInputs, EffectReadInputs, EffectEndStep] ∧
    oldFence 1 = false ∧ oldFence 2 = false ∧
    (p3.tasks.getD 1 default).state = TaskDone ∧ (p3.tasks.getD 2 default).state = TaskDone ∧
    (p3.tasks.getD 3 default).state = "" ∧ inputsDone p3.tasks (p3.tasks.getD 3 default) = true := by
  decide +kernel

/-- A sibling tester that does not name `w` as a target does not add its attestation. -/
example :
    let t := { tester "t" "jt" with attestationTargets := none }
    let s := { p0 with tasks := [wTask, t, tester "v" "jv", mTask] }
    (step s (NewReport 200 (testerReport "t" 2 "rt"))).1.evidence = [] := by
  decide +kernel

/-- A saved pass remains named exactly while the attesting step still names that input. -/
example :
    let t := tester "t" "jt"
    let unnamed := { t with attestationTargets := none }
    let renamedHead := { t with joinedHead := "next" }
    let a : Attestation := { (default : Attestation) with task := "w", attester := "t", position := 1 }
    implementationInputs [wTask, t] t = implementationInputs [wTask, unnamed] unnamed ∧
      attestationNamed [wTask, t] a = true ∧ attestationNamed [wTask, unnamed] a = false ∧
      attestationNamed [wTask, renamedHead] a = true := by
  decide +kernel

/-! ## The sheet's state `sD` -/

/-- `w` implements and is done at `hw`. -/
def wDone : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
  joinedInputs := [{ key := "head:w", head := "hw" }] }

/-- `v` tests `w`, does not read `t`, and is done. -/
def vDone : Task := { (default : Task) with
  id := "v", line := [testStep], «at» := 1, state := TaskDone, needs := ["w"], attestationTargets := some ["w"],
  passedHead := "hv", joinedHead := "hv",
  joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }] }

/-- `t` tests `w`, implements nothing, and passed; its join holds `w` at `hw` and its own head, and no
`attestation:w:v:1`. -/
def tD0 : Task := { (default : Task) with
  id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["w"], attestationTargets := some ["w"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "w", head := "hw" }] }

/-- The sheet's `sD` as the sheet wrote it: `t` and `v` each attested `w` at `hw` passing; `v` read at `r`. -/
def sD0 : State := { (default : State) with
  attests := true, tasks := [wDone, vDone, tD0], runningAgentsKnown := true,
  evidence := [{ (default : Attestation) with
                  task := "w", attester := "t", position := 1, entry := 1, sourceHead := "hw", readHead := "rt",
                  verdict := VerdictPass },
               { (default : Attestation) with
                  task := "w", attester := "v", position := 1, entry := 2, sourceHead := "hw", readHead := "r",
                  verdict := VerdictPass }] }

/-- `t` with the read of its head standing: the engine wrote, beside its answer, the digest of the inputs the read
compared (main's `read:t`, cybermonklabs/legion#9982 at 22fa0ba1), `w` and `v`'s attestation head, as the loader gives
them. -/
def tD : Task := { tD0 with
  readCompared := [{ key := "attestation:w:v:1", head := "r" }, { key := "w", head := "hw" }], readComparedKnown := true }

/-- The sheet's `sD`, `t`'s read standing. -/
def sD : State := { sD0 with tasks := [wDone, vDone, tD] }

/-- **The sheet's state has a next move.** The close of `sD` makes `t` done, which #10082's copy left passed: its
unscoped fence is false (its head does not hold `v`'s read head `r`). The read of `t`'s head stands, for inputs that
hold `v`'s attestation head: the scope leaves what a read compares as main's record gives it. -/
theorem sD_finishes :
    heldAttestationHeads sD tD = false ∧ readStands sD tD = true ∧
      neededAttestationHeads sD tD = [{ key := "attestation:w:v:1", head := "r" }] ∧
      ((closeFact sD 5).tasks.getD 2 default).state = TaskDone := by
  decide +kernel

/--
info: 'Workflow.Witnesses.SiblingTesters.route_finishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms route_finishes
/-- info: 'Workflow.Witnesses.SiblingTesters.sD_finishes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sD_finishes

end Workflow.Witnesses.SiblingTesters
