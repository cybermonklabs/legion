import Cores.Workflow.Witnesses.MergedGate

/-!
# The table of main's merged #9982 (22fa0ba1): the rules the copy did not hold

cybermonklabs/legion#9982 merged to main as 22fa0ba1 ("fix(daemon): finish an attested task only on inputs its own
head's read found"). A read-only comparison of its 17 rules with the copy found three not held and four partly held
(`local/9982-final-check.md`). Each case here is read on the copy's step, and names the rule of main it shows, at its
file and line of 22fa0ba1 (paths under `packages/daemon/internal/`). This file holds row 7b, the one rule of #9982 that
the cutover carries (LEGION, 2026-12-18 15:39Z); the other rows follow it. The fixture is `Witnesses/MergedGate.lean`'s:
a plan that attests; `a` implements and is done at `head-a`; `m` implements, needs `a`, merges, and waits for
attestation at its implementing place 1, before its merge at place 2.

Row 7b, no read at a merged gate (`workflow/attestation.go:867-871`, read through `onMain`):

- `merged_gate_asks_no_read`: `m`'s own pull request merged to main, no read of `h`, and another task `o` runs, so the
  gate stays shut: no read of `h` is asked. The copy before asked it (`Faults/MergedGateReads.lean`).
- `open_gate_asks_read`, the control: `m`'s pull request open: the read of `h` is asked.
-/

namespace Workflow.Witnesses.Main9982

open Workflow Workflow.Witnesses.OwnHeadRead Workflow.Witnesses.MergedGate

/-! ## Row 7b -/

/-- `o` implements and runs, so it keeps the merge's gate shut. -/
def oRunning : Task := { (default : Task) with id := "o", line := [implStep], «at» := 1, state := TaskRunning }

/-- `m` at its merge's gate with no read of `h`, its own pull request in state `pull`, while `o` runs. -/
def shutGate (pull : String) : State :=
  let s := atGate [] pull false (mPull pull false)
  { s with tasks := s.tasks ++ [oRunning] }

def mergedShutOut : State × List Effect := step (shutGate PullRequestMerged) (NewSettle 100)

theorem merged_gate_asks_no_read :
    mergedShutOut.1.tasks.getD 1 default = mTask [] PullRequestMerged false ∧ mergedShutOut.2 = [] := by
  decide +kernel

def openShutOut : State × List Effect := step (shutGate PullRequestOpen) (NewSettle 100)

theorem open_gate_asks_read :
    openShutOut.1.tasks.getD 1 default = mTask [] PullRequestOpen false ∧
    openShutOut.2.map (·.kind) = [EffectReadInputs] ∧
    (openShutOut.2.getD 0 default).inputs = { task := "m", attempt := 0, position := 1, entry := 1 } := by
  decide +kernel

/-- info: 'Workflow.Witnesses.Main9982.merged_gate_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_gate_asks_no_read
/-- info: 'Workflow.Witnesses.Main9982.open_gate_asks_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_gate_asks_read

end Workflow.Witnesses.Main9982
