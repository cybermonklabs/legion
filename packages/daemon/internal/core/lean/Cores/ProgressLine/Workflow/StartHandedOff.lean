import Cores.ProgressLine.Workflow.AwaitAgentRepeat

namespace ProgressLine
open _root_.Workflow

/-!
# The four cases of a start handed to the core

S2 of the one-decider plan (INFRA-3570): the engine hands the core every start it makes, busy or free, and the core
decides. The four cases the plan's Tests line names, each on the copy's own `step`, kernel-checked:

- a free hand-off starts at once (`free_starts`): `owe_task` with `FromAgentWait`, its step obligation, no wait;
- a busy one waits (`busy_waits`): `await_agent` with its start obligation, the waiter kept, the task's Wait "agent";
- the same hand-off twice opens one wait (`busy_twice_opens_one_wait`);
- an owed start is not checked again (`owed_not_checked_again`): the same free hand-off twice owes one start.

The fixtures carry the record's running-agent snapshot (`RunningAgentsKnown`), as the adapter's loader always does
(`corerun/workflowcore/load.go:99-107`), so the busy read is the production one.
-/

namespace Workflow

namespace StartHandedOff

open _root_.ProgressLine.Workflow.Witness

/-- The start the engine hands the core: task `a`'s implementer step at place 2, on claim `i`. -/
def handed : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 2, phase := Implementing }

def handOff : Event := NewAwaitAgent 300 handed

/-- Task `a` running at its implementer step, with no claim of its agent at work. -/
def free : State := { Witness.at_ 2 with runningAgentsKnown := true }

/-- The same, with another task's claim running under the same agent (`i`). -/
def busy : State :=
  { free with runningAgents := [{ task := "z", place := 1, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- Task `a`'s own open run at place 2 is stored under an agent-named claim (`legacy`), as a run admitted before
the upgrade that moved a cross-role step onto its own role's claim keeps it, while `a`'s line now names the claim
`i`; task `z` runs under `legacy`. The start of `a` runs as `legacy`, so that agent is busy. -/
def storedClaim : State :=
  { free with runningAgents :=
      [{ task := "a", place := 2, agent := "", claimAgent := "legacy", childrenHeld := false },
       { task := "z", place := 1, agent := "", claimAgent := "legacy", childrenHeld := false }] }

/-- The control: the same record without `a`'s own running step, so the start runs as its line names it (`i`) and
`z`'s `legacy` holds nothing of it. -/
def lineClaim : State :=
  { free with runningAgents :=
      [{ task := "z", place := 1, agent := "", claimAgent := "legacy", childrenHeld := false }] }

/-- A free hand-off starts at once: one `owe_task` carrying the handed start, marked as coming from the agent's
wait, with its step obligation; no wait is opened and the task waits for nothing. -/
theorem free_starts :
    (step free handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ((step free handOff).2.getD 0 default).owe.task = "a" ∧
    ((step free handOff).2.getD 0 default).owe.place = 2 ∧
    ((step free handOff).2.getD 0 default).owe.role = Implementer ∧
    ((step free handOff).2.getD 0 default).owe.claim = "i" ∧
    ((step free handOff).2.getD 0 default).owe.phase = Implementing ∧
    ((step free handOff).2.getD 0 default).owe.fromAgentWait = true ∧
    ((step free handOff).2.getD 1 default).open.kind = "step" ∧
    ((step free handOff).2.getD 1 default).open.episode = ((step free handOff).2.getD 0 default).id ∧
    (step free handOff).1.agentWaiters = [] ∧
    (step free handOff).1.owed.map (fun o => (o.task, o.place, o.role, o.claim)) = [("a", 2, Implementer, "i")] ∧
    ((step free handOff).1.tasks.headD default).wait = "" := by
  decide +kernel

/-- A busy hand-off waits: one `await_agent` of the handed start with its start obligation, the waiter kept of that
task, place and generation, and the task's Wait "agent"; nothing is owed. -/
theorem busy_waits :
    (step busy handOff).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    ((step busy handOff).2.getD 0 default).owe.task = "a" ∧
    ((step busy handOff).2.getD 0 default).owe.place = 2 ∧
    ((step busy handOff).2.getD 0 default).owe.role = Implementer ∧
    ((step busy handOff).2.getD 1 default).open.kind = "start" ∧
    ((step busy handOff).2.getD 1 default).open.workLimit = Core.StartBound ∧
    (step busy handOff).1.agentWaiters.map (fun w => (w.task, w.place, w.role, w.generation)) =
      [("a", 2, Implementer, 3)] ∧
    ((step busy handOff).1.agentWaiters.headD default).episode = ((step busy handOff).2.getD 0 default).id ∧
    (step busy handOff).1.owed = [] ∧
    ((step busy handOff).1.tasks.headD default).wait = WaitAgent := by
  decide +kernel

/-- The same hand-off twice opens one wait: the second changes nothing and emits nothing. -/
theorem busy_twice_opens_one_wait :
    step (step busy handOff).1 handOff = ((step busy handOff).1, []) := by
  decide +kernel

/-- An owed start is not checked again: the same free hand-off twice owes one start, because the core already owes
that task at that place and role on that claim. -/
theorem owed_not_checked_again :
    step (step free handOff).1 handOff = ((step free handOff).1, []) := by
  decide +kernel

/-- At most one live start of the claim after either answer: an owed task or a waiter, never both, and one of it. -/
theorem one_live_start :
    ((step free handOff).1.owed.length, (step free handOff).1.agentWaiters.length) = (1, 0) ∧
    ((step busy handOff).1.owed.length, (step busy handOff).1.agentWaiters.length) = (0, 1) := by
  decide +kernel

/-- A run stored under an agent-named claim at the start's own place: the busy read uses the stored claim, so the
hand-off waits, and the start the wait keeps is the step's (claim `i`, the line's). -/
theorem stored_claim_waits :
    (startIdentity storedClaim (storedClaim.tasks.headD default) (Witness.line.getD 1 default) "i").claim =
      "legacy" ∧
    (step storedClaim handOff).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    ((step storedClaim handOff).2.getD 0 default).owe.claim = "i" ∧
    ((step storedClaim handOff).1.tasks.headD default).wait = WaitAgent := by
  decide +kernel

/-- The control: with no running step of the task at that place, the start runs as its line names it, the other
task's stored `legacy` holds nothing of it, and the same hand-off starts at once. -/
theorem line_claim_starts :
    (startIdentity lineClaim (lineClaim.tasks.headD default) (Witness.line.getD 1 default) "i").claim = "i" ∧
    (step lineClaim handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (step lineClaim handOff).1.agentWaiters = [] := by
  decide +kernel

end StartHandedOff

/-- info: 'ProgressLine.Workflow.StartHandedOff.free_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartHandedOff.free_starts
/-- info: 'ProgressLine.Workflow.StartHandedOff.busy_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartHandedOff.busy_waits
/--
info: 'ProgressLine.Workflow.StartHandedOff.busy_twice_opens_one_wait' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms StartHandedOff.busy_twice_opens_one_wait
/-- info: 'ProgressLine.Workflow.StartHandedOff.owed_not_checked_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartHandedOff.owed_not_checked_again
/-- info: 'ProgressLine.Workflow.StartHandedOff.one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartHandedOff.one_live_start
/-- info: 'ProgressLine.Workflow.StartHandedOff.stored_claim_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartHandedOff.stored_claim_waits
/-- info: 'ProgressLine.Workflow.StartHandedOff.line_claim_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartHandedOff.line_claim_starts

end Workflow

end ProgressLine
