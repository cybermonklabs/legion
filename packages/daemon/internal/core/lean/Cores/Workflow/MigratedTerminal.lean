import Cores.Workflow.Fact

namespace Workflow.MigratedTerminal

/-- The migrated debt names the existing open entry, with the claim and place the loader selected.
The positive episode is the ID of the ordinary owed effect. -/
def Entered (s : State) (o : Owed) (r : OpenRun) : Prop :=
  o ∈ s.owed ∧ r ∈ s.openRuns ∧ r.generation = s.generation ∧
    0 < o.effect ∧ o.effect ≤ s.lastEffect ∧ 0 < o.entry ∧
    o.task = r.task ∧ o.place = r.place ∧ o.role = r.role ∧ o.claim = r.claim ∧ o.entry = r.entry ∧
    ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "" ∧
      s.childrenWait.owner ≠ t.id

private def retro : LineStep :=
  { (default : LineStep) with phase := Retro, role := Implementer, claim := "L-7/implementer" }

private def entry : Owed :=
  { effect := 7, task := "a", place := 2, role := Implementer, claim := "L-7/implementer", entry := 2 }

private def openRun : OpenRun :=
  { generation := 3, task := "a", place := 2, role := Implementer, claim := "L-7/implementer", entry := 2,
    retroOpen := false }

private def retroTask : Task :=
  { (default : Task) with id := "a", «at» := 2, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer,
              claim := "L-7/implementer", implements := true }, retro] }

private def migrated : State :=
  { (default : State) with issue := "L-7", tree := "L-1", generation := 3, lastEffect := 8,
    tasks := [retroTask],
    runs := [{ (default : Run) with task := "a", place := 2, role := Implementer,
               claim := "L-7/implementer", entry := 2, given := true }],
    owed := [entry], openRuns := [openRun] }

private def closeFact (s : State) : State := Progress.factOf step s [] 300 [] []
private def delivery := NewDelivered 400 7

private def exactlyOneDelivery (s : State) : Bool :=
  let settled := closeFact s
  let (after, effects) := step settled delivery
  settled.owed == [entry] && settled.openRuns == [openRun] &&
    after.owed.isEmpty && after.openRuns == [openRun] &&
    (match effects with
    | [f] => f.id == 9 && f.kind == EffectClose && f.close.kind == ObligationStep &&
        f.close.subject == "L-7/a/2/implementer/2" && f.close.episode == 7 && f.close.outcome == Core.Delivered
    | _ => false) && (step after delivery).2.isEmpty

/-- Settling the migrated entered run keeps precisely its own debt. Delivery closes that debt once
without ending the run, even when the same delivery is applied again. -/
theorem entered_delivery : Entered migrated entry openRun ∧ exactlyOneDelivery migrated = true := by
  refine ⟨⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, by decide +kernel,
    by decide +kernel, rfl, rfl, rfl, rfl, rfl, retroTask, by decide +kernel,
    rfl, rfl, rfl, rfl, by decide +kernel⟩, ?_⟩
  decide +kernel

/-- A settle and two delivery facts leave the migrated entry's run open and spend only one ID. -/
theorem entered_run :
    let after := Progress.runFacts step migrated
      [([], 300, [], []), ([.event delivery], 400, [], []), ([.event delivery], 500, [], [])]
    after.owed = [] ∧ after.openRuns = [openRun] ∧ after.lastEffect = 9 := by
  decide +kernel

/-- Clearing the old hold but omitting the debt does not give the existing run one delivery. -/
theorem missing_owed_refuted : exactlyOneDelivery { migrated with owed := [] } = false := by
  decide +kernel

/-- A stale terminal wait must not take the place of the entered run. If the loader returns that
old wait instead, settle ends the run and the original debt no longer delivers. -/
theorem stale_terminal_wait_refuted :
    exactlyOneDelivery { migrated with
      tasks := migrated.tasks.map fun t => { t with state := TaskAwaitingChildren },
      childrenWait := { owner := "a", start := Retro, reason := "", since := 150, children := ["L-8"] }
    } = false := by
  decide +kernel

/-- The old promotion veto leaves a pre-migration held retro. Planting that loader result for the
same numbered entry loses the owed delivery even though the run has already entered. -/
theorem stale_promotion_veto_refuted :
    let load (treeWaits : Bool) := if treeWaits then
      { migrated with tasks := [{ retroTask with state := "held_for_children" }] }
      else migrated
    exactlyOneDelivery (load false) = true ∧ exactlyOneDelivery (load true) = false := by
  decide +kernel

end Workflow.MigratedTerminal
