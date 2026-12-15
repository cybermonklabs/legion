import Cores.Daemon.Faults.OutageEndWhileOpen
import Cores.Daemon.Faults.OutageForgotOnRestart
import Cores.Daemon.Faults.NoticeDischarge
import Cores.Daemon.Faults.RouteOwnerOnly
import Cores.Daemon.Faults.RouteLater
import Cores.Daemon.Faults.RouteForget
import Cores.Daemon.Faults.RouteShift
import Cores.Daemon.Faults.RouteCarryAny
import Cores.Daemon.Faults.RouteTellAnyway
import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.Faults.WorkflowDropsOpen
import Cores.Daemon.Faults.WorkflowSkipsOutage

/-!
# The earlier rejection's step-daemon rows at 4426a10b6bae

Each planted step of the rejection at 5139013039e7 (`origin/infra-6532/accept-join` 425b8a27,
`Cores/Acceptance/Daemon/*`) is copied here word for word, under its original name. For each:

- `<name>_eq`: it is, by `rfl`, the step the head registers as a fault;
- `<name>_rejected…`: the head's registered refutation, applied to the original step: `¬` the
  registered statement itself.

Where the original module used the registered step by name (`dropOwe`, `closeFault`,
`publishFault`), the head's definition is unchanged since 5139013039e7 (`git diff` of those
definitions is empty) and the negation is stated of that name.

The original "satisfies" proofs no longer typecheck at the head (see the acceptance report for the
errors); since the negations below build, no port of them can.
-/

namespace AccCore.EarlierRows

open Daemon Core Daemon.Witness

/-! ## D1 `TableOutageEndEarly.endEarly` -/

def fires (t : Table) (e : TableEvent) : Bool :=
  e.kind == "close" && validOutcome e.close.kind e.close.outcome &&
    (find? (closeID e.close) t.entries).isSome && t.outage != 0

def endEarly (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if fires t e then
    ((stepTable l t e).1, (stepTable l t e).2 ++
      [{ id := (stepTable l t e).1.lastEffect + 1, kind := "outage_end", item := t.outage }])
  else stepTable l t e

theorem endEarly_eq : endEarly = Daemon.Faults.stepOutageEndWhileOpen := rfl

theorem endEarly_rejected_outage : ¬ OutageHolds endEarly := by
  rw [endEarly_eq]; exact Daemon.Faults.outage_end_while_open_breaks_outage_item_holds

theorem endEarly_rejected_effects : ¬ EffectsEmitted endEarly := by
  rw [endEarly_eq]; exact Daemon.Faults.outage_end_while_open_breaks_effects_emitted

/-! ## D2 `TableOutageForgotOnRestart.forgetOnRestart` -/

def clearOutage (t : Table) : Table :=
  { t with outage := 0, entries := t.entries.map fun x => { x with outage := 0 } }

def forgetOnRestart (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  if e.kind = "restart" then (clearOutage t, []) else stepTable l t e

theorem forgetOnRestart_eq : forgetOnRestart = Daemon.Faults.stepForgetOnRestart := rfl

theorem forgetOnRestart_rejected_outage : ¬ OutageHolds forgetOnRestart := by
  rw [forgetOnRestart_eq]; exact Daemon.Faults.forgot_on_restart_breaks_outage_item_holds

theorem forgetOnRestart_rejected_kept : ¬ Kept forgetOnRestart := by
  rw [forgetOnRestart_eq]; exact Daemon.Faults.forgot_on_restart_breaks_obligation_kept

/-! ## D3 `RouteEffectsUnconstrained.ownerOnly` -/

def keepOwner (f : WorkflowEffect) : Bool := f.part != partTable || f.table.kind == "owner_notice"

def ownerOnly (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter keepOwner)

theorem ownerOnly_eq : ownerOnly = Daemon.Faults.RouteOwnerOnly.ownerOnly := rfl

theorem ownerOnly_rejected : ¬ WorkflowCreated ownerOnly := by
  rw [ownerOnly_eq]
  exact Daemon.Faults.RouteOwnerOnly.owner_only_breaks_workflow_obligation_created

/-! ## D3 / D9 `RouteEffectsUnconstrained.laterRoute` (v-live-rule (d) at the routed step) -/

def isOutageAsk (f : WorkflowEffect) : Bool :=
  f.part == partTable && f.table.kind == "ask_point" && f.table.point == pointOutage

def lateAsk (l : Limits) (e : WorkflowEvent) (n : Int64) : WorkflowEffect :=
  ofTable { id := n, kind := "ask_point", ref := e.table.ref, point := pointOutage,
            at_ := e.table.at_ + l.budget - l.runner }

def laterRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partTable ∧ reachesWork s.table e.table = true then
    ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter (fun f => !isOutageAsk f) ++
      [lateAsk l e ((stepWorkflow l s e).1.table.lastEffect + 1)])
  else ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter (fun f => !isOutageAsk f))

