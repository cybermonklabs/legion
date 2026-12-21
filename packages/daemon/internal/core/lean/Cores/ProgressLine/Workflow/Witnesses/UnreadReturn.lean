import Cores.ProgressLine.Workflow.Witnesses.OwnHeadRead

namespace ProgressLine
open _root_.Workflow

/-!
# The table of a task the settle cannot read (LEGION, 2026-12-17 06:33Z and 08:05Z)

LEGION's decisions of 2026-12-17 (INFRA-3570, after cybermonklabs/legion#9982): a passed task that cannot be read
because its place has no run in the current generation returns to its implementation step through the ordinary start,
as a passed task whose own-head read lacks an input does (06:33Z); so does a task that merges, waiting for attestation
at its merge's gate, its own pull request not merged to main (08:05Z); and such a passed task that implements nothing
is rejoined through `rejoinAttester`, a new join, its own step running again (08:05Z). Each case is read on the copy's
step at a `Settle`.

The fixture is #9982's (`Witnesses/OwnHeadRead.lean`): a plan that attests; `a` implements and is done at `head-a`; `c`
implements, needs `a`, and passed at `head-c`, its pass carrying `a@head-a` to `head-c`. A re-admission that carries
the plan copies `c` with its place and joined head into a new generation, which holds no run of `c` (`noRun`).

- `no_run_returns`: `c`'s pull request open, no read of `head-c`, no run of `c`: the settle returns `c` to its
  implementation step, running, its count of returns raised, its start owed carrying `head-c` as the head that failed,
  marked as having no run in this generation (`unread`, main's start words at 22fa0ba1). Before the decision the settle
  left the state as it was (`Faults/UnreadWaits.lean`).
- `run_complete_read_finishes`: a run of `c` in the current generation and a read of `head-c` that found `a`: `c` is
  done and nothing is emitted, as before the decision.
- `merged_no_run_stands`: `c`'s pull request merged to main, no read, no run: `c` stands as on main, neither returned
  nor done, and nothing is emitted (LEGION's decision of 2026-12-16 22:42Z).
- `no_run_input_running_waits`: as `no_run_returns`, but `a` runs: `c`'s read is not yet due (its needs are not done), so
  the settle leaves `c` as it was, as before the decision; it returns once `a` is done.
- `gate_no_run_returns` (08:05Z): `m` merges, needs `a`, waits for attestation at its merge's gate, its pull request
  open at `h`, no read of `h` and no run of `m`: the gate stays shut and the settle returns `m` to its implementation
  step, its start owed carrying `h`, marked as having no run. Before the decision it waited there forever
  (`Faults/GateUnreadWaits.lean`).
- `gate_run_unread_is_read`: the same with `m`'s run in the current generation: the read of `h` is asked and `m` waits
  at the gate, as before the decision.
- `attester_no_run_rejoins` (08:05Z): `t` implements nothing, attests at its one place, needs `a`, passed at `head-t`
  with no read of `head-t` and no run of `t`: the settle rejoins `t`: running at its attesting place, waiting for its
  join, its Pass and JoinAttempt raised, and its join asked. Before the decision it waited forever
  (`Faults/AttesterUnreadWaits.lean`).
- `attester_run_is_read`: the same with `t`'s run in the current generation: the read of `head-t` is asked and `t`
  stays passed, as before the decision.
-/

namespace Workflow.Witnesses.UnreadReturn

open Workflow _root_.ProgressLine.Workflow.Witnesses.OwnHeadRead

/-- #9982's state, `c`'s pull request in state `pull`, carried into a generation that holds no run of `c`. -/
def noRun (pull : String) : State := { withC carried pull with runs := [] }

/-- What the return of a task no read can serve carries: `c`'s passed head, and that its step has no run in this
generation. -/
def cUnreadFailed : FailedInput :=
  { (default : FailedInput) with task := "c", place := 1, input := "c", head := "head-c", unread := true }

def noRunOut : State × List Effect := step (noRun PullRequestOpen) (NewSettle 100)

theorem no_run_returns :
    (noRunOut.1.tasks.getD 1 default).state = TaskRunning ∧ (noRunOut.1.tasks.getD 1 default).«at» = 1 ∧
    (noRunOut.1.tasks.getD 1 default).pass = 1 ∧ (noRunOut.1.tasks.getD 1 default).wait = "" ∧
    noRunOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (noRunOut.2.getD 0 default).owe.task = "c" ∧
    (noRunOut.2.getD 0 default).owe.place = 1 ∧ (noRunOut.2.getD 0 default).owe.movedBack = true ∧
    (noRunOut.2.getD 0 default).owe.failed = cUnreadFailed := by
  decide +kernel

def completeOut : State × List Effect := step (withC holding PullRequestOpen) (NewSettle 100)

theorem run_complete_read_finishes :
    (completeOut.1.tasks.getD 1 default).state = TaskDone ∧
    (completeOut.1.tasks.getD 1 default).joinedInputs = holding ∧ completeOut.2 = [] := by
  decide +kernel

def mergedNoRunOut : State × List Effect := step (noRun PullRequestMerged) (NewSettle 100)

theorem merged_no_run_stands :
    mergedNoRunOut.1.tasks.getD 1 default = cTask carried PullRequestMerged ∧ mergedNoRunOut.2 = [] := by
  decide +kernel

/-- `noRun` with `a` running at its place: `c`'s needs are not done. -/
def inputRunning : State :=
  { noRun PullRequestOpen with tasks := [{ aTask with state := TaskRunning }, cTask carried PullRequestOpen] }

def inputRunningOut : State × List Effect := step inputRunning (NewSettle 100)

theorem no_run_input_running_waits :
    inputRunningOut.1.tasks.getD 1 default = cTask carried PullRequestOpen ∧ inputRunningOut.2 = [] := by
  decide +kernel

/-- `m` at the merge's gate as `gateLacking` has it (merges, needs `a`, its pull request open at `h`, its implementer's
row completed), with no read of `h` and no run of `m` in the generation. -/
def gateNoRun : State :=
  { gateLacking with tasks := [aTask, { gateLacking.tasks.getD 1 default with joinedInputs := [] }], runs := [] }

def gateNoRunOut : State × List Effect := step gateNoRun (NewSettle 100)

theorem gate_no_run_returns :
    (gateNoRunOut.1.tasks.getD 1 default).state = TaskRunning ∧ (gateNoRunOut.1.tasks.getD 1 default).«at» = 1 ∧
    (gateNoRunOut.1.tasks.getD 1 default).pass = 1 ∧ (gateNoRunOut.1.tasks.getD 1 default).wait = "" ∧
    gateNoRunOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (gateNoRunOut.2.getD 0 default).owe.task = "m" ∧
    (gateNoRunOut.2.getD 0 default).owe.movedBack = true ∧
    (gateNoRunOut.2.getD 0 default).owe.failed =
      { (default : FailedInput) with task := "m", place := 1, input := "m", head := "h", unread := true } := by
  decide +kernel

def gateRunOut : State × List Effect := step { gateNoRun with runs := gateLacking.runs } (NewSettle 100)

theorem gate_run_unread_is_read :
    (gateRunOut.1.tasks.getD 1 default).state = TaskRunning ∧ (gateRunOut.1.tasks.getD 1 default).«at» = 1 ∧
    (gateRunOut.1.tasks.getD 1 default).wait = WaitAttestation ∧ gateRunOut.2.map (·.kind) = [EffectReadInputs] ∧
    (gateRunOut.2.getD 0 default).inputs = { task := "m", attempt := 0, position := 1, entry := 1 } := by
  decide +kernel

/-- A testing step that attests its task's inputs. -/
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", attests := true }

/-- `t`: implements nothing, attests at its one place, needs `a`, passed at `head-t` with its join's input `a@head-a`
and no read of `head-t`. -/
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "head-t",
    joinedHead := "head-t", joinedInputs := carried }

