import Cores.Workflow.Step

/-!
# Several merges on the copy: a plan with two merging tasks reaches verifying

LEGION's rules of 2026-12-17 23:11Z and decisions of 23:45Z and 2026-12-18 00:51Z (INFRA-3570's R7, R12, R13, R22).
Each case is read on the copy's `step`; each fixture holds two tasks `a` and `b` that merge, each with its own pull
request (`a`'s #1, `b`'s #2), as `plan.Merging` gives a plan with two top-level tasks that no task needs.

- `first_merge_ends_its_task`, `last_merge_verifies`: a plan that does not attest. `a`'s own pull request merges while
  `b` implements: the move takes `a`'s merge from #1 and leaves `a` done, no task verifying; `b`'s merge, the last,
  taken from #2, leaves `b` verifying, the issue's move into verifying.
- `gate_reads_only_its_inputs`: a plan that attests. `a` waits at its merge's gate; `b`'s own pull request merged to
  main; `b`'s report lets `b` through its gate (`a`, another merging task `b` does not read, no longer holds it) and its
  merge is taken: `b` done, `a` still waiting. `then_last_verifies`: `a`'s own pull request merged to main, read at the
  next settle: `a` passes its gate and its merge, the last, leaves `a` verifying.
- `each_take_from_its_own_pull_request`: a settle releases both tasks held before their merges, `a`'s own pull request
  merged and `b`'s open, the event task's pull request `a`'s: `a`'s merge is taken from #1, `b`'s merger is owed.
- `each_merger_completion_its_own`: both merges' merger completions owed: each is taken and judges the close.
- `start_after_input_merge`: `c` needs `a`, which merges by itself, and does not attest it; `d` needs `a` and attests
  it. With `a` at its merge's gate after its last step's pass, its passed head recorded as every gate's is, a settle
  starts `d` alone: its `start_task` and its join, `d` at place 1 waiting for that join, Pass 0, owed nothing (a first
  start is a start, not a return: LEGION's decision with CHECK, 2026-12-18 15:28Z; and a start asks the task's join:
  LEGION's rule of 2026-12-18, agreed with the coordinator); once `a`'s work is on main, a settle starts `c` the same
  way.
-/

namespace Workflow.Witnesses.SeveralMerges

open Workflow

def line (impl : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := impl, implements := true },
   { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }]

def prOf (task : String) (n : Int64) (state head : String) : PullRequest :=
  { (default : PullRequest) with state, head, repo := "r", number := n, task }

def taskIn (s : State) (id : String) : Task := (taskOf s.tasks id).1

def takes (effs : List Effect) : List (String × Int64) :=
  (effs.filter (·.kind == EffectTakeMerge)).map fun f => (f.step.task, f.merge.number)

/-! ## A plan that does not attest -/

/-- `a` and `b` implement, each its implementer's row at its own head. -/
def twoRunning (aPull bPull : String) : State :=
  { (default : State) with
    issue := "L-2", generation := 3
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskRunning, line := line "ia"
        pullState := aPull, pullHead := "ha", pullRepo := "r", pullNumber := 1 },
      { (default : Task) with
        id := "b", «at» := 1, state := TaskRunning, line := line "ib"
        pullState := bPull, pullHead := "hb", pullRepo := "r", pullNumber := 2 }]
    rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, claim := "ia", commit := "ha" },
             { (default : Row) with task := "b", place := 1, role := Implementer, claim := "ib", commit := "hb" }]
    lastEffect := 10 }

/-- The fact of `task`'s own pull request #`n` merged at `head` (the loader has read its row merged). -/
def merged (task : String) (n : Int64) (head : String) : Event :=
  NewPullRequest 100 { task, own := true, tells := false, pullRequest := prOf task n PullRequestMerged head }

def firstOut : State × List Effect := step (twoRunning PullRequestMerged PullRequestOpen) (merged "a" 1 "ha")

theorem first_merge_ends_its_task :
    (taskIn firstOut.1 "a").state = TaskDone ∧ (taskIn firstOut.1 "a").«at» = 2 ∧
    (taskIn firstOut.1 "b").state = TaskRunning ∧
    firstOut.1.tasks.all (fun t => t.state != TaskVerifying) = true ∧ takes firstOut.2 = [("a", 1)] := by
  decide +kernel

/-- The state after `a`'s merge, `b`'s own pull request now merged as the loader reads it. -/
def afterFirst : State :=
  { firstOut.1 with tasks := firstOut.1.tasks.map fun t =>
      if t.id == "b" then { t with pullState := PullRequestMerged } else t }

def lastOut : State × List Effect := step afterFirst (merged "b" 2 "hb")

