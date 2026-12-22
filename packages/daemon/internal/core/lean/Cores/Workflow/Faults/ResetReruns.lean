import Cores.Workflow.StaleGate
import Cores.Workflow.ResetRerun

/-!
# ResetReruns: what a reset owes while a step runs again in place at the merge

Five planted faults of the reset of the approval and of a new commit at the merge (Go `core/workflow/approval.go` at
CoreDeletions' 84c51654, `rerunAgain`, `rerunDelivered` and `resetOn`; LEGION 2026-12-20 07:20:53Z: a run's report counts
only for the commit that run reviewed), one for each case of Go's `approval_reset_rerun_test.go`, each refuting a property
of `ResetRerun.lean`. Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge.

- `refutes_newCommit` (TestANewCommitDuringARerunSupersedesTheRunOfTheOldCommit; `NewCommitOwesRerun`): `resetOn` with no
  branch for a new commit where the approval already reads no owes nothing.
- `refutes_keeps` (TestAResetWithNoNewCommitKeepsTheRunInFlight; `ResetKeepsDelivered`): a reset with no new commit that
  always owes the first rerun owes a second start where its delivered run reviewed the commit that stands.
- `refutes_idleOnly` (TestAResetWhileARerunRunsOwesTheNewHeadOfTheReruns; `ResetOwesUndelivered`): the reset that owes
  only where no step ran again owes nothing at the new head of the reruns.
- `refutes_readAfterOwed` (TestAResetWhileTheHeadIsOwedOwesItAgain) and `refutes_readAfterHeld`
  (TestAResetWhileTheHeadIsHeldHoldsItAgain; both `ResetOwesUndelivered`): 9dc5c44d's `rerunAgain`, which reads
  `rerunDelivered` after the withdrawal and reads no held start, takes the withdrawn start for a delivered one.

Each `fires_*` is the planted fault on its state, `control_*` the copy meeting the property, `control_*_here` the copy on
the same state.
-/

namespace Workflow.Faults.ResetReruns

open Workflow Workflow.StaleGate Workflow.ResetRerun
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull approval stepping)

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- Task `a` at its merge, its stale steps `reruns`, the runs `runs`, the starts owed `owed` and held `waiters`, its own
pull request open at `h2`, its approval `yes`. -/
def here (yes : Bool) (reruns : List Int64) (runs : List Run) (owed : List Owed) (waiters : List AgentWaiter) :
    Stepping :=
  stepping { issue [{ task "a" line 4 with reruns }] runs with
    pullRequest := { pull "h2" MergeStateClean with approval := approval yes, base := "main" },
    owed, agentWaiters := waiters }

/-- The runs of the first pass: the implementer's, the tester's and the reviewer's, each of entry 1. -/
def runs : List Run := [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1]

