import Cores.Workflow.ProgressReadmit

/-!
# ReadmittedDropsWaiters: an opening that drops the held starts (INV-F16)

INFRA-6532, the re-admission as a workflow-core event. The core's opening (`readmitted`, Go's `readmitted`,
`core/workflow/settle.go`) reads and writes owes alone: the held starts the load reads after a carried re-admission,
the issue's open start obligations, each of a generation the issue left (`WaitersReadAgain`, `Fact.lean`), stay
(`ProgressReadmit.readmit_keeps_held_starts`) until the next `agent_available` withdraws each as run end
(`ProgressReadmit.readmit_available_withdraws_held`), which ends its start obligation. The plant (`droppingOpening`)
is the opening that also clears the held starts.

- `refutes`: the plant does not keep the held starts (`KeepsHeldStarts`, `readmit_keeps_held_starts`' statement over an
  opening). From `before`, where `a` waits for its agent on its held start of generation 3 (`testHeld`), the carried
  re-admission into generation 4 (`carried`) and the plant's opening hold no held start, and the next `agent_available`
  emits nothing (`dropped`): no effect ever ends `testHeld`'s start obligation.
- `control`: the faithful opening keeps `testHeld`, and the next `agent_available` withdraws it as run end.
-/

namespace Workflow.Faults.ReadmittedDropsWaiters

open Workflow Progress

/-- The plant: the opening, then every held start cleared. -/
def droppingOpening (s : State) (at_ : Core.Time) : State × List Effect :=
  ({ (readmitted s at_).1 with agentWaiters := [] }, (readmitted s at_).2)

/-- `readmit_keeps_held_starts`' statement over an opening: after a carried re-admission's write, the opening keeps the
held starts the load read, each of a generation the issue left. -/
def KeepsHeldStarts (opening : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s s1 : State) (at_ : Core.Time), Readmitted s s1 →
    (opening s1 at_).1.agentWaiters = s1.agentWaiters ∧
      ∀ w ∈ (opening s1 at_).1.agentWaiters, w.generation ≠ (opening s1 at_).1.generation

/-- The copy's opening keeps the held starts. -/
theorem keepsHeldStarts_copy : KeepsHeldStarts readmitted := fun _ _ _ h =>
  ProgressReadmit.readmit_keeps_held_starts h

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- The start of `a`'s test, as the engine hands it and as its held start keeps it. -/
def testStart : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 1, phase := Testing }

/-- The core's held start of `testStart` (episode 1) in generation 3. -/
def testHeld : AgentWaiter :=
  { generation := 3, task := "a", place := 1, role := Tester, claim := "t", agent := "", claimAgent := "t",
    since := 100, episode := 1, childrenHeld := false, start := testStart }

/-- Task `a` at its test, place 1, waiting for `w`. -/
def aTask (w : String) : Task :=
  { (default : Task) with id := "a", line := [testStep], «at» := 1, state := TaskRunning, wait := w }

/-- Generation 3: `a` waits for its agent on `testHeld`. -/
def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, owner := "L-1/architect", runningAgentsKnown := true, lastEffect := 2,
    tasks := [aTask WaitAgent], agentWaiters := [testHeld] }

/-- The carried re-admission into generation 4: `a` carried waiting for nothing (`carriedWait`), the held start of
generation 3 read again. -/
def carried : State := { before with generation := 4, tasks := [aTask ""] }

theorem carried_readmitted : Readmitted before carried := by
  dsimp only [Readmitted]
  decide +kernel

/-- With the plant, the opening holds no held start, and the next `agent_available` emits nothing. -/
theorem dropped :
    (droppingOpening carried 200).1.agentWaiters = [] ∧
      (step (droppingOpening carried 200).1 (NewAgentAvailable 300 4)).2 = [] := by
  decide +kernel

/-- **The opening that drops the held starts refutes `readmit_keeps_held_starts`' statement.** -/
theorem refutes : ¬ KeepsHeldStarts droppingOpening := fun h => by
  have hk := (h before carried 200 carried_readmitted).1
  rw [dropped.1] at hk
  exact absurd hk (by decide +kernel)

/-- The control: the faithful opening keeps `testHeld`, and the next `agent_available` withdraws it as run end and
keeps it no more. -/
theorem control :
    (readmitted carried 200).1.agentWaiters = [testHeld] ∧
      testHeld ∉ (step (readmitted carried 200).1 (NewAgentAvailable 300 4)).1.agentWaiters ∧
      ∃ f ∈ (step (readmitted carried 200).1 (NewAgentAvailable 300 4)).2, f.kind = EffectMoot ∧
        f.moot.kind = "start" ∧ f.moot.subject = agentWaitSubject carried.issue testHeld ∧ f.moot.episode = 1 ∧
        f.moot.by_ = Core.RunEnd :=
  ⟨(ProgressReadmit.readmit_keeps_held_starts carried_readmitted).1,
    ProgressReadmit.readmit_available_withdraws_held carried_readmitted List.mem_cons_self (by decide)⟩

/-- info: 'Workflow.Faults.ReadmittedDropsWaiters.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReadmittedDropsWaiters.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ReadmittedDropsWaiters
