import Cores.Workflow.Witnesses.Round

/-!
# RerunWhyKept: the reruns' reason outlives the reruns

The planted fault of `clearReruns` before S3's Go 08819779 (f1, 9bea3468; Go `withoutReruns` and `clearReruns`,
`core/workflow/approval.go:195-204` at 08819779, read by `rerunPassed`, `bindReruns`, `returnInput` and `rejoinAttester`):
a return out of the merge emptied the task's reruns and nothing else, so the reason they were owed for (`Task.rerunWhy`)
stayed, and the record kept a reason beside no reruns. Since 08819779 every write that empties the reruns empties their
reason with them (`withoutReruns`): `rerunWhy` is `""` wherever `reruns` is empty, as the loader reads it (RerunWhy only
beside Reruns).

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge, the reviewer's step at 3 owed
again for a new commit.

- `ClearsWhy`: the clear of its reruns leaves the task no reason for them.
- `fires`: the old clear keeps the reason. `refutes`: it breaks `ClearsWhy`.
- `control`: the copy meets it. `control_here`: the copy's last rerun's pass, its return of the task to its
  implementation (`returnInput`) and the rejoin of a task that implements nothing (`rejoinAttester`) each leave no reason
  either.
-/

namespace Workflow.Faults.RerunWhyKept

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `clearReruns` before 08819779: the reruns alone are emptied. -/
def clearRerunsOld (st : Stepping) (ti : Nat) : Stepping :=
  { st with s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with reruns := [] } }

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for new work (`core/workflow/approval.go:252` at 08819779). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- Task `a` of `l` at `place`, its stale steps `reruns` owed for a new commit, the runs `rs`; its own pull request
`acme/app#7` open at `h2`, the approval reading no, the merger told to hold. -/
def rerunning (l : List LineStep) (place : Int64) (reruns : List Int64) (rs : List Run) : Stepping :=
  stepping { issue [{ task "a" l place with reruns, rerunWhy := newWorkWhy }] rs with
    pullRequest := { pull "h2" MergeStateClean with base := "main", resetWhy := newWorkWhy, mergerTold := "hold@h2" } }

/-- The first pass's runs and the reviewer's rerun of entry 2. -/
def runs : List Run := [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1, run "a" 3 Reviewer 2]

/-- The reviewer's rerun of entry 2, passed. -/
def reviewerPass : StepRecord :=
  { (default : StepRecord) with task := "a", place := 3, role := Reviewer, claim := "LEG-7/" ++ Reviewer, entry := 2 }

/-- Test (1, attesting), review (2), merge (3): a line that implements nothing. -/
def attesterLine : List LineStep := [tester, reviewer, merger]

/-- 08819779: the clear of the reruns of a task at its merge leaves it no reason for them. -/
def ClearsWhy (cr : Stepping → Nat → Stepping) : Prop :=
  (cr (rerunning line 4 [3] runs) 0).s.tasks.map (fun t => (t.reruns, t.rerunWhy)) = [([], "")]

/-- The fault fires: the old clear empties the reruns and keeps their reason. -/
theorem fires :
    (clearRerunsOld (rerunning line 4 [3] runs) 0).s.tasks.map (fun t => (t.reruns, t.rerunWhy)) =
      [([], newWorkWhy)] := by
  decide +kernel

/-- CLOSED: `ClearsWhy` refuses the old clear. -/
theorem refutes : ¬ ClearsWhy clearRerunsOld := fun h => absurd (h.symm.trans fires) (by decide +kernel)

/-- The control: the copy meets `ClearsWhy`. -/
theorem control : ClearsWhy clearReruns := by
  unfold ClearsWhy
  decide +kernel

/-- The control on the copy's other writes that empty the reruns: the last rerun's pass, the return of the task to its
implementation, and the rejoin of a task that implements nothing, each leave no reason. -/
theorem control_here :
    (rerunPassed (rerunning line 4 [3] runs) 0 3 reviewerPass).s.tasks.map (fun t => (t.reruns, t.rerunWhy)) =
        [([], "")] ∧
      (returnInput (rerunning line 4 [3] runs) "a" 1 default default).s.tasks.map (fun t => (t.reruns, t.rerunWhy)) =
        [([], "")] ∧
      (rejoinAttester (rerunning attesterLine 3 [2] []) 0).s.tasks.map (fun t => (t.reruns, t.rerunWhy)) =
        [([], "")] := by
  decide +kernel

/-- Where `Rows/Frame.lean`'s `rerunPassed_tasks` is false since 08819779: on this pass, which takes no merge (its pull
request is not merged), its tasks are neither the input's nor the input's with the first rerun dropped alone
(`passedRerun`): the last rerun's pass also drops the reruns' reason. -/
theorem old_rerunPassed_tasks_false :
    (rerunPassed (rerunning line 4 [3] runs) 0 3 reviewerPass).s.tasks ≠ (rerunning line 4 [3] runs).s.tasks ∧
    (rerunPassed (rerunning line 4 [3] runs) 0 3 reviewerPass).s.tasks ≠
      putTask (rerunning line 4 [3] runs).s.tasks 0 { (rerunning line 4 [3] runs).s.tasks.getD 0 default with
        reruns := ((rerunning line 4 [3] runs).s.tasks.getD 0 default).reruns.drop 1 } ∧
    (rerunPassed (rerunning line 4 [3] runs) 0 3 reviewerPass).effects.any (fun f => f.kind == EffectTakeMerge) =
      false := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunWhyKept.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunWhyKept.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunWhyKept.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RerunWhyKept.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RerunWhyKept
