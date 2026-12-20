import Cores.Workflow.ProofsBase

/-!
# HeldGroupReport: a late member report into a group held at the attestation gate

The invariant CHECK set for the settle's group clause (2026-12-20 02:59Z, term (1)): a task that stands at a group of
joined steps and waits for its attestation (`WaitAttestation`) holds an empty group record (`groupTaken = []`), since
only `passGroup` and `returnGroup` set such a wait and each clears the record first. The settle after the decision ends
every member's run, but the route's `claimServes` still names that run's generation for the member's claim, so a
member's report sent after the settle reaches the core with `serving` the issue's generation, past rule 3.

- `returnTaken`, the planted fault: `reportTaking`, the copy's `report` before the late member's rule (`lateMember`),
  reads a member's report whatever its task waits for. `a`'s group lint+test (places 2 and 3) decided a return held at
  the gate (`returnGroupAttested`: `a` at its group's first member, waiting for its attestation, its record cleared, the
  members' runs ended); the tester, which attests nothing, sends a changed report of entry 2. The planted copy takes it
  as a member's report: the record holds the tester while `a` still waits for its attestation.
- `returnUnchanged`, the copy: the same report is counted nowhere, its claim told once that it was not, its key
  unspent and no task changed (`Workflow.JoinRules.report_lateMember_unchanged` over every state; the next release
  refuses it `HANDOFF_NO_RUN`, `report_lateMember_refused` under `refuseLateMember`).
- `passUnchanged`, the control of a pass held at the gate, the tester last: counted nowhere as well, the record empty.
-/

namespace Workflow.Faults.HeldGroupReport

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def lintStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "lint", claim := "l" }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, together := true }

/-- `a` decided its group lint+test (places 2 and 3) on a pass; the gate holds it: it stands at the group's last
member, waits for its attestation, its group's record cleared, and the settle ended its members' runs. -/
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
    applied := [{ key := "test-2", report := "{\"test\":2}" }] }

/-- The tester's report of entry 2 sent again after the settle, changed, with a new key, naming the generation of the
run the settle ended, as the route's `claimServes` gives it. -/
def resent : Report :=
  { (default : Report) with
    key := "test-2-again", claim := "t", role := Tester, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", verdict := VerdictPass, summary := "pass, with one more case", body := "{\"test\":3}",
    record := "rec-t3", version := 2, session := "s-t" }

/-- The planted fault: the copy's `report` before the late member's rule, which reads every member's report as its
member's (`reportMember`), whatever its task waits for. -/
def reportTaking (s : State) («at» : Core.Time) (r : Report) : State × List Effect :=
  let m := reportMember s r
  if m.2 == 0 then (reportOn { s, effects := [], «at» } r).out
  else
    let t := s.tasks.getD m.1 default
    let s := { s with tasks := putTask s.tasks m.1 (memberView t m.2) }
    (afterMemberReport (reportOn { s, effects := [], «at», group := some { place := m.2 } } r) m.1 t.«at»).out

def passAfter : State × List Effect := step held (NewReport 210 resent)

/-- The control: a pass held at the gate, the tester last, counts the late report nowhere either: its claim is told
once, no task changes, the record stays empty. -/
theorem passUnchanged :
    grouped heldTask = true ∧ (reportMember held resent).2 = 3 ∧
      passAfter.1.tasks = held.tasks ∧ passAfter.1.applied = held.applied ∧
      passAfter.2.map (fun f => (f.kind, f.tell.claim)) = [(EffectTell, "t")] := by
  decide +kernel

/-- The lint step's report of entry 2 sent again after the settle, changed: lint is the group's first member, before the
place `a` stands at while the gate holds it at the last. -/
def lintResent : Report :=
  { resent with key := "lint-2-again", claim := "l", role := "lint", record := "rec-l3", session := "s-l" }

def lintAfter : State × List Effect := step held (NewReport 210 lintResent)

/-- An earlier member's late report is read as that member's too while the gate holds `a` at its group's last member
(`groupMember` reads the whole group while the task waits): counted nowhere, its claim told once, no task changed. -/
theorem earlierUnchanged :
    (reportMember held lintResent).2 = 2 ∧
      lintAfter.1.tasks = held.tasks ∧ lintAfter.1.applied = held.applied ∧
      lintAfter.2.map (fun f => (f.kind, f.tell.claim)) = [(EffectTell, "l")] := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldGroupReport.earlierUnchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms earlierUnchanged

/-- The return held at the gate: lint (attesting) then the tester (attesting nothing), `a` at the first member. -/
def returnHeld : State :=
  { held with
    tasks := [{ heldTask with
      line := [implStep, { lintStep with attests := true }, { testStep with attests := false }], «at» := 2 }] }

/-- The planted fault takes the late report: the group's record holds the tester while `a` waits for its
attestation. -/
theorem returnTaken :
    grouped (returnHeld.tasks.getD 0 default) = true ∧
      (returnHeld.tasks.getD 0 default).wait = WaitAttestation ∧
      (returnHeld.tasks.getD 0 default).groupTaken = [] ∧
      (reportMember returnHeld resent).2 = 3 ∧
      ((reportTaking returnHeld 210 resent).1.tasks.getD 0 default).wait = WaitAttestation ∧
      ((reportTaking returnHeld 210 resent).1.tasks.getD 0 default).groupTaken = [3] := by
  decide +kernel

def returnAfter : State × List Effect := step returnHeld (NewReport 210 resent)

/-- The copy counts the late report nowhere: its claim is told once that it was not, its key unspent, no task
changed, so the group's record stays empty while `a` waits for its attestation. -/
theorem returnUnchanged :
    returnAfter.2.map (fun f => (f.kind, f.tell.claim)) = [(EffectTell, "t")] ∧
      returnAfter.1.tasks = returnHeld.tasks ∧ returnAfter.1.applied = returnHeld.applied := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldGroupReport.passUnchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passUnchanged

/-- info: 'Workflow.Faults.HeldGroupReport.returnTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnTaken

/-- info: 'Workflow.Faults.HeldGroupReport.returnUnchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnUnchanged

/-- The control of `lateNotSpent`: `a` stands at its group's first member, waiting for nothing, on a line that
attests nothing (so the tester's pass needs no read), the tester's run of entry 2 open: the tester is a standing
member. -/
def standing : State :=
  { held with
    tasks := [{ heldTask with line := [implStep, lintStep, { testStep with attests := false }], «at» := 2, wait := "" }],
    openRuns := [{ (default : OpenRun) with
                   task := "a", place := 3, role := Tester, claim := "t", entry := 2, generation := 3 }] }

def standingAfter : State × List Effect := step standing (NewReport 210 resent)

/-- A late member's report spends no key: while the gate holds `a`, the tester's report sent again is counted nowhere
(`lateMember`) and `applied` stays as it was. Rule 17 does not take it at the input either (`Taken` is false here), so
it is no counterexample to the old `OpenOnce` applied clause; `TakenRead`'s late conjunct (`LateMember → LateRead`)
keeps such a report out of the clause. The control: the same report while `a` stands at its group, on a line that
attests nothing, is the member's own, and spends its key. -/
theorem lateNotSpent :
    ¬ Taken held resent ∧ passAfter.1.applied = held.applied ∧
      standingAfter.1.applied.any (·.key == "test-2-again") = true := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldGroupReport.lateNotSpent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lateNotSpent

end Workflow.Faults.HeldGroupReport
