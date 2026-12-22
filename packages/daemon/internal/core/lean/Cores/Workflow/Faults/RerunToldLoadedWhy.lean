import Cores.Workflow.Witnesses.Round

/-!
# RerunToldLoadedWhy: a stale step's start is told the reason of whichever pull request the state loaded

The planted fault of `oweRerun` before S3's Go 08819779 (f1, 9bea3468; Go `oweRerun`, `core/workflow/approval.go:109-129`
at 08819779; `TestAStaleStepIsToldWhyItsOwnTasksRerunsAreOwed`, `approval_replacement_test.go`): the start of each stale
step was told why the approval of the pull request the state loaded last reset (`PullRequest.resetWhy`, which
`afterEntry`, `rerunPassed`, `rerunAgain` and the settle passed), which can be another task's, or a replacement's that
never reset and records no reason. Since 08819779 it is told why the task's own reruns are owed (`Task.rerunWhy`), set
with them (`bindReruns`).

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge, the tester's and the
reviewer's steps owed again for a new commit (`reruns` `[2, 3]`, `rerunWhy` the new commit's words), the tester's rerun
of entry 2 running; the state's pull request `acme/app#7` records no reason. The tester's rerun passes.

- `ToldOwnWhy`: the reviewer's start at 3 is owed, told the task's own reason.
- `fires`: the old pass owes it told an empty reason. `refutes`: it breaks `ToldOwnWhy`.
- `control`: the copy meets it. `control_here`: where the loaded pull request records another reason (a dismissal's),
  the copy's start still names the task's own, and the old pass names the dismissal.
-/

namespace Workflow.Faults.RerunToldLoadedWhy

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `oweRerun` before 08819779: the start is told `why`, which its callers read from the state's pull
request. -/
def oweRerunOld (st : Stepping) (ti : Nat) (why : String) : Stepping :=
  let t := st.s.tasks.getD ti default
  match t.reruns.head? with
  | none => st
  | some place =>
    if (stepAt t place).2 && standing t == Merging then
      { rerunStart (forgetRunningAgent st t.id) { t with «at» := place } (stepAt t place).1 (claimOf st.s t place)
          (rerunWords t why) with s.tasks := st.s.tasks }
    else st

/-- The copy's `rerunPassed`, the next stale step's start told the reason the state's pull request records
(`oweRerunOld`). -/
def rerunPassedOld (st : Stepping) (ti : Nat) (place : Int64) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.reruns.head? != some place then return st
  let t := { t with reruns := t.reruns.drop 1 }
  let t := if t.reruns.isEmpty then withoutReruns t else t
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := forgetRunningAgent st t.id
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  let (step, ok) := stepAt t t.«at»
  if ok && takesMergeNow st.s t then
    return takeMerge st t step (claimOf st.s t t.«at») default
  return tellMerger (oweRerunOld st ti st.s.pullRequest.resetWhy) ti

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for new work (`core/workflow/approval.go:252` at 08819779). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- `resetBy`'s words for a dismissal. -/
def dismissedWhy : String := "a review was dismissed"

/-- Task `a` at its merge, the tester's and the reviewer's steps owed again for a new commit, the tester's rerun of entry
2 running; the state's pull request `acme/app#7` open at `h2`, the approval reading no, recording `loaded` as its reason,
the merger told to hold. -/
def testerRerun (loaded : String) : Stepping :=
  stepping { issue [{ task "a" line 4 with reruns := [2, 3], rerunWhy := newWorkWhy }]
      [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1, run "a" 2 Tester 2] with
    pullRequest := { pull "h2" MergeStateClean with base := "main", resetWhy := loaded, mergerTold := "hold@h2" } }

/-- The tester's rerun of entry 2, passed. -/
def testerPass : StepRecord :=
  { (default : StepRecord) with task := "a", place := 2, role := Tester, claim := "LEG-7/" ++ Tester, entry := 2 }

/-- The reviewer's start at 3 owed among `effects`, told `why`. -/
def toldAt3 (effects : List Effect) (why : String) : Bool :=
  effects.any fun f => f.kind == EffectOweTask && f.owe.place == 3 && f.owe.reason == rerunWords (task "a" line 4) why

/-- 08819779: after the tester's rerun passes, the reviewer's start is told the task's own reason. -/
def ToldOwnWhy (rp : Stepping → Nat → Int64 → StepRecord → Stepping) : Prop :=
  toldAt3 (rp (testerRerun "") 0 2 testerPass).effects newWorkWhy = true

/-- The fault fires: the old pass tells the reviewer's start the empty reason of the loaded pull request. -/
theorem fires :
    toldAt3 (rerunPassedOld (testerRerun "") 0 2 testerPass).effects newWorkWhy = false ∧
      toldAt3 (rerunPassedOld (testerRerun "") 0 2 testerPass).effects "" = true := by
  decide +kernel

/-- CLOSED: `ToldOwnWhy` refuses the old pass. -/
theorem refutes : ¬ ToldOwnWhy rerunPassedOld := fun h => absurd (h.symm.trans fires.1) (by decide)

/-- The control: the copy meets `ToldOwnWhy`. -/
theorem control : ToldOwnWhy rerunPassed := by
  unfold ToldOwnWhy
  decide +kernel

/-- The control where the loaded pull request records a dismissal's reason: the copy's start names the task's own, the
old pass's the dismissal. -/
theorem control_here :
    toldAt3 (rerunPassed (testerRerun dismissedWhy) 0 2 testerPass).effects newWorkWhy = true ∧
      toldAt3 (rerunPassedOld (testerRerun dismissedWhy) 0 2 testerPass).effects dismissedWhy = true := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunToldLoadedWhy.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunToldLoadedWhy.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunToldLoadedWhy.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RerunToldLoadedWhy.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RerunToldLoadedWhy