theorem laterRoute_eq : laterRoute = Daemon.Faults.RouteLater.laterRoute := rfl

theorem laterRoute_rejected_deadline : ¬ WorkflowDeadlineMet laterRoute := by
  rw [laterRoute_eq]; exact Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met

theorem laterRoute_rejected_created : ¬ WorkflowCreated laterRoute := by
  rw [laterRoute_eq]; exact Daemon.Faults.RouteLater.later_route_breaks_workflow_obligation_created

/-! ## D4 `RouteStateFaults.forgetRoute` -/

def clearEntry (x : Entry) : Entry := { x with outage := 0 }

def clearTable (t : Table) : Table := { t with outage := 0, entries := t.entries.map clearEntry }

def isRestart (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "restart"

instance (e : WorkflowEvent) : Decidable (isRestart e) := by unfold isRestart; infer_instance

def forgetRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isRestart e then
    ({ (stepWorkflow l s e).1 with table := clearTable (stepWorkflow l s e).1.table }, (stepWorkflow l s e).2)
  else stepWorkflow l s e

theorem forgetRoute_eq : forgetRoute = Daemon.Faults.RouteForget.forgetRoute := rfl

theorem forgetRoute_rejected_outage : ¬ WorkflowOutageHolds forgetRoute := by
  rw [forgetRoute_eq]
  exact Daemon.Faults.RouteForget.forget_route_breaks_workflow_outage_item_holds

theorem forgetRoute_rejected_kept : ¬ WorkflowKept forgetRoute := by
  rw [forgetRoute_eq]
  exact Daemon.Faults.RouteForget.forget_route_breaks_workflow_obligation_kept

/-! ## D5 `RouteStateFaults.shiftRoute` -/

def shift (s : WorkflowState) (x : Entry) : Entry :=
  if (find? x.id s.table.entries).isSome then x
  else { x with deadline := x.deadline + 1000000, controllerPoint := x.controllerPoint + 1000000,
                outagePoint := x.outagePoint + 1000000 }

def shiftRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ({ (stepWorkflow l s e).1 with table := { (stepWorkflow l s e).1.table with
      entries := (stepWorkflow l s e).1.table.entries.map (shift s) } }, (stepWorkflow l s e).2)

theorem shiftRoute_eq : shiftRoute = Daemon.Faults.RouteShift.shiftRoute := rfl

theorem shiftRoute_rejected : ¬ WorkflowCreated shiftRoute := by
  rw [shiftRoute_eq]
  exact Daemon.Faults.RouteShift.shift_route_breaks_workflow_obligation_created

/-! ## D6 `RouteStateFaults.carryAny` -/

def isCarry (e : WorkflowEvent) : Prop := e.part = partTable ∧ e.table.kind = "notice_carried"

instance (e : WorkflowEvent) : Decidable (isCarry e) := by unfold isCarry; infer_instance

def carryAny (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isCarry e then
    ({ s with table := (prune s.table e.table.ref).1 }, (prune s.table e.table.ref).2.map ofTable)
  else stepWorkflow l s e

theorem carryAny_eq : carryAny = Daemon.Faults.RouteCarryAny.carryAny := rfl

theorem carryAny_rejected : ¬ WorkflowKept carryAny := by
  rw [carryAny_eq]
  exact Daemon.Faults.RouteCarryAny.carry_any_breaks_workflow_obligation_kept

/-! ## D7 `RouteTellsAfterCoreEnd.tellAnyway` -/

def toldInStep (fs : List WorkflowEffect) : Bool :=
  fs.any fun f => f.part == partTable && f.table.kind == "owner_notice"

def tellCase (s : WorkflowState) (e : WorkflowEvent) (fs : List WorkflowEffect) : Option Entry :=
  match find? e.table.ref s.table.entries with
  | some x =>
    if e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointWork ∧
        x.workPoint ≤ e.table.at_ ∧ x.workDue = false ∧ x.ownerTold = false ∧ toldInStep fs = false then
      some x
    else none
  | none => none

def tellAnyway (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  match tellCase s e (stepWorkflow l s e).2 with
  | some x =>
    ((stepWorkflow l s e).1, (stepWorkflow l s e).2 ++
      [ofTable { id := (stepWorkflow l s e).1.table.lastEffect + 1, kind := "owner_notice",
                 ref := e.table.ref, to := x.owner }])
  | none => stepWorkflow l s e

theorem tellAnyway_eq : tellAnyway = Daemon.Faults.RouteTellAnyway.tellAnyway := rfl

theorem tellAnyway_rejected : ¬ WorkflowOwnerTold tellAnyway := by
  rw [tellAnyway_eq]
  exact Daemon.Faults.RouteTellAnyway.tell_anyway_breaks_workflow_owner_told_at_check

/-! ## D7 `RouteStartFaultAccepted`: the registered `dropOwe` -/

theorem dropOwe_rejected : ¬ WorkflowForwards Daemon.Faults.WorkflowStart.dropOwe :=
  Daemon.Faults.WorkflowStart.close_without_owe_refuted

/-! ## `TableLiveRuleFaults` (c): the notice faults against `obligation_kept` -/

theorem closeFault_rejected_kept : ¬ Kept Daemon.Faults.closeFault :=
  Daemon.Faults.close_breaks_obligation_kept

theorem publishFault_rejected_kept : ¬ Kept Daemon.Faults.publishFault :=
  Daemon.Faults.publish_breaks_obligation_kept

/-! ## `PriorItemsPort` B5 and B6 -/

def dropEntries (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  ({ r.1 with table := { r.1.table with entries := [] } }, r.2)

def selectiveDrop (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.issue = "DROP" ∧ s.table.entries = [] then dropEntries l s e else stepWorkflow l s e

theorem selectiveDrop_eq : selectiveDrop = Daemon.Faults.stepDropsOpen := rfl

theorem selectiveDrop_rejected : ¬ WorkflowCreated selectiveDrop := by
  rw [selectiveDrop_eq]; exact Daemon.Faults.drops_open_breaks_workflow_obligation_created

def isOutagePoint (e : WorkflowEvent) : Prop :=
  e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage

instance (e : WorkflowEvent) : Decidable (isOutagePoint e) := by unfold isOutagePoint; infer_instance

def skipOutage (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isOutagePoint e then (s, []) else stepWorkflow l s e

theorem skipOutage_eq : skipOutage = Daemon.Faults.stepSkipsOutage := rfl

theorem skipOutage_rejected : ¬ WorkflowOutageHolds skipOutage := by
  rw [skipOutage_eq]; exact Daemon.Faults.skips_outage_breaks_workflow_outage_item_holds

/-- info: 'AccCore.EarlierRows.endEarly_rejected_outage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endEarly_rejected_outage
/-- info: 'AccCore.EarlierRows.endEarly_rejected_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endEarly_rejected_effects
/-- info: 'AccCore.EarlierRows.forgetOnRestart_rejected_outage' depends on axioms: [propext] -/
#guard_msgs in #print axioms forgetOnRestart_rejected_outage
/-- info: 'AccCore.EarlierRows.forgetOnRestart_rejected_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms forgetOnRestart_rejected_kept
/-- info: 'AccCore.EarlierRows.ownerOnly_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ownerOnly_rejected
/-- info: 'AccCore.EarlierRows.laterRoute_rejected_deadline' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms laterRoute_rejected_deadline
/-- info: 'AccCore.EarlierRows.laterRoute_rejected_created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms laterRoute_rejected_created
/-- info: 'AccCore.EarlierRows.forgetRoute_rejected_outage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forgetRoute_rejected_outage
/-- info: 'AccCore.EarlierRows.forgetRoute_rejected_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forgetRoute_rejected_kept
/-- info: 'AccCore.EarlierRows.shiftRoute_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shiftRoute_rejected
/-- info: 'AccCore.EarlierRows.carryAny_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carryAny_rejected
/-- info: 'AccCore.EarlierRows.tellAnyway_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellAnyway_rejected
/-- info: 'AccCore.EarlierRows.dropOwe_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropOwe_rejected
/-- info: 'AccCore.EarlierRows.closeFault_rejected_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms closeFault_rejected_kept
/-- info: 'AccCore.EarlierRows.publishFault_rejected_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms publishFault_rejected_kept
/-- info: 'AccCore.EarlierRows.selectiveDrop_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms selectiveDrop_rejected
/-- info: 'AccCore.EarlierRows.skipOutage_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms skipOutage_rejected

end AccCore.EarlierRows
