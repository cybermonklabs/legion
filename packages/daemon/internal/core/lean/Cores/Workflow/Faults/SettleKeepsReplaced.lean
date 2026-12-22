import Cores.Workflow.Witnesses.Round

/-!
# SettleKeepsReplaced: the settle starts the replaced pull request's reruns for its old reason

The planted fault of `oweCarriedReruns` before S3's Go 08819779 (f1, quality finding 1 of #11469; 9bea3468; Go
`oweCarriedReruns`, `core/workflow/settle.go:46-66` at 08819779; `TestASettleResetsATaskWhoseMergeAReplacementTook`,
`approval_replacement_test.go`): after a re-admission the settle started the first stale step a task carried at its
merge, told the reason of the pull request its merge stood on, even where its own pull request had since been replaced:
the replacement inherited the reruns and their reason and owed no review round of its own, and the merge stayed bound to
the replaced pull request. Since 08819779 a task whose merge a replacement took (`replacedAtMerge`) owes what the
replacement owes instead (`resetForReplacement`), whether or not something starts its old first rerun.

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge bound to `acme/app#7`, whose
row last stood at `h3`, the tester's step (2) carried stale for new work, no run raised in the new generation; its own
pull request is `acme/app#8`, open at `h3`, and the state holds `#8`. The settle runs.

- `SettleResetsReplaced`: the settle binds the merge to `#8`, the approval's reason is `replacedWhy`'s, and the review
  round (3) joins the tester's step in the reruns.
- `fires`: the old settle leaves the merge on `#7`, no reason and the reruns `[2]`. `refutes`: it breaks
  `SettleResetsReplaced`.
- `control`: the copy meets it. `control_here`: the copy's tester's start is told the replacement's reason; with the
  merge bound to `#8` already, the copy's settle starts the carried rerun told the task's own reason and joins nothing.
-/

namespace Workflow.Faults.SettleKeepsReplaced

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull)

/-- One task of the copy's `oweCarriedReruns` before 08819779: no case for a replacement. -/
def oweCarriedRerunOld (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  match t.reruns.head? with
  | none => st
  | some place =>
    if standing t != Merging || rerunStarted st.s t place then st
    else oweRerun st ti

/-- The copy's `oweCarriedReruns` before 08819779. -/
def oweCarriedRerunsOld (st : Stepping) : Stepping :=
  (List.range st.s.tasks.length).foldl oweCarriedRerunOld st

/-- The copy's `settle` with `oweCarriedRerunsOld`. -/
def settleOld (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st :=
    returnLacking (oweCarriedRerunsOld (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none))))
  (st.s, st.effects)

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for new work (`core/workflow/approval.go:252` at 08819779). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- `replacedWhy`'s words for task `a`. -/
def why : String := "pull request acme/app#8 replaced pull request acme/app#7 and holds no approval of its own"

/-- Task `a` at its merge bound to `bound`, whose row last stood at `h3`, the tester's step carried stale for new work,
no run raised; its own pull request `acme/app#8` open at `h3`, which the state holds. -/
def carried (bound : Int64) : State :=
  { issue [{ task "a" line 4 with reruns := [2], rerunWhy := newWorkWhy, pullState := PullRequestOpen, pullHead := "h3",
                                  pullRepo := "acme/app", pullNumber := 8, mergePull := bound, mergePullHead := "h3" }]
      [] with
    pullRequest := { pull "h3" MergeStateClean with number := 8, base := "main" } }

/-- What `SettleResetsReplaced` reads of an answer: the merge binding, the approval's reason and the reruns. -/
def read (out : State × List Effect) : List Int64 × String × List (List Int64) :=
  (out.1.tasks.map (·.mergePull), out.1.pullRequest.resetWhy, out.1.tasks.map (·.reruns))

/-- 08819779: the settle resets a task whose merge a replacement took. -/
def SettleResetsReplaced (se : State → Core.Time → State × List Effect) : Prop :=
  read (se (carried 7) 500) = ([8], why, [[2, 3]])

/-- The fault fires: the old settle leaves the merge on `#7`, no reason, and the reruns as they were. -/
theorem fires : read (settleOld (carried 7) 500) = ([7], "", [[2]]) := by
  decide +kernel

/-- CLOSED: `SettleResetsReplaced` refuses the old settle. -/
theorem refutes : ¬ SettleResetsReplaced settleOld := fun h => absurd (h.symm.trans fires) (by decide +kernel)

/-- The control: the copy meets `SettleResetsReplaced`. -/
theorem control : SettleResetsReplaced settle := by
  unfold SettleResetsReplaced
  decide +kernel

/-- The tester's start at 2 owed among `effects`, told `w`. -/
def toldAt2 (effects : List Effect) (w : String) : Bool :=
  effects.any fun f => f.kind == EffectOweTask && f.owe.place == 2 && f.owe.reason == rerunWords (task "a" line 4) w

/-- The control on the start, and on the merge bound to `#8` already: the copy tells the tester's start the
replacement's reason (the old settle the new work's); bound to `#8`, the copy's settle starts the carried rerun told
the task's own reason and joins nothing. -/
theorem control_here :
    toldAt2 (settle (carried 7) 500).2 why = true ∧ toldAt2 (settleOld (carried 7) 500).2 newWorkWhy = true ∧
      toldAt2 (settle (carried 8) 500).2 newWorkWhy = true ∧ read (settle (carried 8) 500) = ([8], "", [[2]]) := by
  decide +kernel

/-- Where `Faults/CarriedRerunsIdle.lean`'s `oweCarriedRerun_tasks` (`(oweCarriedRerun x j).s.tasks = x.s.tasks`) is
false since 08819779: the settle's pass resets a task whose merge a replacement took, which writes that task. -/
theorem old_oweCarriedRerun_tasks_false :
    (oweCarriedRerun { s := carried 7, effects := [], «at» := 500 } 0).s.tasks ≠ (carried 7).tasks := by
  decide +kernel

/-- info: 'Workflow.Faults.SettleKeepsReplaced.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.SettleKeepsReplaced.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SettleKeepsReplaced.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.SettleKeepsReplaced.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.SettleKeepsReplaced
