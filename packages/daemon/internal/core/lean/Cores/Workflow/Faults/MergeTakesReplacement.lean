import Cores.Workflow.Witnesses.Round

/-!
# MergeTakesReplacement: the last rerun's pass takes the merge of a replacement the merge is not bound to

The planted fault of `takesMergeNow` before S3's Go 08819779 (f1, finding 1 of the reviews of #11469 at be92baa2;
e2f01752; Go `takesMergeNow`, `core/workflow/step.go:561-570` at 08819779; the cases of
`TestTheLastRerunsPassTakesAMergeAlreadyMade` added at 08819779, `approval_reset_rerun_test.go`): the merge already made
of the task's own pull request was taken once no stale step was owed, whichever pull request that was. Where the merge
stood on `#6` and the task's own pull request is now `#7`, a replacement GitHub merged before any event loaded it open,
the last rerun's pass took `#7`'s merge with no review of `#7` at all. Since 08819779 no merge is taken of a replacement
the task's merge is not bound to yet (`replacedAtMerge`): its merge is taken once its reset's stale steps passed
(`resetForReplacement`).

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge, the tester's rerun of entry 2
the last stale step; its own pull request `acme/app#7`, merged to main by hand while that rerun ran, and the merge is
bound to `#6`. The tester's rerun passes.

- `NoTakeOfReplacement`: the pass takes no merge.
- `fires`: the old pass takes `#7`'s merge. `refutes`: it breaks `NoTakeOfReplacement`.
- `control`: the copy meets it. `control_here`: with the merge bound to `#7` the copy's pass takes it, `a` verifying.
-/

namespace Workflow.Faults.MergeTakesReplacement

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `takesMergeNow` before 08819779: a replacement's merge is taken too. -/
def takesMergeNowOld (s : State) (t : Task) : Bool := takesMergeAtMove s t && t.reruns.isEmpty

/-- The copy's `rerunPassed` reading `takesMergeNowOld`. -/
def rerunPassedOld (st : Stepping) (ti : Nat) (place : Int64) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.reruns.head? != some place then return st
  let t := { t with reruns := t.reruns.drop 1 }
  let t := if t.reruns.isEmpty then withoutReruns t else t
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := forgetRunningAgent st t.id
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  let (step, ok) := stepAt t t.«at»
  if ok && takesMergeNowOld st.s t then
    return takeMerge st t step (claimOf st.s t t.«at») default
  return tellMerger (oweRerun st ti) ti

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for new work (`core/workflow/approval.go:252` at 08819779). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- Task `a` at its merge, the tester's rerun of entry 2 the last stale step, its own pull request `acme/app#7` merged to
main by hand at `h2`, its merge bound to `bound`; the state holds `#7`, merged. -/
def mergedByHand (bound : Int64) : Stepping :=
  stepping { issue [{ task "a" line 4 with reruns := [2], rerunWhy := newWorkWhy, pullState := PullRequestMerged,
                                           pullHead := "h2", pullRepo := "acme/app", pullNumber := 7, mergePull := bound }]
      [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1, run "a" 2 Tester 2] with
    pullRequest := { pull "h2" MergeStateClean with state := PullRequestMerged, base := "main", resetWhy := newWorkWhy,
                                                    mergerTold := "hold@h2" } }

/-- The tester's rerun of entry 2, passed. -/
def testerPass : StepRecord :=
  { (default : StepRecord) with task := "a", place := 2, role := Tester, claim := "LEG-7/" ++ Tester, entry := 2 }

/-- `effects` take a merge. -/
def takes (effects : List Effect) : Bool := effects.any fun f => f.kind == EffectTakeMerge

/-- 08819779: the last rerun's pass takes no merge of a replacement the merge is not bound to. -/
def NoTakeOfReplacement (rp : Stepping → Nat → Int64 → StepRecord → Stepping) : Prop :=
  takes (rp (mergedByHand 6) 0 2 testerPass).effects = false

/-- The fault fires: the old pass takes `#7`'s merge. -/
theorem fires : takes (rerunPassedOld (mergedByHand 6) 0 2 testerPass).effects = true := by
  decide +kernel

/-- CLOSED: `NoTakeOfReplacement` refuses the old pass. -/
theorem refutes : ¬ NoTakeOfReplacement rerunPassedOld := fun h => absurd (h.symm.trans fires) (by decide)

/-- The control: the copy meets `NoTakeOfReplacement`. -/
theorem control : NoTakeOfReplacement rerunPassed := by
  unfold NoTakeOfReplacement
  decide +kernel

/-- The control with the merge bound to `#7`: the copy's pass takes the merge, `a` verifying. -/
theorem control_here :
    takes (rerunPassed (mergedByHand 7) 0 2 testerPass).effects = true ∧
      (rerunPassed (mergedByHand 7) 0 2 testerPass).s.tasks.map (·.state) = [TaskVerifying] := by
  decide +kernel

/-- info: 'Workflow.Faults.MergeTakesReplacement.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.MergeTakesReplacement.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeTakesReplacement.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeTakesReplacement.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.MergeTakesReplacement