theorem last_merge_verifies :
    (taskIn lastOut.1 "a").state = TaskDone ∧ (taskIn lastOut.1 "b").state = TaskVerifying ∧
    takes lastOut.2 = [("b", 2)] := by
  decide +kernel

/-! ## A plan that attests: the merge's gate -/

/-- `a` waits at its merge's gate, its implementer's row completed; `b` at its implementer, its own pull request in
`bPull`; each with a run of its implementer. -/
def gateBoth (aPull bPull : String) : State :=
  { (default : State) with
    issue := "L-1", generation := 3, attests := true
    pullRequest := prOf "b" 2 bPull "hb"
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation, line := line "ia"
        pullState := aPull, pullHead := "ha", pullRepo := "r", pullNumber := 1 },
      { (default : Task) with
        id := "b", «at» := 1, state := TaskRunning, line := line "ib"
        pullState := bPull, pullHead := "hb", pullRepo := "r", pullNumber := 2 }]
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true },
             { (default : Run) with task := "b", place := 1, role := Implementer, claim := "ib", entry := 2, given := true }]
    rows := [{ (default : Row) with
               task := "a", place := 1, role := Implementer, claim := "ia", commit := "ha"
               completed := 50 }]
    lastEffect := 10 }

def bReports : Event := NewReport 100
  { (default : Report) with
    key := "kb", claim := "ib", role := Implementer, task := "b", generation := 3, serving := 3
    entry := 2, commit := "hb", body := "{}", write := WriteWritten, record := "rec", version := 1, session := "s" }

def gateOut : State × List Effect := step (gateBoth PullRequestOpen PullRequestMerged) bReports

theorem gate_reads_only_its_inputs :
    (taskIn gateOut.1 "b").state = TaskDone ∧ (taskIn gateOut.1 "b").«at» = 2 ∧
    (taskIn gateOut.1 "a").state = TaskRunning ∧ (taskIn gateOut.1 "a").wait = WaitAttestation ∧
    takes gateOut.2 = [("b", 2)] := by
  decide +kernel

/-- The state after `b`'s merge, `a`'s own pull request now merged to main as the loader reads it. -/
def aOnMain : State :=
  { gateOut.1 with tasks := gateOut.1.tasks.map fun t =>
      if t.id == "a" then { t with pullState := PullRequestMerged } else t }

def thenOut : State × List Effect := step aOnMain (NewSettle 200)

theorem then_last_verifies :
    (taskIn thenOut.1 "a").state = TaskVerifying ∧ (taskIn thenOut.1 "b").state = TaskDone ∧
    takes thenOut.2 = [("a", 1)] := by
  decide +kernel

/-! ## Each merge from its own pull request -/

/-- Both tasks held before their merges (no retro on the line); the state's pull request is `a`'s, as the settle's load
reads the first held task's. -/
def twoHeld : State :=
  { (default : State) with
    issue := "L-3", generation := 3
    pullRequest := prOf "a" 1 PullRequestMerged "ha"
    tasks := [
      { (default : Task) with
        id := "a", «at» := 2, state := TaskHeldForChildren, line := line "ia"
        pullState := PullRequestMerged, pullHead := "ha", pullRepo := "r", pullNumber := 1 },
      { (default : Task) with
        id := "b", «at» := 2, state := TaskHeldForChildren, line := line "ib"
        pullState := PullRequestOpen, pullHead := "hb", pullRepo := "r", pullNumber := 2 }]
    lastEffect := 10 }

def heldOut : State × List Effect := step twoHeld (NewSettle 100)

theorem each_take_from_its_own_pull_request :
    takes heldOut.2 = [("a", 1)] ∧ (taskIn heldOut.1 "a").state = TaskDone ∧
    (taskIn heldOut.1 "b").state = TaskRunning ∧
    (heldOut.2.any fun f => f.kind == EffectOweTask && f.owe.task == "b" && f.owe.role == Merger) = true := by
  decide +kernel

/-! ## Each merger's completion its own -/

def twoOwed : State :=
  { (default : State) with
    issue := "L-4", generation := 3, mergerOwed := ["a", "b"]
    tasks := [
      { (default : Task) with id := "a", «at» := 2, state := TaskDone, line := line "ia" },
      { (default : Task) with id := "b", «at» := 2, state := TaskVerifying, line := line "ib" }]
    runs := [{ (default : Run) with task := "a", place := 2, role := Merger, claim := "m", entry := 1, given := true },
             { (default : Run) with task := "b", place := 2, role := Merger, claim := "m", entry := 2, given := true }]
    lastEffect := 10 }

