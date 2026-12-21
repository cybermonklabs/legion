import Cores.Workflow.SettleRules

/-!
# MemberRunEnd: the run end of a member of a group of joined steps

doc.go's run end, as `SettleRules.LeftItsStep` reads it for groups: a run of an active member of the group its task
stands at stands in its step (`MemberStands`) while the task runs or is held and waits for nothing. Two faults, each a
copy of Go's `runOver` with one clause changed, are refuted on a group 2+3+4 of task `a`:

- `runOverEnds`, a member's run ends while its member stands (`runOver` without `memberStanding`): at `standing`, the
  run of member 4 is over for the fault and not for the rule.
- `runOverHeld`, a member's run stays open while its group is held (`memberStanding` without the Wait clause): at
  `held`, the group's pass held at the gate (Wait attestation), the run of member 4 is open for the fault and over for
  the rule.

The controls: a run of a task in no group ends as it did before groups, for each fault and the copy (`ungrouped`); and
before the group decides, the run of member 4 stands for the rule, the copy and `runOverHeld` alike. `earlier_ends` is
CHECK's witness (2026-12-20 03:19Z): returned into member 3, the task's active members are 3 and 4 (`groupOf`, the
members from its place on), so member 2's old run ends; member 2 runs again at the group's next round if the heads
differ, so ending its old run is right.
-/

namespace Workflow.Faults.MemberRunEnd

open Workflow SettleRules

/-- Go's `runOver` with no `memberStanding` clause: a member's run ends while its member stands. -/
def runOverEnds (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
  if starting.any (fun p => r.task == p.task && r.place == p.place) then true
  else if r.retroOpen then false
  else if r.generation != s.generation then true
  else
    let (ti, ok) := taskIndex s.tasks r.task
    if !ok then true
    else
      let t := s.tasks.getD ti default
      let (place, stands) := stepStanding t
      if !stands || place != r.place then true
      else s.lingers && ((stepAt t r.place).1.phase != Merging || s.mergeCannotLand)

/-- Go's `memberStanding` with no Wait clause. -/
def memberStandingHeld (t : Task) (place : Int64) : Bool :=
  (t.state == TaskRunning || t.state == TaskHeld) && grouped t && (groupOf t).contains place

/-- Go's `runOver` over `memberStandingHeld`: a member's run stays open while its group is held. -/
def runOverHeld (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
  if starting.any (fun p => r.task == p.task && r.place == p.place) then true
  else if r.retroOpen then false
  else if r.generation != s.generation then true
  else
    let (ti, ok) := taskIndex s.tasks r.task
    if !ok then true
    else
      let t := s.tasks.getD ti default
      let (place, stands) := stepStanding t
      if (!stands || place != r.place) && !memberStandingHeld t r.place then true
      else s.lingers && ((stepAt t r.place).1.phase != Merging || s.mergeCannotLand)

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", together := true }

def checkStep : LineStep :=
  { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", together := true }

/-- Task `a`: implementation 1, then the group of tester 2, reviewer 3 and checker 4. -/
def taskAt (place : Int64) (wait : String) : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep, reviewStep, checkStep], «at» := place, state := TaskRunning,
    wait := wait }

/-- The state of task `t` alone, at Generation 1. -/
def stateOf (t : Task) : State :=
  { (default : State) with generation := 1, tasks := [t] }

def runAt (place : Int64) : OpenRun := { (default : OpenRun) with task := "a", place := place, generation := 1 }

/-- `a` stands at its group, which has not decided: every member's run stands. -/
def standing : State := stateOf (taskAt 2 "")

/-- `a`'s group passed and is held at the gate: `a` waits for its attestation at the group's last member. -/
def held : State := stateOf (taskAt 4 WaitAttestation)

/-- `a` returned into member 3 of its group. -/
def returned : State := stateOf (taskAt 3 "")

/-- Task `a`, in no group (a second tester at place 3), has moved from place 2 to place 3. -/
def ungrouped : State :=
  { (default : State) with
    generation := 1,
    tasks := [{ (default : Task) with
      id := "a", line := [implStep, testStep, { testStep with role := "second" }], «at» := 3,
      state := TaskRunning }] }

/-- CHECK's witness: returned into member 3, the active members are 3 and 4, and member 2's old run is over. -/
theorem earlier_ends :
    groupOf (returned.tasks.getD 0 default) = [3, 4] ∧ RunOver returned none (runAt 2) ∧
      ¬ RunOver returned none (runAt 4) := by
  decide +kernel

/-- The rule ends no run of a standing member; `runOverEnds` ends member 4's. -/
theorem refutes_ends : ¬ ∀ (s : State) (r : OpenRun), runOverEnds s r none = decide (RunOver s none r) := by
  intro h
  have h1 : runOverEnds standing (runAt 4) none = true := by decide +kernel
  have h2 : decide (RunOver standing none (runAt 4)) = false := by decide +kernel
  have := h standing (runAt 4)
  rw [h1, h2] at this
  exact Bool.noConfusion this

/-- The rule ends the run of each member of a group held at the gate; `runOverHeld` keeps member 4's open. -/
theorem refutes_held : ¬ ∀ (s : State) (r : OpenRun), runOverHeld s r none = decide (RunOver s none r) := by
  intro h
  have h1 : runOverHeld held (runAt 4) none = false := by decide +kernel
  have h2 : decide (RunOver held none (runAt 4)) = true := by decide +kernel
  have := h held (runAt 4)
  rw [h1, h2] at this
  exact Bool.noConfusion this

/-- The controls: on a task in no group, the rule, the copy and both faults end the run of the step it left; and
before the group decides, member 4's run stands for the rule, the copy and `runOverHeld`. -/
theorem controls :
    (RunOver ungrouped none (runAt 2) ∧ runOver ungrouped (runAt 2) none = true ∧
      runOverEnds ungrouped (runAt 2) none = true ∧ runOverHeld ungrouped (runAt 2) none = true) ∧
    (¬ RunOver standing none (runAt 4) ∧ runOver standing (runAt 4) none = false ∧
      runOverHeld standing (runAt 4) none = false) := by
  decide +kernel

/-- info: 'Workflow.Faults.MemberRunEnd.earlier_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms earlier_ends

/-- info: 'Workflow.Faults.MemberRunEnd.refutes_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_ends

/-- info: 'Workflow.Faults.MemberRunEnd.refutes_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_held

/-- info: 'Workflow.Faults.MemberRunEnd.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls

end Workflow.Faults.MemberRunEnd
