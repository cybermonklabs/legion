import Cores.Daemon.WorkflowAsked

/-!
Planted fault: the route closes a read, a join or a round only at its work point, as the first
design of LEGION 2026-12-17 22:45Z part (c) had it: after a step of the issue's core it reads none of
them. A read answered after its work point then stays open for good, and its outage item never ends,
against R7 ("The obligation closes at one of its work outcomes") and R14 ("The outage ends when no
obligation of it is open"). `workflow_asked_closed` refutes it: a settle of the issue finds the read
standing and the obligation stays. The control is that never-ending outage item: from the read's
obligation in outage item 1, the settle that finds the read standing ends item 1 in the copy, and
leaves it open in this route.
-/

namespace Daemon.Faults.RouteAskedAtWorkPointOnly

open Daemon Daemon.WorkflowWitness

/-- `core` with no end of a read, join or round after the core's step. -/
def core (l : Limits) (st : WorkflowRouting) (issue : String) (e : Workflow.Event) : WorkflowRouting :=
  let (i, found) := issueIndex st.s.issues issue
  if !found then st
  else
    let s := st.s.issues.getD i default
    let r := Workflow.step s e
    r.2.foldl (coreEffect l issue s.owner e.«at») { st with s := { st.s with issues := st.s.issues.set i r.1 } }

def workPoint (l : Limits) (st : WorkflowRouting) (at_ : Core.Time) (ref : ID) : WorkflowRouting :=
  let st :=
    if ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" then
      let (issue, cut) := Daemon.cut ref.subject
      if cut then core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode) else st
    else if ref.kind = ObligationRead ∨ ref.kind = ObligationJoin then
      let (issue, cut) := Daemon.cut ref.subject
      if cut then asked l st issue at_ ref else st
    else st
  give l st (ownerCheckEvent at_ ref)

def tableEffect (l : Limits) (at_ : Core.Time) (st : WorkflowRouting) (f : TableEffect) : WorkflowRouting :=
  if f.kind = "work_point" then workPoint l st at_ f.ref
  else { st with effects := st.effects ++ [ofTable f] }

def table (l : Limits) (st : WorkflowRouting) (e : TableEvent) : WorkflowRouting :=
  if e.kind = "point" then
    let r := stepTable l st.s.table e
    r.2.foldl (tableEffect l e.at_) { st with s := { st.s with table := r.1 } }
  else st

def atWorkPointOnly (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  let st : WorkflowRouting := { s, effects := [] }
  let st :=
    if e.part = partWorkflow then core l st e.issue e.workflow
    else if e.part = partTable then table l st e.table
    else st
  (st.s, st.effects)

theorem readAnswered_inv : Inv readAnswered.table :=
  workflow_keeps_inv defaultLimits gating gatedPass inv_empty

theorem at_work_point_only_breaks_workflow_asked_closed : ¬ WorkflowAskedClosed atWorkPointOnly := by
  intro h
  obtain ⟨x, hx⟩ : ∃ x, find? readRef readAnswered.table.entries = some x :=
    Option.isSome_iff_exists.mp (by decide +kernel)
  have hsteps : IssueSteps readAnswered readSettle "L-7" readSettle.workflow :=
    ⟨by decide +kernel, Or.inl ⟨rfl, rfl, rfl⟩⟩
  obtain ⟨g, hg⟩ : ∃ g, stepEnd (readAnswered.issues.getD (issueIndex readAnswered.issues "L-7").1 default)
      (Workflow.step (readAnswered.issues.getD
      (issueIndex readAnswered.issues "L-7").1 default) readSettle.workflow).1 readSettle.workflow
      (Workflow.step (readAnswered.issues.getD (issueIndex readAnswered.issues "L-7").1 default)
        readSettle.workflow).2 "L-7" readRef = some g :=
    Option.isSome_iff_exists.mp (by decide +kernel)
  have hgone := h defaultLimits readAnswered readSettle readAnswered_inv "L-7" readSettle.workflow hsteps
    readRef x g hx (by decide +kernel) hg
  have hheld : find? readRef (atWorkPointOnly defaultLimits readAnswered readSettle).1.table.entries ≠ none := by
    decide +kernel
  exact hheld hgone.1

/-- The read's obligation in outage item 1: the pass, then its outage point event at the point. -/
def inItem : WorkflowState :=
  wfStateAt stepWorkflow defaultLimits gating [gatedPass, workflowTableEvent (pointEvent 3880200 readRef pointOutage)] 2

/-- The same, the read standing. -/
def answeredInItem : WorkflowState := ⟨inItem.table, inItem.issues.map coveredRead⟩

/-- Control, the never-ending outage item: the read's obligation is item 1's only entry; the settle
that finds the read standing closes it and ends item 1 in the copy, and leaves it in item 1, still
open, in `atWorkPointOnly`. -/
theorem at_work_point_only_control :
    (find? readRef answeredInItem.table.entries).map (·.outage) = some 1 ∧
    answeredInItem.table.outage = 1 ∧
    ((stepWorkflow defaultLimits answeredInItem readSettle).2.filter
      (fun f => f.part == partTable && f.table.kind == "outage_end")).map (·.table.item) = [1] ∧
    (stepWorkflow defaultLimits answeredInItem readSettle).1.table.outage = 0 ∧
    ((atWorkPointOnly defaultLimits answeredInItem readSettle).2.filter
      (fun f => f.part == partTable && f.table.kind == "outage_end")) = [] ∧
    (atWorkPointOnly defaultLimits answeredInItem readSettle).1.table.outage = 1 ∧
    (find? readRef (atWorkPointOnly defaultLimits answeredInItem readSettle).1.table.entries).map (·.outage) =
      some 1 := by
  decide +kernel

/-- info: 'Daemon.Faults.RouteAskedAtWorkPointOnly.readAnswered_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readAnswered_inv
/--
info: 'Daemon.Faults.RouteAskedAtWorkPointOnly.at_work_point_only_breaks_workflow_asked_closed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms at_work_point_only_breaks_workflow_asked_closed
/--
info: 'Daemon.Faults.RouteAskedAtWorkPointOnly.at_work_point_only_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms at_work_point_only_control

end Daemon.Faults.RouteAskedAtWorkPointOnly
