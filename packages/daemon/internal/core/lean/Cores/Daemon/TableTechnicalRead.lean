import Cores.Daemon.Workflow

namespace Daemon

open Core

/-- A fresh technical read with the technical bound asks for just its work point. The entry
has neither a deadline nor escalation points. -/
theorem technical_read_opens (l : Limits) (t : Table) (at_ : Time) (o : Core.Open)
    (kind : o.kind = "technical_read") (bound : o.workLimit = "technical_read") (noUntil : o.until = 0)
    (fresh : above t.highest (openID o) = true) :
    let next := stepTable l t (openEvent at_ o)
    let entry : Entry := { id := openID o, owner := o.owner, created := at_, workPoint := at_ + 1800000,
      alertPoint := 0, outagePoint := 0, deadline := 0, workDue := false, ownerTold := false,
      alerted := false, outage := 0 }
    next.1.entries = t.entries ++ [entry] ∧
      next.1.highest = setHighest o.kind o.subject o.episode t.highest ∧
      next.2 = [{ id := t.lastEffect + 1, kind := "ask_point", ref := openID o,
        point := pointWork, at_ := at_ + 1800000 }] := by
  simp [stepTable, openEvent, stepOpen, fresh, newEntry, emit, Limits.work, kind, bound, noUntil,
    StartBound, DeliverBound, TechnicalReadBound]

/-- The live, due episode keeps its identity and original point; only its pending delivery moves. -/
theorem technical_read_retries (l : Limits) (t : Table) (at_ : Time) (id : ID) (e : Entry)
    (kind : id.kind = "technical_read") (held : find? id t.entries = some e) (due : e.workDue = true) :
    stepTable l t (retryWorkEvent at_ id) =
      ({ t with entries := put id { e with workDue := false, retryPoint := at_ + 60000 } t.entries,
                lastEffect := t.lastEffect + 1 },
        [{ id := t.lastEffect + 1, kind := "ask_point", ref := id, point := pointWork,
           at_ := at_ + 60000 }]) := by
  simp [stepTable, retryWorkEvent, stepRetryWork, kind, TechnicalReadBound, held, due, emit]

/-- An alert or outage point, or an owner check, cannot act on a technical read. -/
theorem technical_read_never_escalates (l : Limits) (t : Table) (at_ : Time) (id : ID)
    (kind : id.kind = "technical_read") :
    stepTable l t (pointEvent at_ id pointAlert) = (t, []) ∧
    stepTable l t (pointEvent at_ id pointOutage) = (t, []) ∧
    stepTable l t (ownerCheckEvent at_ id) = (t, []) := by
  cases h : find? id t.entries <;>
    simp [stepTable, pointEvent, ownerCheckEvent, stepPoint, stepOwnerCheck, kind, TechnicalReadBound,
      pointWork, pointAlert, pointOutage, h]

/-- At the scheduled time (not at the original point on a retry), the table tells the workflow. -/
theorem technical_read_work_point (l : Limits) (t : Table) (at_ : Time) (id : ID) (e : Entry)
    (held : find? id t.entries = some e) (notDue : e.workDue = false)
    (arrived : (if e.retryPoint = 0 then e.workPoint else e.retryPoint) ≤ at_) :
    stepTable l t (pointEvent at_ id pointWork) =
      ({ t with entries := put id { e with workDue := true } t.entries, lastEffect := t.lastEffect + 1 },
       [{ id := t.lastEffect + 1, kind := "work_point", ref := id }]) := by
  simp [stepTable, pointEvent, stepPoint, held, notDue, arrived, emit]

/-- The composed step must give the targeted episode to its workflow before asking for a retry. -/
theorem technical_read_routes_before_retry (l : Limits) (st : WorkflowRouting) (at_ : Time)
    (ref : ID) (issue : String) (kind : ref.kind = "technical_read") (subject : cut ref.subject = (issue, true)) :
    workPoint l st at_ ref =
      give l (core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)) (retryWorkEvent at_ ref) := by
  simp [workPoint, Workflow.ObligationTechnicalRead, TechnicalReadBound, kind, subject]

end Daemon
