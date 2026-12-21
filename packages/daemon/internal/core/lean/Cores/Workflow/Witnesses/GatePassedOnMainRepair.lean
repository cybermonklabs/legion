import Cores.Workflow.AuxiliaryAttestation
import Cores.Workflow.Witnesses.GatePassedOnMain

namespace Workflow.Witnesses.GatePassedOnMain

open Workflow.Progress Workflow.AuxiliaryAttestation

set_option maxRecDepth 100000

def repairReached : AuxCarrier :=
  settleAux (fun _ _ _ => .give) { st := { s := mReadAnswered, effects := [], «at» := 650 }, entries := [] }

/-- Holding M's merge requests B's actual auxiliary ordinal, without finishing A or moving B. -/
theorem reached_gate_owes_fresh_read :
    let a := repairReached.st.s.tasks.getD 0 default
    let b := repairReached.st.s.tasks.getD 1 default
    let m := repairReached.st.s.tasks.getD 3 default
    let e := repairReached.entries.getD 0 default
    a.state = TaskPassed ∧ b = mReadAnswered.tasks.getD 1 default ∧
      m.wait = WaitAttestation ∧ m.«at» = 1 ∧ repairReached.entries.length = 1 ∧
      e.stage = .given ∧ e.run.task = "b" ∧ e.run.place = 1 ∧ e.run.entry = 4 ∧
      e.run.movedBack = false ∧ e.read.head = "hb" ∧ e.read.inputs = [{ key := "a", head := "h1" }] ∧
      repairReached.st.effects.any (fun f => f.kind == EffectOweTask && f.owe.task == "b" && f.owe.entry == 4) = true ∧
      repairReached.st.effects.all (fun f => f.kind != EffectTakeMerge) = true := by
  decide +kernel

def repairedReport : Report :=
  { (default : Report) with
    task := "b", role := Tester, claim := "q", entry := 4, commit := "hb", verdict := VerdictPass,
    read := { task := "b", position := 1, entry := 4, attempt := 1, head := "hb",
              inputs := [{ key := "a", head := "h1" }] } }

/-- Completing exactly that entry supplies the old missing coverage. M may request its own
updated ancestry read; it does not advance based on the stale report. -/
theorem new_entry_covers_a :
    let out := completeAux repairReached repairedReport
    let s := out.2.st.s
    let b := s.tasks.getD 1 default
    let m := s.tasks.getD 3 default
    out.1 = .passed ∧ gateInputCovered s m b 1 "a" = true ∧ ReadDue s m := by
  decide +kernel

#print axioms reached_gate_owes_fresh_read
#print axioms new_entry_covers_a

end Workflow.Witnesses.GatePassedOnMain
