import Cores.Workflow.GateUnreadRules

/-!
# The sheet's `GateUnreadable` state has a next move (LEGION, 2026-12-18 08:34Z, #10082)

ProgressProof's exclusion `GateUnreadable` (the sheet `progress-open-exclusions-2026-12-18`, item 3). Its state and
fact are `ProgressCloseCx.lean` at `infra-6532/progress` 248b4b43 (`unreadMerge`, `testerRow`, `readableGate`,
`unreadableGate`, lines 597-608), ported here as they are there. The plan attests. Its one task `m` has the line [a test
that attests nothing, the merge]: it merges and implements nothing. It runs at place 1, its test, whose tester row is
completed with a pass, and waits for attestation at its merge's gate; it needs nothing; its joined head is empty and no
read of its own head stands. In generation 3 (`readableGate`) the run of its test, entry 1, stands, so its read is due
(M4). The fact is the carried re-admission into generation 4 (`EngineWrite.readmit`, `fact_gateUnreadable`): it keeps
`m`'s place, state and wait, and the generation holds no run (`unreadableGate`).

The close of a fact is the core's `Settle`, the engine's acts, the starts the settle handed given, then `AgentAvailable`
at the issue's generation (`HeldRelease.closeFact`); with no engine acts and no hand-off it is `closeOf` here.

`m` passed its test at no commit, so it has no head of its own: the gate asks no read of it and opens on its join and
attestation alone (`mergeAttested`, LEGION 2026-12-20 18:32Z), and a read of its empty head is no move (M4 bound,
LEGION 20:40Z).

- `close_moves_on`: the close of `unreadableGate` at 300 opens `m`'s gate and moves `m` to its merge, place 2,
  running, waiting for nothing: the `Settle` owes its merger, opens the run, tells the move and ends the test's step.
  So `m` has a next move. Before the decision the close left the state as it was (the sheet's `unreadableGate_close`);
  `Faults/GateAttesterUnreadWaits.lean` plants that pass.
- `readable_close_moves_on`, the control: in generation 3, where the run of `m`'s test stands, `m` is not in the
  rejoin's case, and the close moves it to its merge the same way, asking no read of its empty head.
-/

namespace Workflow.Witnesses.GateUnreadable

open Workflow Workflow.SettleAttest Workflow.GateUnreadRules

/-- A test that attests nothing. -/
def testPlain : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- The merge task `m` implements nothing; it waits at its merge's gate at its test, place 1, whose row passed; it
needs nothing, no read of its own head stands. -/
def unreadMerge : Task :=
  { (default : Task) with
    id := "m", line := [testPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation }

def testerRow : Row :=
  { (default : Row) with task := "m", place := 1, role := Tester, completed := 5, verdict := VerdictPass }

/-- Generation 3: the run of `m`'s test, entry 1, stands in the generation's runs. -/
def readableGate : State :=
  { (default : State) with
    attests := true, generation := 3, tasks := [unreadMerge], runningAgentsKnown := true, rows := [testerRow],
    runs := [{ (default : Run) with task := "m", place := 1, role := Tester, claim := "t", entry := 1, given := true,
                                    phase := Testing }] }

/-- Generation 4, after the carried re-admission: no run of the generation stands. -/
def unreadableGate : State := { readableGate with generation := 4, runs := [] }

/-- The close of a fact with no engine acts: the `Settle`, then `AgentAvailable` at the generation the `Settle` left. -/
def closeOf (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

def settleOut : State × List Effect := step unreadableGate (NewSettle 300)

/-- **The sheet's state has a next move.** The close of `unreadableGate` moves `m` to its merge (it is in the decided
case, `UnreadGateAttesterCase`, but passed at no commit, so its gate opens): `m` runs at place 2 waiting for nothing,
and the `Settle` owes the merger, opens the run, tells the move and ends the test's step. -/
theorem close_moves_on :
    UnreadGateAttesterCase unreadableGate unreadMerge ∧
    ((closeOf unreadableGate 300).tasks.getD 0 default).«at» = 2 ∧
    ((closeOf unreadableGate 300).tasks.getD 0 default).state = TaskRunning ∧
    ((closeOf unreadableGate 300).tasks.getD 0 default).wait = "" ∧
    settleOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] := by
  decide +kernel

def readableOut : State × List Effect := step readableGate (NewSettle 300)

/-- The control: in generation 3, where the run of `m`'s test stands, `m` is not in the rejoin's case, and the close
moves it to its merge the same way, asking no read of its empty head. -/
theorem readable_close_moves_on :
    ¬ UnreadGateAttesterCase readableGate unreadMerge ∧
    ((closeOf readableGate 300).tasks.getD 0 default).«at» = 2 ∧
    ((closeOf readableGate 300).tasks.getD 0 default).wait = "" ∧
    readableOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GateUnreadable.close_moves_on' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_moves_on
/--
info: 'Workflow.Witnesses.GateUnreadable.readable_close_moves_on' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readable_close_moves_on

end Workflow.Witnesses.GateUnreadable