/-- `t`'s tester's run at place 1. -/
def tRun : Run :=
  { (default : Run) with task := "t", place := 1, role := Tester, claim := "tester-t", entry := 1, given := true }

/-- `t`'s tester's pass of `a` at `head-a`, read at `head-t`: the evidence its pass wrote. Without it, `t`'s own evidence
for `a` would be stale (missing) and the settle would rejoin `t` for that, wherever a run of `t` stands
(`ownEvidenceStale`, LEGION 2026-12-18 07:39Z). -/
def tPass : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "t", position := 1, sourceHead := "head-a", readHead := "head-t", verdict := VerdictPass }

/-- `a` done and `t` passed, carried into a generation that holds no run of `t`. -/
def attesterNoRun : State := { (default : State) with attests := true, tasks := [aTask, tTask], evidence := [tPass] }

def attesterNoRunOut : State × List Effect := step attesterNoRun (NewSettle 100)

theorem attester_no_run_rejoins :
    attesterNoRunOut.1.tasks.getD 1 default =
      { tTask with state := TaskRunning, wait := WaitJoin, pass := 1, joinAttempt := 1 } ∧
    attesterNoRunOut.2.map (·.kind) = [EffectJoin] ∧ (attesterNoRunOut.2.getD 0 default).join.task = "t" ∧
    (attesterNoRunOut.2.getD 0 default).join.attempt = 1 ∧ (attesterNoRunOut.2.getD 0 default).join.place = 1 := by
  decide +kernel

def attesterRunOut : State × List Effect := step { attesterNoRun with runs := [tRun] } (NewSettle 100)

theorem attester_run_is_read :
    attesterRunOut.1.tasks.getD 1 default = tTask ∧ attesterRunOut.2.map (·.kind) = [EffectReadInputs] ∧
    (attesterRunOut.2.getD 0 default).inputs = { task := "t", attempt := 0, position := 1, entry := 1 } := by
  decide +kernel

/-- info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.no_run_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_run_returns
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.run_complete_read_finishes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms run_complete_read_finishes
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.merged_no_run_stands' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merged_no_run_stands
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.no_run_input_running_waits' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_run_input_running_waits
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.gate_no_run_returns' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms gate_no_run_returns
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.gate_run_unread_is_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms gate_run_unread_is_read
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.attester_no_run_rejoins' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms attester_no_run_rejoins
/--
info: 'ProgressLine.Workflow.Witnesses.UnreadReturn.attester_run_is_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms attester_run_is_read

end Workflow.Witnesses.UnreadReturn

end ProgressLine
