import Cores.Workflow.Step

namespace ProgressLine
open _root_.Workflow

/-!
# The table of cybermonklabs/legion#9982: a task is finished only on the read of its own head

#9982 (LEGION, INFRA-3570; open at `b868a608`) fixed the engine on main: a pass carries its join's inputs to the task's
new head unread, and a pull request merged at that head proves where the branch stood, not what it holds, so neither
finishes the task; only an ancestry read of that head does, and the read's answer alone is the task's coverage there.
Its test `TestAPassedHeadCountsOnlyTheInputsItsOwnReadFound` (`workflow/attestation_test.go`) is the first three cases
here, read on the copy's step at a `Settle`; the fourth is the control the fix leaves as it was, the fifth the merge's
gate on the same proof.

The fixture: a plan that attests; `a` implements and is done at `head-a`; `c` implements, needs `a`, and passed at
`head-c`, its pass carrying its join's input `a@head-a` to `head-c` (`carried`); `c`'s implementer ran at place 1, so its
read can be asked. A read's answer is what #9982's engine writes for it: the read's inputs alone, `head:c` naming the
head it read (`attestationJoined` in `workflow/attestation.go`, `daemon/outbox_task_attestations.go:103`), and beside it
`read:c`, the digest of the inputs it compared, which the loader reads back as `readCompared` (`a@head-a`, the inputs
`c` needs now, so the read stands for them; main's 22fa0ba1).

- `merged_head_is_read`: `c`'s pull request merged at `head-c`, no read of `head-c`: `c` stays passed, and the read of
  `head-c` is asked.
- `read_lacking_input_keeps_passed`: the read of `head-c` found `a` missing, and `c`'s pull request merged: `c` stands
  as on main, neither done nor returned, and no read is asked again (LEGION 22:42Z).
- `read_holding_input_finishes`: the read found `a` at `head-a`: `c` is done, and no read is asked.
- `open_head_unread_is_read`: the control, `c`'s pull request open at `head-c`, no read: as in the first case.
- `merge_gate_waits_for_read`: `m` waits for attestation at its implementing place, before its merge, its pull request
  merged at `h` into another issue's branch, no read of `h`, and the issue's other task done: the merge's gate stays
  shut, `m` still waits at place 1 with its step not ended, and the read of `h` is asked. A merge into another issue's
  branch is no merge of the task's work (the spec's R24 at v105); a task whose own pull request merged to main stands as
  merged at its gate instead (LEGION's decision of 2026-12-17 04:13Z, `Witnesses/MergedGate.lean`).
- `read_lacking_input_returns`: the read of `head-c` found `a` missing, `c`'s pull request open: the settle returns `c`
  to its implementation step, running, its count of returns raised, its start owed carrying `head-c` as the head that
  failed and `a@head-a` as the input it does not contain (LEGION 22:36Z; main's start words, 22fa0ba1).
- `merged_outside_holds_no_dependent`: as in `read_lacking_input_keeps_passed`, and `e` needs `c` and passed at
  `head-e`, whose read found `c@head-c`: `c` holds no task, so `e` is done while `c` stays passed (LEGION 22:42Z).
- `merge_gate_lacking_returns`: `m` merges, needs `a`, and waits for attestation at the merge's gate, the read of its
  head `h` lacking `a`: the gate stays shut, and the settle returns `m` to its implementation step, its start owed
  carrying `h` and the input `a@head-a` it lacks (LEGION 22:53Z).
-/

namespace Workflow.Witnesses.OwnHeadRead

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

/-- `a`: done at `head-a`. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- What `c`'s pass carried to `head-c`: its join's input `a@head-a`, which no read of `head-c` found. -/
def carried : List Input := [{ key := "a", head := "head-a" }]

/-- The read of `head-c` that found `a` missing. -/
def lacking : List Input := [{ key := "head:c", head := "head-c" }]

/-- The read of `head-c` that found `a` at `head-a`. -/
def holding : List Input := [{ key := "a", head := "head-a" }, { key := "head:c", head := "head-c" }]

/-- `c`: needs `a`, passed at `head-c`, with the record `inputs` and its pull request in state `pull` at `head-c`. A read
of `head-c`, where `inputs` holds one, compared `a@head-a` (`readCompared`), the inputs `c` needs now. -/
def cTask (inputs : List Input) (pull : String) : Task :=
  { (default : Task) with
    id := "c", line := [implStep], «at» := 1, state := TaskPassed, needs := ["a"],
    passedHead := "head-c", joinedHead := "head-c", joinedInputs := inputs, pullState := pull, pullHead := "head-c",
    readCompared := carried, readComparedKnown := true }

/-- `c`'s implementer's run at place 1, the run its read names. -/
def cRun : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c", entry := 1, given := true }

def withC (inputs : List Input) (pull : String) : State :=
  { (default : State) with attests := true, tasks := [aTask, cTask inputs pull], runs := [cRun] }

/-- The read of `c`'s head the settle asks. -/
def cRead : ReadInputs := { task := "c", attempt := 0, position := 1, entry := 1 }

def mergedOut : State × List Effect := step (withC carried PullRequestMerged) (NewSettle 100)

theorem merged_head_is_read :
    (mergedOut.1.tasks.getD 1 default).state = TaskPassed ∧ (mergedOut.1.tasks.getD 1 default).joinedInputs = carried ∧
    mergedOut.2.map (·.kind) = [EffectReadInputs] ∧ (mergedOut.2.getD 0 default).inputs = cRead := by
  decide +kernel

def lackingOut : State × List Effect := step (withC lacking PullRequestMerged) (NewSettle 100)

/-- The read of `head-c` lacks `a`, and `c`'s pull request merged: `c` stands as on main. The settle leaves it as it
was, neither done nor returned, and asks no read again: a read of `head-c` stands. -/
theorem read_lacking_input_keeps_passed :
    lackingOut.1.tasks.getD 1 default = cTask lacking PullRequestMerged ∧ lackingOut.2 = [] := by
  decide +kernel

def holdingOut : State × List Effect := step (withC holding PullRequestMerged) (NewSettle 100)

theorem read_holding_input_finishes :
    (holdingOut.1.tasks.getD 1 default).state = TaskDone ∧ (holdingOut.1.tasks.getD 1 default).joinedInputs = holding ∧
    holdingOut.2 = [] := by
  decide +kernel

def openOut : State × List Effect := step (withC carried PullRequestOpen) (NewSettle 100)

theorem open_head_unread_is_read :
    (openOut.1.tasks.getD 1 default).state = TaskPassed ∧ openOut.2.map (·.kind) = [EffectReadInputs] ∧
    (openOut.2.getD 0 default).inputs = cRead := by
  decide +kernel

/-- `m` waits for attestation at its implementing place 1, before its merge at place 2: its implementer's row
completed, its pull request merged at `h` into another issue's branch, which its pass records (`passAttested` reads the
pull request's head where the row names no commit), and no read of `h`. `o` is done. -/
def gateMerged : State :=
  { (default : State) with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "h", joinedHead := "h",
        pullState := PullRequestMerged, pullHead := "h", pullMergedIntoIssueBase := true,
        line := [implStep, { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }] },
      { (default : Task) with id := "o", line := [implStep], «at» := 1, state := TaskDone }],
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }],
    runs := [{ (default : Run) with
      task := "m", place := 1, role := Implementer, claim := "impl-m", entry := 1, given := true }] }

