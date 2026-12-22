import Cores.Workflow.Witnesses.Round

/-!
# EntryBindsNoMerge: a task that enters its merge leaves it bound to no pull request

The planted fault of `enter` before S3's Go 08819779 (f1, 9bea3468; Go `enter`, `core/workflow/step.go:417-456`, and
`bindMergePull`, `core/workflow/approval.go:286-294` at 08819779): a task that entered its merge started its merger's
step and bound the merge to nothing, so which pull request the merge stood on was never recorded, and a later
replacement of that pull request was no replacement (`replacedAtMerge` reads the binding): the replacement inherited
the approval. Since 08819779 a task that enters its merge is bound to its own open pull request there, where it is bound
to none (`bindMergePull`), whether or not its merger's start is held, and the task is read again after the bind.

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it enters its merge, its own pull request
`acme/app#7` open at `h2`, its merge bound to none.

- `EntryBindsMerge`: the entry binds the merge to `acme/app#7` at `h2`.
- `fires`: the old `enter` leaves it bound to none, the merger's start owed. `refutes`: it breaks `EntryBindsMerge`.
- `control`: the copy meets it. `control_here`: the copy owes the merger's start as before; an entry whose own pull
  request merged binds nothing, nor does the entry of a step that is not the merge.
-/

namespace Workflow.Faults.EntryBindsNoMerge

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `enter` before 08819779: no binding of the merge. -/
def enterOld (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart st t movedBack carried reason ended
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason } st.«at»
    return tellEnded st ended
  return afterEntry (enterReady st t step claim movedBack carried reason ended false default) t step

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- Task `a` at `place`, its own pull request `acme/app#7` in `state` at `h2`, its merge bound to none. -/
def entering (place : Int64) (state : String) : Task :=
  { task "a" line place with pullState := state, pullHead := "h2", pullRepo := "acme/app", pullNumber := 7 }

/-- The stepping holding `t`, the runs of the first pass, the state's pull request `acme/app#7` open at `h2`, approved
there. -/
def holding (t : Task) : Stepping :=
  stepping { issue [t] [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1] with
    pullRequest := { pull "h2" MergeStateClean with base := "main", approval := { yes := true, head := "h2" } } }

/-- The merge binding of each task of `st`. -/
def bindings (st : Stepping) : List (Int64 × String) := st.s.tasks.map fun u => (u.mergePull, u.mergePullHead)

/-- The merger's start at 4 owed among `st`'s effects. -/
def mergerOwed (st : Stepping) : Bool := st.effects.any fun f => f.kind == EffectOweTask && f.owe.place == 4

/-- 08819779: the entry into the merge binds it to the task's own open pull request. -/
def EntryBindsMerge (en : Stepping → Task → Bool → Handoff → String → Notice → Stepping) : Prop :=
  bindings (en (holding (entering 4 PullRequestOpen)) (entering 4 PullRequestOpen) false default "" default) =
    [(7, "h2")]

/-- The fault fires: the old `enter` owes the merger's start and leaves the merge bound to none. -/
theorem fires :
    bindings (enterOld (holding (entering 4 PullRequestOpen)) (entering 4 PullRequestOpen) false default "" default) =
        [(0, "")] ∧
      mergerOwed (enterOld (holding (entering 4 PullRequestOpen)) (entering 4 PullRequestOpen) false default "" default)
        = true := by
  decide +kernel

/-- CLOSED: `EntryBindsMerge` refuses the old `enter`. -/
theorem refutes : ¬ EntryBindsMerge enterOld := fun h => absurd (h.symm.trans fires.1) (by decide +kernel)

/-- The control: the copy meets `EntryBindsMerge`. -/
theorem control : EntryBindsMerge enter := by
  unfold EntryBindsMerge
  decide +kernel

/-- The control on the start and the other entries: the copy owes the merger's start; an entry into the merge whose own
pull request merged binds nothing, nor does the entry of the reviewer's step (3). -/
theorem control_here :
    mergerOwed (enter (holding (entering 4 PullRequestOpen)) (entering 4 PullRequestOpen) false default "" default) =
        true ∧
      bindings (enter (holding (entering 4 PullRequestMerged)) (entering 4 PullRequestMerged) false default "" default) =
        [(0, "")] ∧
      bindings (enter (holding (entering 3 PullRequestOpen)) (entering 3 PullRequestOpen) false default "" default) =
        [(0, "")] := by
  decide +kernel

/-- info: 'Workflow.Faults.EntryBindsNoMerge.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.EntryBindsNoMerge.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.EntryBindsNoMerge.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.EntryBindsNoMerge.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.EntryBindsNoMerge
