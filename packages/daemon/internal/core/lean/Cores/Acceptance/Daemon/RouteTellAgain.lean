import Cores.Daemon.WorkflowOnce

/-! The acceptance review at 4426a10b6bae (F3, `RouteTellAgain.lean` on `infra-6532/accept-core`):
"an owner is told once" (`table.go:23-25`) was in `WorkflowOwnerTold`'s docstring but not in a
statement: `WorkflowOwnerTold` reads the entry's `workDue` and `ownerTold` flags before the step,
which the route itself writes. `tellAgain` is `stepWorkflow`, except that after each step every
entry's `workDue` and `ownerTold` are false again. Its effects are the copy's, so it meets
`WorkflowOwnerTold` (`tell_again_owner_told`). On the planner's pass and two runner events of the
implementer's work point, the copy tells the architect once and `tellAgain` at each
(`tell_again_control`). `WorkflowActsOnce`, which reads the answers of a run, refuses it
(`tellAgain_rejected`). -/

namespace AcceptDaemon.RouteTellAgain

open Daemon Core WorkflowWitness

def untold (x : Entry) : Entry := { x with workDue := false, ownerTold := false }

def tellAgain (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ({ (stepWorkflow l s e).1 with table := { (stepWorkflow l s e).1.table with
      entries := (stepWorkflow l s e).1.table.entries.map untold } }, (stepWorkflow l s e).2)

theorem tell_again_owner_told : WorkflowOwnerTold tellAgain :=
  fun l s e hinv => workflow_owner_told_at_check l s e hinv

def workAgain : WorkflowEvent := workflowTableEvent (pointEvent 120200 passedRef pointWork)

/-- The planner's pass, then the implementer's work point event twice; each beside the empty outage
row, the row each step before it leaves (no step of the run joins an item). -/
def twice : List (OutageRow × WorkflowEvent) :=
  [(OutageRow.empty, passed), (OutageRow.empty, workAgain), (OutageRow.empty, workAgain)]

def owners (R : RouteFn) (i : Nat) : List (ID × String) :=
  ((wfEffectsAt R defaultLimits opening twice i).filter
    (fun f => f.part == partTable && f.table.kind == "owner_notice")).map (fun f => (f.table.ref, f.table.to))

/-- Control: the copy tells the architect at the first work point event only, `tellAgain` at both. -/
theorem tell_again_control :
    owners stepWorkflow 1 = [(passedRef, "L-1/architect")] ∧ owners stepWorkflow 2 = [] ∧
    owners tellAgain 1 = [(passedRef, "L-1/architect")] ∧
    owners tellAgain 2 = [(passedRef, "L-1/architect")] := by
  decide

/-- `WorkflowActsOnce` refuses `tellAgain`: from the empty table, steps 1 and 2 of `twice` both
answer an `owner_notice` of the implementer's obligation. -/
theorem tellAgain_rejected : ¬ WorkflowActsOnce tellAgain := by
  intro h
  have hf : ∃ f ∈ wfEffectsAt tellAgain defaultLimits opening twice 1, f.part = partTable ∧
      f.table.kind = "owner_notice" ∧ f.table.ref = passedRef := by decide
  have hg : ∃ g ∈ wfEffectsAt tellAgain defaultLimits opening twice 2, g.part = partTable ∧
      g.table.kind = "owner_notice" ∧ g.table.ref = passedRef := by decide
  obtain ⟨f, hf, hfp, hfk, hfr⟩ := hf
  obtain ⟨g, hg, hgp, hgk, hgr⟩ := hg
  exact h.2 defaultLimits opening twice 1 2 f g rfl (by decide) hf hg hfp hgp
    (Or.inl hfk) (by rw [hgk, hfk]) (by rw [hgr, hfr])

/-- info: 'AcceptDaemon.RouteTellAgain.tell_again_owner_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_again_owner_told
/-- info: 'AcceptDaemon.RouteTellAgain.tell_again_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_again_control
/-- info: 'AcceptDaemon.RouteTellAgain.tellAgain_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellAgain_rejected

end AcceptDaemon.RouteTellAgain
