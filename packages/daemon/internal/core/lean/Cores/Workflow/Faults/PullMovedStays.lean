import Cores.Workflow.Witnesses.PullHead

/-!
# PullMovedStays: a task whose own pull request moved after its pass waits forever

LEGION's decision of 2026-12-18 08:34Z on #10082: a task that implements, passed or waiting at the merge's gate, whose
own pull request moved after its pass (`pullMovedAfterPass`) returns to its last implementation step through the
ordinary start, and such a task that implements nothing is rejoined (R13's stale-pass rerun). Before it, the settle's
last pass returned only a read that lacks an input or a task it cannot read, and rejoined only a passed task it cannot
read (`passBefore`, the copy at e35f4e35): the read of the task's own head stands, so no read is asked again and
`passedHeadCurrent` is false, the finish never makes the task done, and the pass leaves it.

On `movedCase` (`Witnesses.PullHead.pullMoved`: `a` passed at `h1`, its pull request open at `h2`) the plant leaves `a`
passed, its count of returns as it was; on `attesterCase` (`Witnesses.PullHead.attesterMoved`: `r` passed, implements
nothing, its pull request moved) it leaves `r` passed; on `gateCase` (`Witnesses.PullHead.gateMoved`, the trace: the
merge task `m` waits at its gate after a push with a person's approval of the new head) it leaves `m` waiting.

`refutes` reads `ReturnsIn MovedCase` (`PullHeadRules.moved_returns`); `refutes_attester` and `refutes_gate` read
`RejoinsIn MovedAttesterCase` (`PullHeadRules.moved_attester_rejoins`); `control` and `control_gate`: each task is in
its decided case, the copy's pass returns `a` (running, its count of returns raised) and rejoins `r` and `m`, and the
plant changes none of the states.
-/

namespace Workflow.Faults.PullMovedStays

open Workflow Workflow.UnreadRules Workflow.LackingRules Workflow.Rows Workflow.PullHeadRules Workflow.SettleAttest
  Workflow.Witnesses.PullHead

/-- The baseline return case: a lacking read, or an unreadable implementing task. -/
def returnsBefore (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t)

/-- The baseline rejoin case includes an unreadable merge task at its gate. -/
def rejoinsBefore (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && unreadable s t

/-- The settle's last pass without the pull-moved rule. -/
def passBefore (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsBefore s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsBefore s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

def movedCase : Stepping := { s := pullMoved, effects := [], «at» := 300 }

def attesterCase : Stepping := { s := attesterMoved, effects := [], «at» := 300 }

def gateCase : Stepping := { s := gateMoved, effects := [], «at» := 300 }

/-- The control: `a` and `r` are in the decided cases; the copy's pass returns `a`, running and its count of returns
raised, and rejoins `r`; the plant changes neither state and emits nothing, `a` passed with its count of returns as it
was. -/
theorem control :
    MovedCase movedCase.s (movedCase.s.tasks.getD 0 default) ∧
    ((returnLacking movedCase).s.tasks.getD 0 default).state = TaskRunning ∧
    ((returnLacking movedCase).s.tasks.getD 0 default).pass = 1 ∧
    (passBefore movedCase).s = movedCase.s ∧ (passBefore movedCase).effects = [] ∧
    ((passBefore movedCase).s.tasks.getD 0 default).pass = 0 ∧
    MovedAttesterCase attesterCase.s (attesterCase.s.tasks.getD 1 default) ∧
    (returnLacking attesterCase).s.tasks.getD 1 default = Rejoined (attesterCase.s.tasks.getD 1 default) ∧
    (passBefore attesterCase).s = attesterCase.s ∧ (passBefore attesterCase).effects = [] := by
  decide +kernel

/-- The control on the trace: `m` is in the decided rejoin case at its gate; the copy's pass rejoins it; the plant
leaves the state as it was and emits nothing. -/
theorem control_gate :
    MovedAttesterCase gateCase.s (gateCase.s.tasks.getD 1 default) ∧
    (returnLacking gateCase).s.tasks.getD 1 default = Rejoined (gateCase.s.tasks.getD 1 default) ∧
    (passBefore gateCase).s = gateCase.s ∧ (passBefore gateCase).effects = [] := by
  decide +kernel

/-- `moved_returns` refuses the plant: `a` is in the decided case and the plant leaves its count of returns as it
was. -/
theorem refutes : ¬ ReturnsIn (fun s t => MovedCase s t ∧ aTaskVerifies s.tasks = false) passBefore := by
  intro h
  obtain ⟨hu, -, -, -, -, hp, -⟩ := control
  obtain ⟨hk, -, -⟩ := h movedCase pullMoved_contract 0 (by decide) ⟨hu, by decide +kernel⟩
  have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hk
  simp only [key] at this
  rw [hp] at this
  exact absurd this (by decide +kernel)

/-- `moved_attester_rejoins` refuses the plant: `r` is in the decided case and the plant leaves it passed. -/
theorem refutes_attester :
    ¬ RejoinsIn (fun s t => MovedAttesterCase s t ∧ aTaskVerifies s.tasks = false) passBefore := by
  intro h
  obtain ⟨-, -, -, -, -, -, hu, -, hs, -⟩ := control
  have hr := h attesterCase attesterMoved_contract 1 (by decide) ⟨hu, by decide +kernel⟩
  rw [hs] at hr
  exact absurd hr (by decide +kernel)

/-- `moved_attester_rejoins` refuses the plant on the trace: `m` is in the decided case at its gate and the plant
leaves it waiting. -/
theorem refutes_gate :
    ¬ RejoinsIn (fun s t => MovedAttesterCase s t ∧ aTaskVerifies s.tasks = false) passBefore := by
  intro h
  obtain ⟨hu, -, hs, -⟩ := control_gate
  have hr := h gateCase gateMoved_contract 1 (by decide) ⟨hu, by decide +kernel⟩
  rw [hs] at hr
  exact absurd hr (by decide +kernel)

/-- info: 'Workflow.Faults.PullMovedStays.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.PullMovedStays.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.PullMovedStays.refutes_attester' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_attester
/-- info: 'Workflow.Faults.PullMovedStays.control_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_gate
/-- info: 'Workflow.Faults.PullMovedStays.refutes_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_gate

end Workflow.Faults.PullMovedStays
