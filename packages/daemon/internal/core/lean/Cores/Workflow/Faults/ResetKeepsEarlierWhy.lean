import Cores.Workflow.Witnesses.Round

/-!
# ResetKeepsEarlierWhy: a reset where the approval already reads no keeps an earlier reset's reason

The planted fault of `resetOn` before S3's Go 08819779 (f1, deep review finding 4 of #11469; 9bea3468; Go `resetOn`,
`core/workflow/approval.go:392-413` at 08819779; `TestEachResetTellsItsOwnCause`, `approval_replacement_test.go`): where
the approval already read no, a head change without a forward merge of main at the merge kept the reason the approval
last reset, or took its own only where none was recorded, and owed the steps it made stale for that earlier reason. A
push of new work after a dismissal so told the tester's start, and the merger, that a review was dismissed. Since
08819779 each reset that applies names its own cause: the approval's reason and the reruns it owes are this reset's.

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge, a dismissal having reset its
approval and owed the reviewer's step (3) again; its own pull request `acme/app#7` moves from `h2` to `h3` with new work.

- `OwnCause`: the approval's reason and the reruns' reason are the new work's.
- `fires`: the old `resetOn` keeps the dismissal's reason for both. `refutes`: it breaks `OwnCause`.
- `control`: the copy meets it. `control_here`: the copy owes the tester's start (2) told the new work's reason, the old
  `resetOn` told the dismissal's.
-/

namespace Workflow.Faults.ResetKeepsEarlierWhy

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `resetOn` at c2101c3a: where the approval reads no, the reason it last reset is kept. -/
def resetOnOld (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | some (why, testing) =>
    let stale := stalePlaces st.s (st.s.tasks.getD ti default) testing
    if st.s.pullRequest.approval.yes then resetApproval st ti why stale testing
    else
      let t := st.s.tasks.getD ti default
      if testing && standing t == Merging then
        let st := if st.s.pullRequest.resetWhy == "" then { st with s.pullRequest.resetWhy := why } else st
        rerunAgain st ti st.s.pullRequest.resetWhy stale true
      else st
  | none => st

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for new work (`core/workflow/approval.go:252` at 08819779). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- `resetBy`'s words for a dismissal. -/
def dismissedWhy : String := "a review was dismissed"

/-- Task `a` at its merge after a dismissal: the reviewer's step owed again for it, the approval reading no for it, the
merger told to hold. -/
def dismissedAtMerge : Stepping :=
  stepping { issue [{ task "a" line 4 with reruns := [3], rerunWhy := dismissedWhy }]
      [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1] with
    pullRequest := { pull "h2" MergeStateClean with base := "main", resetWhy := dismissedWhy, mergerTold := "hold@h2" } }

/-- `acme/app#7` moves from `h2` to `h3` with new work. -/
def newWork : OwnEvent :=
  .change { pull "h2" MergeStateClean with base := "main" } { pull "h3" MergeStateClean with base := "main" } true

/-- The approval's reason and each task's reruns and their reason. -/
def reasons (st : Stepping) : String × List (List Int64 × String) :=
  (st.s.pullRequest.resetWhy, st.s.tasks.map fun t => (t.reruns, t.rerunWhy))

/-- 08819779: the reset names its own cause. -/
def OwnCause (ro : Stepping → Nat → OwnEvent → Stepping) : Prop :=
  reasons (ro dismissedAtMerge 0 newWork) = (newWorkWhy, [([2, 3], newWorkWhy)])

/-- The fault fires: the old `resetOn` owes the tester's step again for the dismissal and keeps its reason. -/
theorem fires : reasons (resetOnOld dismissedAtMerge 0 newWork) = (dismissedWhy, [([2, 3], dismissedWhy)]) := by
  decide +kernel

/-- CLOSED: `OwnCause` refuses the old `resetOn`. -/
theorem refutes : ¬ OwnCause resetOnOld := fun h => absurd (h.symm.trans fires) (by decide +kernel)

/-- The control: the copy meets `OwnCause`. -/
theorem control : OwnCause resetOn := by
  unfold OwnCause
  decide +kernel

/-- The tester's start at 2 owed among `effects`, told `why`. -/
def toldAt2 (effects : List Effect) (why : String) : Bool :=
  effects.any fun f => f.kind == EffectOweTask && f.owe.place == 2 && f.owe.reason == rerunWords (task "a" line 4) why

/-- The control on the tester's start: the copy tells it the new work's reason, the old `resetOn` the dismissal's. -/
theorem control_here :
    toldAt2 (resetOn dismissedAtMerge 0 newWork).effects newWorkWhy = true ∧
      toldAt2 (resetOnOld dismissedAtMerge 0 newWork).effects dismissedWhy = true := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetKeepsEarlierWhy.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ResetKeepsEarlierWhy.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ResetKeepsEarlierWhy.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ResetKeepsEarlierWhy.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ResetKeepsEarlierWhy
