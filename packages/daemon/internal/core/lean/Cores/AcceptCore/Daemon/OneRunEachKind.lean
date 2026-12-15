import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.WorkflowRun

/-!
# v-live-proof: one run through the composed step that creates and closes a start and a step

R9's witnesses: "One reachable sequence keeps the assumption, creates and closes an obligation of
each kind". The entry registers no such run: its creation witnesses (`workflow_obligation_created_coverage`,
the planner's pass from `opening`) and closing witnesses (`workflow_obligation_kept_coverage` from
`delivering`, `free_point_ends_start_tells_no_one` from `initial`) start from hand-built tables
that already hold the obligations they close.

This module shows the copy has one: from an empty table and an issue that owes nothing (the start
fault's issue with its `owed` cleared), `a`'s implementer report holds `a`'s testing start for the
busy `shared-tester` and opens a `start` obligation; `b`'s tester passes; the start's work point
event, at its point, makes the core close the start `started`, owe the step and open its `step`
obligation; the delivery of that owe closes it `delivered`. The only point event comes at the time
asked, so the run keeps the runner allowance. (Evidence that the witness is missing from the entry,
not that the copy cannot reach it.)
-/

namespace AccCore.OneRunEachKind

open Daemon Core Workflow Daemon.Faults.WorkflowStart

def issue0 : State := { issue with owed := [] }

def start0 : WorkflowState := ⟨Table.empty, [issue0]⟩

def startRef : ID := ⟨"start", "LEG-7/a/2/tester/agent-wait", 3⟩
def stepRef : ID := ⟨ObligationStep, "LEG-7/a/2/tester/2", 10⟩

def startPoint : WorkflowEvent :=
  workflowTableEvent (pointEvent (5000 + defaultLimits.workStart) startRef pointWork)

def deliveredStep : WorkflowEvent := workflowCoreEvent issueKey (NewDelivered 905100 10)

def oneRun : List WorkflowEvent := [implemented, testedB, startPoint, deliveredStep]

def held (k : Nat) : List ID :=
  (wfStateAt stepWorkflow defaultLimits start0 oneRun k).table.entries.map (·.id)

theorem one_run_each_kind :
    start0.table = Table.empty ∧ issue0.owed = [] ∧
    held 1 = [startRef] ∧ held 2 = [startRef] ∧ held 3 = [stepRef] ∧ held 4 = [] ∧
    (answer (wfStateAt stepWorkflow defaultLimits start0 oneRun 2) startPoint).any
      (fun f => f.kind == EffectClose && closeID f.close == startRef && f.close.outcome == Core.Started) ∧
    (answer (wfStateAt stepWorkflow defaultLimits start0 oneRun 3) deliveredStep).any
      (fun f => f.kind == EffectClose && closeID f.close == stepRef && f.close.outcome == Core.Delivered) ∧
    ((wfEffectsAt stepWorkflow defaultLimits start0 oneRun 0).filter (fun f =>
      f.part == partTable && f.table.kind == "ask_point" && f.table.point == pointWork)).map
        (·.table.at_) = [5000 + defaultLimits.workStart] := by
  decide +kernel

/-- info: 'AccCore.OneRunEachKind.one_run_each_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_run_each_kind

end AccCore.OneRunEachKind
