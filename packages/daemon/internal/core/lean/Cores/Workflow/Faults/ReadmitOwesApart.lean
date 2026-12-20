import Cores.Workflow.ProgressReadmit

/-!
# ReadmitOwesApart: a carried re-admission whose write does not carry the open runs

INFRA-6532, the re-admission as a workflow-core event. A carried re-admission's write moves each open run the carried
plan holds at its place to the new generation (`record.Store.CarryOpenRuns`, `record/run_retro.go`; `Readmitted`'s
`carryRun`, `Fact.lean`), and the core's opening (`readmitted`, Go's `readmitted`, `core/workflow/settle.go`) carries
each owe whose task the new generation holds running at the owe's place. So no owe stands apart from its run after the
write (`OwesApart`, `ProgressReadmit.readmit_owesApart`). The plant is the write without `CarryOpenRuns`
(`ReadmittedNoCarry`: `Readmitted` with the open runs left as they were).

- `refutes`: with the plant the write and its opening do not keep `OwesApart`. From `before`, where `a` runs its test,
  owed there, and the run of that owe is open in generation 2 at the same place, the plant's write into generation 3
  leaves the owe carried (`a` runs at its test) beside the run of generation 2 (`uncarried_apart`).
- `control`: the faithful write from the same state, the run moved to generation 3 (`carried`), meets `Readmitted`,
  `readmit_owesApart` keeps `OwesApart` there, and the opening keeps the owe.
-/

namespace Workflow.Faults.ReadmitOwesApart

open Workflow Progress

/-- `Readmitted` (`Fact.lean`) with the write that does not carry the open runs: they stay as they were. -/
def ReadmittedNoCarry (s s' : State) : Prop :=
  s'.generation ≠ s.generation ∧ s'.tasks.length = s.tasks.length ∧
    (∀ k, k < s.tasks.length →
      let t := s.tasks.getD k default
      let t' := s'.tasks.getD k default
      t' = { t with wait := carriedWait t.wait, pullState := t'.pullState, pullHead := t'.pullHead,
                    pullMergeForward := t'.pullMergeForward, pullMergedIntoIssueBase := t'.pullMergedIntoIssueBase,
                    pullRepo := t'.pullRepo, pullNumber := t'.pullNumber } ∧
      (t'.pullState = PullRequestMerged →
        t.pullState = PullRequestMerged ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)) ∧
    WaitersReadAgain s s' ∧
    s'.openRuns = s.openRuns ∧
    (∀ u ∈ s'.runs, ∃ r ∈ s'.openRuns, r.generation = s'.generation ∧ r.task = u.task ∧ r.place = u.place ∧
      r.role = u.role ∧ r.entry = u.entry) ∧
    (s'.openChildren = [] → s'.childrenWait = default) ∧
    s' = { s with generation := s'.generation, runs := s'.runs, tasks := s'.tasks, openRuns := s'.openRuns,
                  mergerOwed := false, outOfWorkflow := s'.outOfWorkflow, owner := s'.owner, lingers := s'.lingers,
                  openChildren := s'.openChildren, beneath := s'.beneath, resting := s'.resting,
                  treeWaits := s'.treeWaits, movedAt := s'.movedAt, told := s'.told,
                  childrenWait := s'.childrenWait, agentWaiters := s'.agentWaiters,
                  runningAgents := s'.runningAgents }

/-- Unfold the predicates the kernel decides, then decide. -/
local macro "kdecide" : tactic => `(tactic| (
  try dsimp only [ReadmittedNoCarry, Readmitted, OwesApart]
  decide +kernel))

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", type := TypeTesting }

/-- Task `a` runs its test step, waiting for nothing. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, wait := "" }

/-- The open run of `a`'s test, entry 1, in generation `g`. -/
def testRun (g : Int64) : OpenRun :=
  { generation := g, task := "a", place := 2, role := Tester, claim := "t", entry := 1, retroOpen := false }

/-- Generation 2: `a` owed at its test, the run of that owe open. -/
def before : State :=
  { (default : State) with
    issue := "L-7", generation := 2, owner := "L-1/architect", runningAgentsKnown := true, lastEffect := 10,
    tasks := [aTask],
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }],
    openRuns := [testRun 2],
    entries := [{ role := Tester, entry := 1 }] }

/-- The plant's write into generation 3: the open run left in generation 2. -/
def uncarried : State := { before with generation := 3 }

/-- The faithful write into generation 3: the open run moved to it (`carryRun`). -/
def carried : State := { before with generation := 3, openRuns := [testRun 3] }

/-- The plant's write from `before`, where every owe stands beside its run, carries `a`'s owe (its task runs at its
place) and leaves it beside the run of generation 2. -/
theorem uncarried_apart :
    ReadmittedNoCarry before uncarried ∧ OwesApart before ∧ (readmitted uncarried 100).1.owed = before.owed ∧
      ¬ OwesApart (readmitted uncarried 100).1 :=
  ⟨by kdecide, by kdecide, by decide +kernel, by kdecide⟩

/-- **The write without `CarryOpenRuns` refutes `readmit_owesApart`'s statement.** -/
theorem refutes :
    ¬ ∀ (s s1 : State) (at_ : Core.Time), ReadmittedNoCarry s s1 → OwesApart s → OwesApart (readmitted s1 at_).1 :=
  fun h => uncarried_apart.2.2.2 (h before uncarried 100 uncarried_apart.1 uncarried_apart.2.1)

/-- The control: the faithful write from the same state meets `Readmitted`, and `readmit_owesApart` keeps `OwesApart`
after it and its opening, which keeps `a`'s owe. -/
theorem control :
    Readmitted before carried ∧ OwesApart (readmitted carried 100).1 ∧ (readmitted carried 100).1.owed = before.owed :=
  have hR : Readmitted before carried := by kdecide
  ⟨hR, ProgressReadmit.readmit_owesApart hR uncarried_apart.2.1, by decide +kernel⟩

/-- info: 'Workflow.Faults.ReadmitOwesApart.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReadmitOwesApart.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ReadmitOwesApart
