import Cores.Daemon.WorkflowRun

/-!
# Acceptance defect: `WorkflowOwnerTold` does not state "an owner is told once"

`WorkflowOwnerTold`'s docstring (`WorkflowProofs.lean:242-243`, and the module header at 26-27): "Every owner notice is of that
case: no other event tells an owner, and an owner is told once"; `table.go:23-25`: "an owner check of
an entry whose work point came tells its owner, once". The statement's two clauses read the entry's
`workDue` and `ownerTold` flags in the state before the step, which the route itself writes, and
no routed statement keeps those flags (`Entry.fixed` holds neither). The table's `EffectsEmitted`
states the "once" (clause 7: "from the empty table, no two steps answer the same act of the same
entry"); no statement over the composed step does.

`tellAgain` is `stepWorkflow`, except that after each step every entry's `workDue` and `ownerTold`
are false again. Its effects are the copy's, so it satisfies `WorkflowOwnerTold` (`tell_again_owner_told`)
by the copy's own proof. On the planner's pass and two runner events of the implementer's work
point, the copy tells the architect once; `tellAgain` tells the architect at each
(`tell_again_control`). (R8's runner applies each stored point event once, so a second work point
event needs a repeated point; the docstring's claim is still not what the statement states.)
-/

namespace AccCore.RouteTellAgain

open Daemon Core WorkflowWitness

def untold (x : Entry) : Entry := { x with workDue := false, ownerTold := false }

def tellAgain (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ({ (stepWorkflow l s e).1 with table := { (stepWorkflow l s e).1.table with
      entries := (stepWorkflow l s e).1.table.entries.map untold } }, (stepWorkflow l s e).2)

theorem tell_again_owner_told : WorkflowOwnerTold tellAgain :=
  fun l s e hinv => workflow_owner_told_at_check l s e hinv

def workAgain : WorkflowEvent := workflowTableEvent (pointEvent 120200 WorkflowWitness.passedRef pointWork)

def twice : List WorkflowEvent := [passed, workAgain, workAgain]

def owners (R : RouteFn) (i : Nat) : List (ID × String) :=
  ((wfEffectsAt R defaultLimits opening twice i).filter
    (fun f => f.part == partTable && f.table.kind == "owner_notice")).map (fun f => (f.table.ref, f.table.to))

theorem tell_again_control :
    owners stepWorkflow 1 = [(WorkflowWitness.passedRef, "L-1/architect")] ∧ owners stepWorkflow 2 = [] ∧
    owners tellAgain 1 = [(WorkflowWitness.passedRef, "L-1/architect")] ∧
    owners tellAgain 2 = [(WorkflowWitness.passedRef, "L-1/architect")] := by
  decide

/-- info: 'AccCore.RouteTellAgain.tell_again_owner_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_again_owner_told
/-- info: 'AccCore.RouteTellAgain.tell_again_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_again_control

end AccCore.RouteTellAgain