/-- The reset of the approval through a rerun function: the copy's `resetApproval` (at c2101c3a: the whole approval
cleared, the reruns run only at the merge) with `rerun` in place of `rerunAgain`. -/
def resetWith (rerun : Stepping → Nat → String → List Int64 → Bool → Stepping) (st : Stepping) (ti : Nat)
    (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  if !st.s.pullRequest.approval.yes then st
  else
    let reset := { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
    if standing (st.s.tasks.getD ti default) == Merging then rerun reset ti why stale newCommit else reset

def dismissed : String := "a review was dismissed"

/-! ## TestANewCommitDuringARerunSupersedesTheRunOfTheOldCommit -/

/-- `resetOn` before 84c51654: where the approval reads no, a new commit changes nothing. -/
def resetOnNoCommitBranch (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | some (why, testing) =>
    Workflow.resetApproval st ti why (stalePlaces st.s (st.s.tasks.getD ti default) testing) testing
  | none => st

/-- A new commit `h2` after `h1`, carrying new work. -/
def newCommit : OwnEvent :=
  .change { pull "h1" MergeStateClean with base := "main" } { pull "h2" MergeStateClean with base := "main" } true

/-- `resetBy`'s words for new work, since S3's Go c2101c3a (`core/workflow/approval.go:248`). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- The approval reads no, the reviewer runs again at 3; a new commit comes. -/
def noApproval : Stepping := here false [3] runs [] []

/-- The fault fires: the new commit makes the tester's step at 2 stale ahead of the reviewer's, and the planted `resetOn`
owes no start of it. -/
theorem fires_newCommit :
    resetBy newCommit = some (newWorkWhy, true) ∧ 0 < noApproval.s.tasks.length ∧
    standing (noApproval.s.tasks.getD 0 default) = Merging ∧ (noApproval.s.tasks.getD 0 default).reruns ≠ [] ∧
    noApproval.s.pullRequest.approval.yes = false ∧
    (joinReruns (noApproval.s.tasks.getD 0 default)
      (stalePlaces noApproval.s (noApproval.s.tasks.getD 0 default) true)).head? = some 2 ∧
    (stepAt (noApproval.s.tasks.getD 0 default) 2).2 = true ∧
    (stepAt (noApproval.s.tasks.getD 0 default) 2).1.phase ≠ Merging ∧
    (noApproval.s.tasks.getD 0 default).id = "a" ∧
    ¬ OwesRerunAt (resetOnNoCommitBranch noApproval 0 newCommit).effects "a" 2 := by
  decide +kernel

/-- CLOSED: `NewCommitOwesRerun` refuses a `resetOn` with no branch for a new commit where the approval reads no. -/
theorem refutes_newCommit : ¬ NewCommitOwesRerun resetOnNoCommitBranch := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := fires_newCommit
  have e := h noApproval 0 newCommit newWorkWhy 2 h1 h2 h3 h4 h5 h6 h7 h8
  rw [h9] at e
  exact h10 e

theorem control_newCommit : NewCommitOwesRerun Workflow.resetOn := resetOn_owes_newCommit

theorem control_newCommit_here : OwesRerunAt (Workflow.resetOn noApproval 0 newCommit).effects "a" 2 := by
  decide +kernel

/-! ## TestAResetWithNoNewCommitKeepsTheRunInFlight -/

/-- A rerun that withdraws and always owes the first place again, its reruns owed for `why` (`Task.rerunWhy`, which
`oweRerun` tells since 08819779). -/
def rerunAlways (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (_newCommit : Bool) : Stepping :=
  let before := st.s.tasks.getD ti default
  let st := supersedeReruns st before
  let st := { st with s.tasks :=
    putTask st.s.tasks ti { before with reruns := joinReruns before stale, rerunWhy := why } }
  tellMerger (oweRerun st ti) ti

/-- The approval reads yes, the reviewer runs again at 3, its run of entry 1 delivered; a dismissal resets. -/
def inFlight : Stepping := here true [3] runs [] []

/-- The fault fires: the reviewer's run at 3 was delivered at the commit that stands, and the planted reset owes it
again. -/
theorem fires_keeps :
    inFlight.effects = [] ∧ (joinReruns (inFlight.s.tasks.getD 0 default) [3]).head? = some 3 ∧
    3 ∈ (inFlight.s.tasks.getD 0 default).reruns ∧
    rerunDelivered inFlight.s (inFlight.s.tasks.getD 0 default) 3 = true ∧
    (inFlight.s.tasks.getD 0 default).id = "a" ∧
    OwesRerunAt (resetWith rerunAlways inFlight 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- CLOSED: `ResetKeepsDelivered` refuses a reset that owes a delivered rerun again with no new commit. -/
theorem refutes_keeps : ¬ ResetKeepsDelivered (resetWith rerunAlways) := fun h => by
  obtain ⟨h0, h1, h2, h3, h4, h5⟩ := fires_keeps
  obtain ⟨l, hl, hn⟩ := h inFlight 0 dismissed [3] 3 h1 h2 h3
  rw [h0, List.nil_append] at hl
  rw [h4, ← hl] at hn
  exact hn h5

theorem control_keeps : ResetKeepsDelivered Workflow.resetApproval := resetApproval_keeps_delivered

theorem control_keeps_here : ¬ OwesRerunAt (Workflow.resetApproval inFlight 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-! ## TestAResetWhileARerunRunsOwesTheNewHeadOfTheReruns -/

/-- The rerun before Main's ruling of 2026-12-20 06:16Z: it owes the first rerun only where none ran. Its reruns are
owed for `why` (`Task.rerunWhy`, which `oweRerun` tells since 08819779). -/
def rerunIdleOnly (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (_newCommit : Bool) : Stepping :=
  let before := st.s.tasks.getD ti default
  let st := { st with s.tasks :=
    putTask st.s.tasks ti { before with reruns := joinReruns before stale, rerunWhy := why } }
  let st := if before.reruns.isEmpty then oweRerun st ti else st
  tellMerger st ti

/-- The fault fires: a new commit makes the tester's step at 2 the new head of the reruns, and the planted reset owes no
start of it. -/
theorem fires_idleOnly :
    0 < inFlight.s.tasks.length ∧ standing (inFlight.s.tasks.getD 0 default) = Merging ∧
    inFlight.s.pullRequest.approval.yes = true ∧
    (joinReruns (inFlight.s.tasks.getD 0 default) [2, 3]).head? = some 2 ∧
    (stepAt (inFlight.s.tasks.getD 0 default) 2).2 = true ∧
    (stepAt (inFlight.s.tasks.getD 0 default) 2).1.phase ≠ Merging ∧
    (true = true ∨ 2 ∉ (inFlight.s.tasks.getD 0 default).reruns ∨
      rerunDelivered inFlight.s (inFlight.s.tasks.getD 0 default) 2 = false) ∧
    (inFlight.s.tasks.getD 0 default).id = "a" ∧
    ¬ OwesRerunAt (resetWith rerunIdleOnly inFlight 0 newWorkWhy [2, 3] true).effects "a" 2 := by
  decide +kernel

/-- CLOSED: `ResetOwesUndelivered` refuses a reset that owes only where no step ran again. -/
theorem refutes_idleOnly : ¬ ResetOwesUndelivered (resetWith rerunIdleOnly) := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ := fires_idleOnly
  have e := h inFlight 0 newWorkWhy [2, 3] true 2 h1 h2 h3 h4 h5 h6 h7
  rw [h8] at e
  exact h9 e

theorem control_idleOnly : ResetOwesUndelivered Workflow.resetApproval := resetApproval_owes_undelivered

theorem control_idleOnly_here :
    OwesRerunAt (Workflow.resetApproval inFlight 0 newWorkWhy [2, 3] true).effects "a" 2 := by
  decide +kernel

/-! ## TestAResetWhileTheHeadIsOwedOwesItAgain and TestAResetWhileTheHeadIsHeldHoldsItAgain -/

/-- 9dc5c44d's `rerunDelivered`: it reads no held start. -/
def rerunDeliveredNoWait (s : State) (t : Task) (place : Int64) : Bool :=
  let (step, ok) := stepAt t place
  if !ok then false
  else
    let (run, ran) := entryRun s.runs t.id place step.role
    ran && run.given &&
      !s.owed.any (fun o => o.task == t.id && o.place == place && o.role == step.role && o.entry == run.entry)

/-- 9dc5c44d's `rerunAgain`: whether the head's run was delivered is read after the withdrawal. Its reruns are owed for
`why` (`Task.rerunWhy`, which `oweRerun` tells since 08819779). -/
def rerunReadAfter (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  let before := st.s.tasks.getD ti default
  let st := supersedeReruns st before
  let joined := joinReruns before stale
  let st := { st with s.tasks := putTask st.s.tasks ti { before with reruns := joined, rerunWhy := why } }
  let owes := match joined.head? with
    | none => true
    | some first => newCommit || !before.reruns.contains first || !rerunDeliveredNoWait st.s before first
  let st := if owes then oweRerun st ti else st
  tellMerger st ti

/-- The reviewer's rerun at 3 owed and not delivered: its run of entry 2 put, its start owed. -/
def headOwed : Stepping :=
  here true [3] (runs ++ [run "a" 3 Reviewer 2])
    [{ effect := 9, claim := "LEG-7/" ++ Reviewer, task := "a", place := 3, role := Reviewer, entry := 2 }] []

/-- The fault fires: the reviewer's start at 3 is owed, not delivered, and the planted reset withdraws it and owes it
no more. -/
theorem fires_readAfterOwed :
    0 < headOwed.s.tasks.length ∧ standing (headOwed.s.tasks.getD 0 default) = Merging ∧
    headOwed.s.pullRequest.approval.yes = true ∧
    (joinReruns (headOwed.s.tasks.getD 0 default) [3]).head? = some 3 ∧
    (stepAt (headOwed.s.tasks.getD 0 default) 3).2 = true ∧
    (stepAt (headOwed.s.tasks.getD 0 default) 3).1.phase ≠ Merging ∧
    (false = true ∨ 3 ∉ (headOwed.s.tasks.getD 0 default).reruns ∨
      rerunDelivered headOwed.s (headOwed.s.tasks.getD 0 default) 3 = false) ∧
    (headOwed.s.tasks.getD 0 default).id = "a" ∧
    ¬ OwesRerunAt (resetWith rerunReadAfter headOwed 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- CLOSED: `ResetOwesUndelivered` refuses 9dc5c44d's rerun at an owed head. -/
theorem refutes_readAfterOwed : ¬ ResetOwesUndelivered (resetWith rerunReadAfter) := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ := fires_readAfterOwed
  have e := h headOwed 0 dismissed [3] false 3 h1 h2 h3 h4 h5 h6 h7
  rw [h8] at e
  exact h9 e

theorem control_readAfterOwed : ResetOwesUndelivered Workflow.resetApproval := resetApproval_owes_undelivered

theorem control_readAfterOwed_here :
    OwesRerunAt (Workflow.resetApproval headOwed 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- The reviewer's rerun at 3 held for its agent, of the state's generation. -/
def heldWaiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3
    task := "a"
    place := 3
    role := Reviewer
    claim := "LEG-7/" ++ Reviewer
    episode := 9 }

def headHeld : Stepping := here true [3] runs [] [heldWaiter]

/-- The fault fires: the reviewer's start at 3 is held for its agent, and the planted reset withdraws it and holds it no
more. -/
theorem fires_readAfterHeld :
    0 < headHeld.s.tasks.length ∧ standing (headHeld.s.tasks.getD 0 default) = Merging ∧
    headHeld.s.pullRequest.approval.yes = true ∧
    (joinReruns (headHeld.s.tasks.getD 0 default) [3]).head? = some 3 ∧
    (stepAt (headHeld.s.tasks.getD 0 default) 3).2 = true ∧
    (stepAt (headHeld.s.tasks.getD 0 default) 3).1.phase ≠ Merging ∧
    (false = true ∨ 3 ∉ (headHeld.s.tasks.getD 0 default).reruns ∨
      rerunDelivered headHeld.s (headHeld.s.tasks.getD 0 default) 3 = false) ∧
    (headHeld.s.tasks.getD 0 default).id = "a" ∧
    ¬ OwesRerunAt (resetWith rerunReadAfter headHeld 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- CLOSED: `ResetOwesUndelivered` refuses 9dc5c44d's rerun at a held head. -/
theorem refutes_readAfterHeld : ¬ ResetOwesUndelivered (resetWith rerunReadAfter) := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ := fires_readAfterHeld
  have e := h headHeld 0 dismissed [3] false 3 h1 h2 h3 h4 h5 h6 h7
  rw [h8] at e
  exact h9 e

theorem control_readAfterHeld : ResetOwesUndelivered Workflow.resetApproval := resetApproval_owes_undelivered

theorem control_readAfterHeld_here :
    OwesRerunAt (Workflow.resetApproval headHeld 0 dismissed [3] false).effects "a" 3 := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetReruns.refutes_newCommit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_newCommit
/-- info: 'Workflow.Faults.ResetReruns.control_newCommit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_newCommit
/-- info: 'Workflow.Faults.ResetReruns.refutes_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_keeps
/-- info: 'Workflow.Faults.ResetReruns.control_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_keeps
/-- info: 'Workflow.Faults.ResetReruns.refutes_idleOnly' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_idleOnly
/-- info: 'Workflow.Faults.ResetReruns.control_idleOnly' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_idleOnly
/-- info: 'Workflow.Faults.ResetReruns.refutes_readAfterOwed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_readAfterOwed
/-- info: 'Workflow.Faults.ResetReruns.refutes_readAfterHeld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_readAfterHeld

end Workflow.Faults.ResetReruns
