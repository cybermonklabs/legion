import Cores.Workflow.Step

/-!
# HeldGroupReport: a group's record grows while its task waits at the attestation gate

The invariant CHECK set for the settle's group clause (2026-12-20 02:59Z, term (1)): a task that stands at a group of
joined steps and waits for its attestation (`WaitAttestation`) holds an empty group record (`groupTaken = []`), since
only `passGroup` and `returnGroup` set such a wait and each clears the record first. This file asks whether one step
keeps it, on the copy, from a state the decision step leaves before the fact's settle ends its members' runs.

- `returnTaken`, the witness: `a`'s group lint+test (places 2 and 3) decided a return held at the gate
  (`returnGroupAttested`: `a` at its group's first member, waiting for its attestation, its record cleared); the tester,
  which attests nothing, sends its report of entry 2 again before the settle. The copy takes it as a member's report:
  the record holds the tester, and `a` still waits for its attestation. The same step also owes a start of the lint
  member (`settleGroup`'s `startWaitingMembers`), to a task that waits at the gate.
- `passRefused`, the control: where the held member attests inputs (a pass held at the merge's gate, the tester last),
  the same report is refused (`ATTESTATION_WAITING`) and the record stays empty.

So term (1) is not kept by every step. It holds at fact boundaries: the fact's settle runs in the fact's own
transaction (Go's `workflowcore.Events.Settle`) and ends the members' runs, so no report comes between the decision and
the settle, and a member's report sent after it serves no run (`HANDOFF_NO_RUN`).
-/

namespace Workflow.Faults.HeldGroupReport

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def lintStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "lint", claim := "l" }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, together := true }

/-- `a` decided its group lint+test (places 2 and 3) on a pass; the gate holds it: it stands at the group's last
member, waits for its attestation, its group's record cleared. The settle has not run: the tester's run is still open. -/
def heldTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep, lintStep, testStep], «at» := 3, state := TaskRunning, pass := 1, passedHead := "h1",
    joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true,
    wait := WaitAttestation }

def held : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [heldTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := "lint", claim := "l", entry := 2, given := true },
             { (default : Run) with task := "a", place := 3, role := Tester, claim := "t", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := "lint", entry := 2 }, { role := Tester, entry := 2 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 3, role := Tester, claim := "t", entry := 2 }] }

/-- The tester's report of entry 2 sent again, with a new key. -/
def resent : Report :=
  { (default : Report) with
    key := "test-2-again", claim := "t", role := Tester, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", verdict := VerdictPass, summary := "pass", body := "{\"test\":2}",
    record := "rec-t2", version := 1, session := "s-t" }

def passAfter : State × List Effect := step held (NewReport 210 resent)

/-- The control: the held member attests inputs, so the report is refused before the group can take it. -/
theorem passRefused :
    grouped heldTask = true ∧ (reportMember held resent).2 = 3 ∧
      (passAfter.1.tasks.getD 0 default).wait = WaitAttestation ∧
      (passAfter.1.tasks.getD 0 default).groupTaken = [] ∧
      passAfter.2.map (·.refuse.code) = ["ATTESTATION_WAITING"] := by
  decide +kernel

/-- The return held at the gate: lint (attesting) then the tester (attesting nothing), `a` at the first member. -/
def returnHeld : State :=
  { held with
    tasks := [{ heldTask with
      line := [implStep, { lintStep with attests := true }, { testStep with attests := false }], «at» := 2 }] }

def returnAfter : State × List Effect := step returnHeld (NewReport 210 resent)

/-- The witness: from a state that keeps term (1), one report makes the group's record hold the tester while `a` waits
for its attestation, and owes a start of the lint member. -/
theorem returnTaken :
    grouped (returnHeld.tasks.getD 0 default) = true ∧
      (returnHeld.tasks.getD 0 default).wait = WaitAttestation ∧
      (returnHeld.tasks.getD 0 default).groupTaken = [] ∧
      (reportMember returnHeld resent).2 = 3 ∧
      (returnAfter.1.tasks.getD 0 default).wait = WaitAttestation ∧
      (returnAfter.1.tasks.getD 0 default).groupTaken = [3] ∧
      returnAfter.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
      returnAfter.2.map (·.owe.place) = [2, 0] := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldGroupReport.passRefused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passRefused

/-- info: 'Workflow.Faults.HeldGroupReport.returnTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnTaken

end Workflow.Faults.HeldGroupReport
