import Cores.Workflow.SignOffEvent
import Cores.Workflow.C5

/-!
# The accepted place: the table cases (INFRA-6532 S4)

Kernel-checked cases of `Owe.accepted` (LEGION, 2026-12-18 00:59Z and 01:16Z), each one the Go note for the
CoreDeletions worker lists. A sign-off's move names the place of the step the owner accepted on the start it owes or
holds; every other owe names 0, the start of an `AwaitAgent` and the start owed when a held start's agent is free
among them, though the input's start names another place.

1. `signOff_settle`: the sign-off pass of a `Settle`, on the default line: the retro's `owe_task` names place 2.
2. `signOff_event`: the `sign_off` event of the same task, naming `h1`, the head its acceptance passes (the review's
   commit): the same `owe_task`, naming place 2.
3. `signOff_busy`: the sign-off where the retro's agent is busy: the `await_agent` that holds the start names place 2,
   and the held start the state keeps names 0.
4. `attest_names`: an attesting plan's move out of the acceptance: the retro's `owe_task` names place 2.
5. `attest_first_place`: an attesting plan's move out of an acceptance at place 1, which accepts no step: 0.
6. `awaitAgent_zero`: an `AwaitAgent` whose start names place 7: the `await_agent` it holds and the `owe_task` it owes
   at once name 0.
7. `agentAvailable_zero`: a held start that names place 7, started once its agent is free: its `owe_task` names 0.
-/

namespace Workflow

namespace AcceptedPlaceCases

open SignOffRules

/-- 1. The sign-off pass of a `Settle` owes the retro's start naming the reviewer's place, 2. -/
theorem signOff_settle :
    ((step signedState (NewSettle 300)).2.map (·.kind)).take 1 = [EffectOweTask] ∧
    ((step signedState (NewSettle 300)).2.getD 0 default).owe.place = 4 ∧
    ((step signedState (NewSettle 300)).2.getD 0 default).owe.accepted = 2 := by
  decide +kernel

/-- `signedState` before the sign-off: the acceptance's row not yet completed. -/
def unsignedState : State := { signedState with rows := [reviewRow] }

/-- 2. The `sign_off` event, naming `h1`, the commit of the review the acceptance accepts, moves the same task with the
same start. -/
theorem signOff_event :
    ((step unsignedState (NewSignOff 200 "a" "h1")).2.getD 0 default).kind = EffectOweTask ∧
    ((step unsignedState (NewSignOff 200 "a" "h1")).2.getD 0 default).owe.place = 4 ∧
    ((step unsignedState (NewSignOff 200 "a" "h1")).2.getD 0 default).owe.accepted = 2 := by
  decide +kernel

/-- `signedState` with another task's claim running as the retro's agent `i`, as the record's snapshot holds it. -/
def busySigned : State :=
  { signedState with
    runningAgentsKnown := true,
    runningAgents := [{ task := "z", place := 1, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- 3. Where the retro's agent is busy, the `await_agent` that holds the start names place 2; the held start the
state keeps names 0. -/
theorem signOff_busy :
    ((step busySigned (NewSettle 300)).2.getD 0 default).kind = EffectAwaitAgent ∧
    ((step busySigned (NewSettle 300)).2.getD 0 default).owe.place = 4 ∧
    ((step busySigned (NewSettle 300)).2.getD 0 default).owe.accepted = 2 ∧
    ((step busySigned (NewSettle 300)).1.agentWaiters.getD 0 default).start.accepted = 0 := by
  decide +kernel

/-- `signedState` on an attesting plan, the task waiting for attestation at its acceptance, on a line with no merge. -/
def attesting : State :=
  { signedState with
    attests := true,
    tasks := [{ (default : Task) with
                id := "a", «at» := 3, state := TaskRunning, wait := WaitAttestation, line := defaultLine.take 4 }] }

/-- 4. The attestation settle's move out of the acceptance names place 2. -/
theorem attest_names :
    ((step attesting (NewSettle 300)).2.getD 0 default).kind = EffectOweTask ∧
    ((step attesting (NewSettle 300)).2.getD 0 default).owe.place = 4 ∧
    ((step attesting (NewSettle 300)).2.getD 0 default).owe.accepted = 2 := by
  decide +kernel

/-- An attesting plan whose line starts with the owner's acceptance, its row completed, then the retro. -/
def firstPlace : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 1, owner := ownerClaim, attests := true,
    tasks := [{ (default : Task) with
                id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation,
                line := [fixStep Accepting Architect ownerClaim false true, fixStep Retro Implementer "i"] }],
    rows := [{ (default : Row) with task := "a", place := 1, role := Architect, completed := 200 }] }

/-- 5. A move out of an acceptance at place 1, which accepts no step, names 0. -/
theorem attest_first_place :
    ((step firstPlace (NewSettle 300)).2.getD 0 default).kind = EffectOweTask ∧
    ((step firstPlace (NewSettle 300)).2.getD 0 default).owe.place = 2 ∧
    ((step firstPlace (NewSettle 300)).2.getD 0 default).owe.accepted = 0 := by
  decide +kernel

/-- `implStart` naming place 7. -/
def namedStart : Owe := { C5Witness.implStart with accepted := 7 }

/-- 6. An `AwaitAgent`'s start names 0, whether the agent is busy (`await_agent`) or free (`owe_task`). -/
theorem awaitAgent_zero :
    ((step C5Witness.busyAt2 (NewAwaitAgent 300 namedStart)).2.getD 0 default).kind = EffectAwaitAgent ∧
    ((step C5Witness.busyAt2 (NewAwaitAgent 300 namedStart)).2.getD 0 default).owe.accepted = 0 ∧
    ((step (C5Witness.at_ 2) (NewAwaitAgent 300 namedStart)).2.getD 0 default).kind = EffectOweTask ∧
    ((step (C5Witness.at_ 2) (NewAwaitAgent 300 namedStart)).2.getD 0 default).owe.accepted = 0 := by
  decide +kernel

/-- `freed` with its held start naming place 7. -/
def freedNamed : State :=
  { C5Witness.freed with
    agentWaiters := C5Witness.freed.agentWaiters.map fun w => { w with start := { w.start with accepted := 7 } } }

/-- 7. A held start that names place 7, started once its agent is free, owes a start naming 0. -/
theorem agentAvailable_zero :
    (freedNamed.agentWaiters.getD 0 default).start.accepted = 7 ∧
    ((step freedNamed C5Witness.startPoint).2.filter (·.kind == EffectOweTask)).map (·.owe.accepted) = [0] := by
  decide +kernel

/-- info: 'Workflow.AcceptedPlaceCases.signOff_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_settle
/-- info: 'Workflow.AcceptedPlaceCases.signOff_event' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_event
/-- info: 'Workflow.AcceptedPlaceCases.signOff_busy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_busy
/-- info: 'Workflow.AcceptedPlaceCases.attest_names' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attest_names
/-- info: 'Workflow.AcceptedPlaceCases.attest_first_place' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attest_first_place
/-- info: 'Workflow.AcceptedPlaceCases.awaitAgent_zero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_zero
/-- info: 'Workflow.AcceptedPlaceCases.agentAvailable_zero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentAvailable_zero

end AcceptedPlaceCases

end Workflow
