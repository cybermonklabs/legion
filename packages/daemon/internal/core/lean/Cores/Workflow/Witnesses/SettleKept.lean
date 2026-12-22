import Cores.Workflow.Step

namespace Workflow.Witnesses.SettleKept

private def implementer : LineStep := { (default : LineStep) with
  phase := Implementing, role := Implementer, claim := "i", implements := true }

private def tester : LineStep := { (default : LineStep) with
  phase := Testing, role := Tester, claim := "t" }

private def reviewer (joined : Bool) : LineStep := { (default : LineStep) with
  phase := Reviewing, role := Reviewer, claim := "r", together := joined }

private def task (joined : Bool) : Task := { (default : Task) with
  id := "a", «at» := 2, state := TaskRunning, line := [implementer, tester, reviewer joined] }

private def oldRun : OpenRun := { (default : OpenRun) with
  generation := 3, task := "a", place := 2, role := Tester, claim := "prior", entry := 1 }

private def foreignRun : OpenRun := { oldRun with task := "b" }

private def entryInput (joined : Bool) : Stepping :=
  { s := { (default : State) with generation := 3, tasks := [task joined], openRuns := [oldRun, foreignRun] },
    effects := [], «at» := 200 }

private def completedRow : Row := { (default : Row) with
  task := "a", place := 1, role := Implementer, claim := "i", completed := 100, verdict := VerdictPass, commit := "head" }

private def settleInput (joined : Bool) : Stepping :=
  let x := entryInput joined
  let t := { task joined with «at» := 1, wait := WaitAttestation }
  { x with s := { x.s with attests := true, tasks := [t], rows := [completedRow] } }

private def stops (r : OpenRun) (e : Effect) : Bool :=
  e.kind == EffectEndStep && e.step.result == ResultStopped &&
    e.step.generation == r.generation && e.step.claim == r.claim && namesRun e.step r

/-- A joined entry stops its previous run at the destination, not another task's run. -/
theorem entry_witness :
    let x := entryInput true
    let y := enterGroup x (task true) false default "" default
    grouped (task true) = true ∧ x.s.openRuns = [oldRun, foreignRun] ∧
      y.s.openRuns = [foreignRun] ∧ (y.effects.drop x.effects.length).any (stops oldRun) = true := by
  decide +kernel

theorem entry_control :
    let x := entryInput false
    grouped (task false) = false ∧
      (enter x (task false) false default "" default).s.openRuns = x.s.openRuns := by
  decide +kernel

/-- Attestation settle can advance into a group and stop the old run there before the run-end pass. -/
theorem settle_witness :
    let x := settleInput true
    x.s.openRuns = [oldRun, foreignRun] ∧
      ((settlePass x).s.tasks.headD default).«at» = 2 ∧
      (settlePass x).s.openRuns = [foreignRun] ∧
      (settleAttestations x).s.openRuns = [foreignRun] ∧
      ((settlePass x).effects.drop x.effects.length).any (stops oldRun) = true ∧
      ((settleAttestations x).effects.drop x.effects.length).any (stops oldRun) = true := by
  decide +kernel

theorem settle_control :
    let x := settleInput false
    ((settlePass x).s.tasks.headD default).«at» = 2 ∧
      (settlePass x).s.openRuns = x.s.openRuns ∧
      (settleAttestations x).s.openRuns = x.s.openRuns := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SettleKept.entry_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_witness
/-- info: 'Workflow.Witnesses.SettleKept.entry_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_control
/-- info: 'Workflow.Witnesses.SettleKept.settle_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_witness
/-- info: 'Workflow.Witnesses.SettleKept.settle_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_control

end Workflow.Witnesses.SettleKept
