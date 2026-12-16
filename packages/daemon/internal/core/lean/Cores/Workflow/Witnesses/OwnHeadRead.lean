import Cores.Workflow.Step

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
head it read (`attestationJoined` in `workflow/attestation.go`, `daemon/outbox_task_attestations.go:103`).

- `merged_head_is_read`: `c`'s pull request merged at `head-c`, no read of `head-c`: `c` stays passed, and the read of
  `head-c` is asked.
- `read_lacking_input_keeps_passed`: the read of `head-c` found `a` missing: `c` stays passed, and its read is asked
  again.
- `read_holding_input_finishes`: the read found `a` at `head-a`: `c` is done, and no read is asked.
- `open_head_unread_is_read`: the control, `c`'s pull request open at `head-c`, no read: as in the first case.
- `merge_gate_waits_for_read`: `m` waits for attestation at its implementing place, before its merge, its pull request
  merged at `h`, no read of `h`, and the issue's other task done: the merge's gate stays shut, `m` still waits at
  place 1 with its step not ended, and the read of `h` is asked.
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

/-- `c`: needs `a`, passed at `head-c`, with the record `inputs` and its pull request in state `pull` at `head-c`. -/
def cTask (inputs : List Input) (pull : String) : Task :=
  { (default : Task) with
    id := "c", line := [implStep], «at» := 1, state := TaskPassed, needs := ["a"],
    passedHead := "head-c", joinedHead := "head-c", joinedInputs := inputs, pullState := pull, pullHead := "head-c" }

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

theorem read_lacking_input_keeps_passed :
    (lackingOut.1.tasks.getD 1 default).state = TaskPassed ∧ (lackingOut.1.tasks.getD 1 default).joinedInputs = lacking ∧
    lackingOut.2.map (·.kind) = [EffectReadInputs] ∧ (lackingOut.2.getD 0 default).inputs = cRead := by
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
completed, its pull request merged at `h`, which its pass records (`passAttested` reads the pull request's head where
the row names no commit), and no read of `h`. `o` is done. -/
def gateMerged : State :=
  { (default : State) with
    attests := true,
    tasks := [
      { (default : Task) with
        id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "h", joinedHead := "h",
        pullState := PullRequestMerged, pullHead := "h",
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

/-- info: 'Workflow.Witnesses.OwnHeadRead.merged_head_is_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_head_is_read
/--
info: 'Workflow.Witnesses.OwnHeadRead.read_lacking_input_keeps_passed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms read_lacking_input_keeps_passed
/--
info: 'Workflow.Witnesses.OwnHeadRead.read_holding_input_finishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms read_holding_input_finishes
/--
info: 'Workflow.Witnesses.OwnHeadRead.open_head_unread_is_read' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms open_head_unread_is_read
/--
info: 'Workflow.Witnesses.OwnHeadRead.merge_gate_waits_for_read' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merge_gate_waits_for_read

end Workflow.Witnesses.OwnHeadRead
