import Cores.Workflow.C5

/-!
# RunEndLeavesOwed: a run's end leaves its owed step open

`step` here is the copy's `step` with one change: the run-end pass of a `SettleStart` emits each over run's
`end_step` without first withdrawing the tasks still owed for that run. `refutes` shows that
`SettleStartLeavesNothingOwed` does not hold of it: settling `overRun` before task `b`'s start ends task `a`'s run of
generation 2 (entry 1) and leaves task `a` owed for it. The copy withdraws that task as run end and leaves nothing
owed (`unchanged`).
-/

namespace Workflow.Faults.RunEndLeavesOwed

open C5Witness

/-- The copy's `endOverRuns` without the withdrawal of the tasks owed for an ended run. -/
def endOverRunsKeep (st : Stepping) (starting : Option StartPlace) : Stepping := Id.run do
  let settled := st.effects.length
  let mut st := st
  let mut kept : List OpenRun := []
  for r in st.s.openRuns do
    if !runOver st.s r starting then
      kept := kept ++ [r]
      continue
    if endedInStep st r settled then
      continue
    st := (emit st (runEnd r)).2
  if kept.length != st.s.openRuns.length then
    st := { st with s.openRuns := kept }
  return st

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettleStart then
    let st := endOverRunsKeep { s, effects := [], «at» := e.«at» } (some e.starting)
    (st.s, st.effects)
  else Workflow.step s e

theorem unchanged : (Workflow.step overRun startingElsewhere).1.owed = [] := by
  decide

theorem refutes : ¬ SettleStartLeavesNothingOwed step := by
  intro h
  exact h overRun startingElsewhere rfl ((step overRun startingElsewhere).2.getD 0 default) (by decide) (by decide)
    (by decide) (by unfold RerunAt; decide) ((step overRun startingElsewhere).1.owed.getD 0 default) (by decide)
    (by unfold OwedForRun; decide)

/--
info: 'Workflow.Faults.RunEndLeavesOwed.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.RunEndLeavesOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RunEndLeavesOwed