def mergerDone (task : String) (entry : Int64) (commit : String) : Event := NewReport 100
  { (default : Report) with
    key := "k" ++ task, claim := "m", role := Merger, task, generation := 3, serving := 3
    entry, commit, write := WriteWritten, record := "rec", version := 1, session := "s" }

def aDone : State × List Effect := step twoOwed (mergerDone "a" 1 "ma")
def bDone : State × List Effect := step aDone.1 (mergerDone "b" 2 "mb")

theorem each_merger_completion_its_own :
    aDone.1.mergerOwed = ["b"] ∧ (aDone.2.any (·.kind == EffectJudgeClose)) = true ∧
    bDone.1.mergerOwed = [] ∧ (bDone.2.any (·.kind == EffectJudgeClose)) = true := by
  decide +kernel

/-! ## A task that needs a task that merges by itself -/

def attester : List LineStep :=
  [{ (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true }]

/-- `a` merges by itself and waits at its merge's gate after its last step's pass at `ha`; `c` needs `a` and does not
attest it; `d` needs `a` and attests it. `aOnMain'` says whether `a`'s work is on main. -/
def starts (aOnMain' : Bool) : State :=
  { (default : State) with
    issue := "L-5", generation := 3, attests := true
    tasks := [
      { (default : Task) with
        id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation, line := line "ia", passedHead := "ha"
        passedHeadOnMain := aOnMain' },
      { (default : Task) with id := "c", state := TaskRunning, needs := ["a"], line := line "ic" },
      { (default : Task) with id := "d", state := TaskRunning, needs := ["a"], line := attester }]
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true }]
    rows := [{ (default : Row) with
               task := "a", place := 1, role := Implementer, claim := "ia", commit := "ha", verdict := VerdictPass
               completed := 50 }]
    lastEffect := 10 }

def startsOut (aOnMain' : Bool) : State × List Effect := step (starts aOnMain') (NewSettle 100)

def started (effs : List Effect) : List String :=
  (effs.filter (·.kind == EffectStartTask)).map (·.step.task)

/-- The joins a start asks: of a task at place 1, with no reason, not carried. -/
def startJoins (effs : List Effect) : List String :=
  (effs.filter fun f => f.kind == EffectJoin && f.join.place == 1 && f.join.reason == "" && !f.join.carried).map
    (·.join.task)

/-- No task is owed its step by the settle that starts it: the start owes nothing (LEGION's rule of 2026-12-18, agreed
with the coordinator); the join's end starts the step. -/
def owesStep (effs : List Effect) (id : String) : Bool :=
  effs.any fun f => (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) && f.owe.task == id

/-- `d` starts with its `start_task` and its join, at place 1, waiting for that join, Pass 0, its attempt 1, and owed
nothing; `c` waits at place 0 while `a`'s work is not on main, and starts the same way once it is. -/
theorem start_after_input_merge :
    started (startsOut false).2 = ["d"] ∧ startJoins (startsOut false).2 = ["d"] ∧
    owesStep (startsOut false).2 "d" = false ∧ (taskIn (startsOut false).1 "c").«at» = 0 ∧
    (taskIn (startsOut false).1 "d").«at» = 1 ∧ (taskIn (startsOut false).1 "d").state = TaskRunning ∧
    (taskIn (startsOut false).1 "d").wait = WaitJoin ∧ (taskIn (startsOut false).1 "d").pass = 0 ∧
    (taskIn (startsOut false).1 "d").joinAttempt = 1 ∧
    "c" ∈ started (startsOut true).2 ∧ "c" ∈ startJoins (startsOut true).2 ∧ owesStep (startsOut true).2 "c" = false ∧
    (taskIn (startsOut true).1 "c").«at» = 1 ∧ (taskIn (startsOut true).1 "c").wait = WaitJoin ∧
    (taskIn (startsOut true).1 "c").pass = 0 := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SeveralMerges.first_merge_ends_its_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms first_merge_ends_its_task
/-- info: 'Workflow.Witnesses.SeveralMerges.last_merge_verifies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms last_merge_verifies
/-- info: 'Workflow.Witnesses.SeveralMerges.gate_reads_only_its_inputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_reads_only_its_inputs
/-- info: 'Workflow.Witnesses.SeveralMerges.then_last_verifies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms then_last_verifies
/--
info: 'Workflow.Witnesses.SeveralMerges.each_take_from_its_own_pull_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms each_take_from_its_own_pull_request
/--
info: 'Workflow.Witnesses.SeveralMerges.each_merger_completion_its_own' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms each_merger_completion_its_own
/-- info: 'Workflow.Witnesses.SeveralMerges.start_after_input_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_after_input_merge

end Workflow.Witnesses.SeveralMerges
