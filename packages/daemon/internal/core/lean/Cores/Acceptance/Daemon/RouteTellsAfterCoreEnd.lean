import Cores.Daemon.WorkflowProofs
import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.Faults.RouteTellAnyway

/-!
# Acceptance defect: the routed owner rule lets the work point tell the owner of an ended obligation

R7: at the work point "the composed step first gives the core that opened the obligation a
work-point event naming it, and applies that core's step, its `Close` or `Moot` included; only
then, if the obligation is still open, it tells its owner". `WorkflowOwnerTold`'s first clause is
"the owner is told, or the core's answer ends the entry"; it never says the owner is not told when
the core ends it. Its second clause asks only that an owner notice comes at a work point event of
an entry that was not yet due.

`tellAnyway` is `stepWorkflow`, except that at a work point event where the step told nobody (so the
core's answer ended the entry) it tells the owner anyway. It satisfies all six routed statements.
`tells_after_core_closed` is the free run of `Faults/WorkflowStart.lean`: the agent is free, the core
closes the start as started at its work point, `stepWorkflow` tells nobody and `tellAnyway` tells the
architect. Only the fixed-sequence check `startCases` (a regression case, not a statement of R9)
covers this, for the start kind and these two runs.

`WorkflowOwnerTold` now states R7's rule as an equivalence: the owner is told exactly when the
core's answer does not end the entry, and every owner notice is of that case.
`tellAnyway_rejected` restates `tellAnyway_satisfies_all` as its negation; `tellAnyway` is the
registered planted fault of `Faults/RouteTellAnyway.lean` (`tellAnyway_eq`).
-/

namespace AcceptDaemon.RouteTells

open Daemon Core

def toldInStep (fs : List WorkflowEffect) : Bool :=
  fs.any fun f => f.part == partTable && f.table.kind == "owner_notice"

/-- The entry of a work point event the step answered without telling its owner. -/
def tellCase (s : WorkflowState) (e : WorkflowEvent) (fs : List WorkflowEffect) : Option Entry :=
  match find? e.table.ref s.table.entries with
  | some x =>
    if e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointWork ∧
        x.workPoint ≤ e.table.at_ ∧ x.workDue = false ∧ x.ownerTold = false ∧ toldInStep fs = false then
      some x
    else none
  | none => none

theorem tellCase_some {s : WorkflowState} {e : WorkflowEvent} {fs : List WorkflowEffect} {x : Entry}
    (h : tellCase s e fs = some x) :
    find? e.table.ref s.table.entries = some x ∧ e.part = partTable ∧ e.table.kind = "point" ∧
      e.table.point = pointWork ∧ x.workPoint ≤ e.table.at_ ∧ x.workDue = false := by
  unfold tellCase at h
  split at h
  · rename_i y hy
    split at h
    · rename_i hc
      cases h
      exact ⟨hy, hc.1, hc.2.1, hc.2.2.1, hc.2.2.2.1, hc.2.2.2.2.1⟩
    · cases h
  · cases h

def tellAnyway (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  match tellCase s e (stepWorkflow l s e).2 with
  | some x =>
    ((stepWorkflow l s e).1, (stepWorkflow l s e).2 ++
      [ofTable { id := (stepWorkflow l s e).1.table.lastEffect + 1, kind := "owner_notice",
                 ref := e.table.ref, to := x.owner }])
  | none => stepWorkflow l s e

theorem tellAnyway_fst (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    (tellAnyway l s e).1 = (stepWorkflow l s e).1 := by
  unfold tellAnyway; split <;> rfl

theorem tellAnyway_effects (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (f : WorkflowEffect)
    (hf : f ∈ (tellAnyway l s e).2) :
    f ∈ (stepWorkflow l s e).2 ∨ ∃ x, tellCase s e (stepWorkflow l s e).2 = some x ∧
      f = ofTable { id := (stepWorkflow l s e).1.table.lastEffect + 1, kind := "owner_notice",
                    ref := e.table.ref, to := x.owner } := by
  unfold tellAnyway at hf
  split at hf
  · rename_i x hx
    rcases List.mem_append.mp hf with hf | hf
    · exact Or.inl hf
    · exact Or.inr ⟨x, hx, List.mem_singleton.mp hf⟩
  · exact Or.inl hf

theorem tellAnyway_keeps (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (f : WorkflowEffect)
    (hf : f ∈ (stepWorkflow l s e).2) : f ∈ (tellAnyway l s e).2 := by
  unfold tellAnyway
  split
  · exact List.mem_append.mpr (Or.inl hf)
  · exact hf

theorem tellAnyway_eq : tellAnyway = Daemon.Faults.RouteTellAnyway.tellAnyway := rfl

theorem tellAnyway_rejected :
    ¬ (WorkflowCreated tellAnyway ∧ WorkflowKept tellAnyway ∧ WorkflowOwnerTold tellAnyway ∧
      WorkflowOutageHolds tellAnyway ∧ WorkflowNoticeKept tellAnyway ∧
      WorkflowNoticeCarried tellAnyway) := by
  rintro ⟨-, -, h, -⟩
  rw [tellAnyway_eq] at h
  exact Daemon.Faults.RouteTellAnyway.tell_anyway_breaks_workflow_owner_told_at_check h

open Daemon.Faults.WorkflowStart in
/-- The free run: the start's agent is free when the start's work point comes. -/
def freeState : WorkflowState := ((run stepWorkflow [implemented, testedB]).headD (initial, [])).1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
open Daemon.Faults.WorkflowStart in
theorem tells_after_core_closed :
    (find? ref freeState.table.entries).map (fun x => (x.workDue, x.ownerTold)) = some (false, false) ∧
    (answer freeState point).any (fun f => f.kind == Workflow.EffectClose && closeID f.close == ref) = true ∧
    (find? ref (stepWorkflow defaultLimits freeState point).1.table.entries).isNone = true ∧
    toldInStep (stepWorkflow defaultLimits freeState point).2 = false ∧
    ((tellAnyway defaultLimits freeState point).2.filter fun f =>
      f.part == partTable && f.table.kind == "owner_notice").map (fun f => (f.table.ref, f.table.to)) =
      [(ref, owner)] := by
  decide +kernel

/-- info: 'AcceptDaemon.RouteTells.tellAnyway_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellAnyway_rejected
/--
info: 'AcceptDaemon.RouteTells.tells_after_core_closed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms tells_after_core_closed
/-- info: 'AcceptDaemon.RouteTells.tellCase_some' does not depend on any axioms -/
#guard_msgs in #print axioms tellCase_some
/--
info: 'AcceptDaemon.RouteTells.tellAnyway_fst' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms tellAnyway_fst
/--
info: 'AcceptDaemon.RouteTells.tellAnyway_effects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms tellAnyway_effects
/--
info: 'AcceptDaemon.RouteTells.tellAnyway_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms tellAnyway_keeps
/--
info: 'AcceptDaemon.RouteTells.tellAnyway_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms tellAnyway_eq

end AcceptDaemon.RouteTells