def gateOut : State × List Effect := step gateMerged (NewSettle 100)

theorem merge_gate_waits_for_read :
    (gateOut.1.tasks.getD 0 default).«at» = 1 ∧ (gateOut.1.tasks.getD 0 default).state = TaskRunning ∧
    (gateOut.1.tasks.getD 0 default).wait = WaitAttestation ∧ gateOut.2.map (·.kind) = [EffectReadInputs] ∧
    (gateOut.2.getD 0 default).inputs = { task := "m", attempt := 0, position := 1, entry := 1 } := by
  decide +kernel

def returnedOut : State × List Effect := step (withC lacking PullRequestOpen) (NewSettle 100)

/-- What the return's start carries: `c`'s own head as the head that failed, and the input `a@head-a` that head does not
contain, which the start names for `c`'s implementer to merge (main's `lackingInputs`). -/
def cFailed : FailedInput :=
  { (default : FailedInput) with task := "c", place := 1, input := "c", head := "head-c", lacking := carried }

theorem read_lacking_input_returns :
    (returnedOut.1.tasks.getD 1 default).state = TaskRunning ∧ (returnedOut.1.tasks.getD 1 default).«at» = 1 ∧
    (returnedOut.1.tasks.getD 1 default).pass = 1 ∧ (returnedOut.1.tasks.getD 1 default).wait = "" ∧
    returnedOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (returnedOut.2.getD 0 default).owe.task = "c" ∧
    (returnedOut.2.getD 0 default).owe.place = 1 ∧ (returnedOut.2.getD 0 default).owe.movedBack = true ∧
    (returnedOut.2.getD 0 default).owe.failed = cFailed := by
  decide +kernel

