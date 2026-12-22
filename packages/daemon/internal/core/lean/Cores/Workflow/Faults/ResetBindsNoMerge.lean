import Cores.Workflow.Witnesses.Round

/-!
# ResetBindsNoMerge: a reset at the merge leaves the merge bound to no pull request

The planted fault of `rerunAgain` before S3's Go 08819779 (f1, 9bea3468 and e2f01752; Go `rerunAgain`,
`core/workflow/approval.go:259-265`, and `bindMergePull`, `:286-294` at 08819779): a reset of the approval of a task at
its merge owed its stale steps again and told the merger, and bound the merge to nothing, so a task that stood at its
merge from before the upgrade (`Task.mergePull` 0) never learned which pull request its merge stands on, and a later
replacement of it was no replacement (`replacedAtMerge` reads the binding). Since 08819779 the reset binds the task's
merge to its own open pull request where it is bound to none (`bindMergePull`), before the stale steps join its reruns
(`bindReruns`).

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge bound to no pull request, its
own pull request `acme/app#7` open at `h2`, approved there; a dismissal resets the approval.

- `ResetBindsMerge`: the reset binds the merge to `acme/app#7` at `h2`.
- `fires`: the old `rerunAgain` leaves the merge bound to none. `refutes`: it breaks `ResetBindsMerge`.
- `control`: the copy meets it. `control_here`: the copy's reset through `resetOn`, at the dismissal's event, binds it
  too; a task bound to `acme/app#7` already keeps its binding and its head; a task whose own pull request merged binds
  nothing.
-/

namespace Workflow.Faults.ResetBindsNoMerge

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `rerunAgain` before 08819779: no binding of the merge. -/
def rerunAgainOld (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  tellMerger (bindReruns st ti why stale newCommit) ti

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for a dismissal. -/
def dismissedWhy : String := "a review was dismissed"

/-- Task `a` at its merge, its own pull request `acme/app#7` in `state` at `h2`, its merge bound to `bound` at
`boundHead`; the state's pull request `acme/app#7` open at `h2`, approved there. -/
def bindable (state : String) (bound : Int64) (boundHead : String) : Stepping :=
  stepping { issue [{ task "a" line 4 with pullState := state, pullHead := "h2", pullRepo := "acme/app", pullNumber := 7,
                                           mergePull := bound, mergePullHead := boundHead }]
      [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1] with
    pullRequest := { pull "h2" MergeStateClean with base := "main", approval := { yes := true, head := "h2" } } }

/-- A dismissal of a review of `acme/app#7`. -/
def dismissal : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 23, state := "dismissed", head := "h2",
                            canWrite := true, submitted := 400 }

/-- The merge binding of each task of `st`. -/
def bindings (st : Stepping) : List (Int64 × String) := st.s.tasks.map fun t => (t.mergePull, t.mergePullHead)

/-- 08819779: a reset at the merge of a task bound to none binds its merge to its own open pull request. -/
def ResetBindsMerge (ra : Stepping → Nat → String → List Int64 → Bool → Stepping) : Prop :=
  bindings (ra (bindable PullRequestOpen 0 "") 0 dismissedWhy [3] false) = [(7, "h2")]

/-- The fault fires: the old `rerunAgain` owes the reviewer's step again and leaves the merge bound to none. -/
theorem fires :
    bindings (rerunAgainOld (bindable PullRequestOpen 0 "") 0 dismissedWhy [3] false) = [(0, "")] ∧
      (rerunAgainOld (bindable PullRequestOpen 0 "") 0 dismissedWhy [3] false).s.tasks.map (·.reruns) = [[3]] := by
  decide +kernel

/-- CLOSED: `ResetBindsMerge` refuses the old `rerunAgain`. -/
theorem refutes : ¬ ResetBindsMerge rerunAgainOld := fun h => absurd (h.symm.trans fires.1) (by decide +kernel)

/-- The control: the copy meets `ResetBindsMerge`. -/
theorem control : ResetBindsMerge rerunAgain := by
  unfold ResetBindsMerge
  decide +kernel

/-- The control on the dismissal's event and the other bindings: the copy's `resetOn` binds the merge; a merge bound
already keeps its binding; a task whose own pull request merged binds nothing. -/
theorem control_here :
    bindings (resetOn (bindable PullRequestOpen 0 "") 0 (.review dismissal)) = [(7, "h2")] ∧
      bindings (rerunAgain (bindable PullRequestOpen 7 "h1") 0 dismissedWhy [3] false) = [(7, "h1")] ∧
      bindings (rerunAgain (bindable PullRequestMerged 0 "") 0 dismissedWhy [3] false) = [(0, "")] := by
  decide +kernel

/-- Where `Rows/Frame.lean`'s `rerunAgain_tasks` (and `resetApproval_tasks` through it) is false since 08819779: the
reset writes the task's merge binding and its reruns' reason besides its reruns, so the task it writes is no longer the
old one with the joined reruns alone. -/
theorem old_rerunAgain_tasks_false :
    (rerunAgain (bindable PullRequestOpen 0 "") 0 dismissedWhy [3] false).s.tasks ≠
      putTask (bindable PullRequestOpen 0 "").s.tasks 0 { (bindable PullRequestOpen 0 "").s.tasks.getD 0 default with
        reruns := joinReruns ((bindable PullRequestOpen 0 "").s.tasks.getD 0 default) [3] } := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetBindsNoMerge.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ResetBindsNoMerge.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ResetBindsNoMerge.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ResetBindsNoMerge.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ResetBindsNoMerge