/-- `e` needs `c`, passed at `head-e`, whose read found `c@head-c`, the input it compared. -/
def eTask : Task :=
  { (default : Task) with
    id := "e", line := [implStep], «at» := 1, state := TaskPassed, needs := ["c"], passedHead := "head-e",
    joinedHead := "head-e", joinedInputs := [{ key := "c", head := "head-c" }, { key := "head:e", head := "head-e" }],
    pullState := PullRequestOpen, pullHead := "head-e", readCompared := [{ key := "c", head := "head-c" }],
    readComparedKnown := true }

/-- `c` stands as on main (its pull request merged, its head's read lacking `a`), and `e` needs it. -/
def dependent : State :=
  { (default : State) with attests := true, tasks := [aTask, cTask lacking PullRequestMerged, eTask], runs := [cRun] }

def dependentOut : State × List Effect := step dependent (NewSettle 100)

theorem merged_outside_holds_no_dependent :
    dependentOut.1.tasks.getD 1 default = cTask lacking PullRequestMerged ∧
    (dependentOut.1.tasks.getD 2 default).state = TaskDone ∧ dependentOut.2 = [] := by
  decide +kernel

/-- `m` merges, needs `a`, and waits for attestation at the merge's gate, its implementer's row completed, the read of
its head `h`, which compared `a@head-a`, lacking `a`; its pull request is open at `h`. -/
def gateLacking : State :=
  { (default : State) with
    attests := true,
    tasks := [aTask,
      { (default : Task) with
        id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"], passedHead := "h",
        joinedHead := "h", joinedInputs := [{ key := "head:m", head := "h" }], pullState := PullRequestOpen,
        pullHead := "h", readCompared := carried, readComparedKnown := true,
        line := [implStep, { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }] }],
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }],
    runs := [{ (default : Run) with
      task := "m", place := 1, role := Implementer, claim := "impl-m", entry := 1, given := true }] }

def gateLackingOut : State × List Effect := step gateLacking (NewSettle 100)

theorem merge_gate_lacking_returns :
    (gateLackingOut.1.tasks.getD 1 default).state = TaskRunning ∧ (gateLackingOut.1.tasks.getD 1 default).«at» = 1 ∧
    (gateLackingOut.1.tasks.getD 1 default).pass = 1 ∧ (gateLackingOut.1.tasks.getD 1 default).wait = "" ∧
    gateLackingOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (gateLackingOut.2.getD 0 default).owe.failed =
      { (default : FailedInput) with task := "m", place := 1, input := "m", head := "h", lacking := carried } := by
  decide +kernel

/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.merged_head_is_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merged_head_is_read
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.read_lacking_input_keeps_passed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms read_lacking_input_keeps_passed
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.read_holding_input_finishes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms read_holding_input_finishes
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.open_head_unread_is_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms open_head_unread_is_read
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.merge_gate_waits_for_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merge_gate_waits_for_read
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.read_lacking_input_returns' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms read_lacking_input_returns
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.merged_outside_holds_no_dependent' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merged_outside_holds_no_dependent
/--
info: 'ProgressLine.Workflow.Witnesses.OwnHeadRead.merge_gate_lacking_returns' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merge_gate_lacking_returns

end Workflow.Witnesses.OwnHeadRead

end ProgressLine
