import Cores.Workflow.Proofs

/-!
# Frames of a failure that names only work on main: what a move on and the settle keep

Scratch: counterexamples first.
-/

namespace Workflow.MergedFailureFrames

open Workflow

namespace Counter

def stepA : LineStep := { (default : LineStep) with phase := Testing, role := Tester }
def stepB : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer }
def dupX : Task := { (default : Task) with id := "a", line := [stepA, stepB], «at» := 1, state := TaskRunning }
def dupMarked : Row := { (default : Row) with task := "a", place := 1, role := Tester, mainFailureRecorded := true }
def dupB : Stepping :=
  { s := { (default : State) with tasks := [dupX, dupX], rows := [dupMarked] }, effects := [], «at» := 0 }

theorem dup_moveOn :
    (rowAt dupB.s.rows "a" 1 Tester).mainFailureRecorded = true ∧
    (rowAt (moveOn dupB 1 default default default).s.rows "a" 1 Tester).mainFailureRecorded = false ∧
    (entryRun dupB.s.runs "a" 1 Tester).2 = false ∧
    (entryRun (moveOn dupB 1 default default default).s.runs "a" 1 Tester).2 = true := by
  decide +kernel

def ovX : Task := { (default : Task) with id := "a", «at» := Int64.maxValue, state := TaskRunning }
def ovMarked : Row :=
  { (default : Row) with task := "a", place := Int64.minValue, role := "", mainFailureRecorded := true }
def ovB : Stepping :=
  { s := { (default : State) with tasks := [ovX], rows := [ovMarked] }, effects := [], «at» := 0 }

theorem ov_moveOn :
    (rowAt ovB.s.rows "a" Int64.minValue "").mainFailureRecorded = true ∧
    (rowAt (moveOn ovB 0 default default default).s.rows "a" Int64.minValue "").mainFailureRecorded = false ∧
    (entryRun ovB.s.runs "a" Int64.minValue "").2 = false ∧
    (entryRun (moveOn ovB 0 default default default).s.runs "a" Int64.minValue "").2 = true := by
  decide +kernel

def s1 : LineStep := { (default : LineStep) with phase := Testing, role := "r1", attests := true }
def s2 : LineStep := { (default : LineStep) with phase := Testing, role := "r2" }
def s3 : LineStep := { (default : LineStep) with phase := Testing, role := "r3" }
def i1 : LineStep := { (default : LineStep) with phase := Implementing, role := "x", implements := true }
def sX0 : Task := { (default : Task) with id := "a", line := [s1, s2, s3], «at» := 3, state := TaskRunning,
                                          wait := WaitAttestation }
def sX1 : Task := { (default : Task) with id := "a", line := [i1, i1, i1], «at» := 3, state := TaskRunning,
                                          wait := WaitAttestation }
def sRows : List Row :=
  [{ (default : Row) with task := "a", place := 2, role := "r2", mainFailureRecorded := true },
   { (default : Row) with task := "a", place := 3, role := "r3", verdict := VerdictFail, completed := 1 },
   { (default : Row) with task := "a", place := 3, role := "x", verdict := VerdictPass, completed := 1 }]
def sB : Stepping :=
  { s := { (default : State) with tasks := [sX0, sX1], rows := sRows, attests := true, lingers := false },
    effects := [], «at» := 0 }

theorem dup_settle :
    (rowAt sB.s.rows "a" 2 "r2").mainFailureRecorded = true ∧
    (rowAt (settleAttestations sB).s.rows "a" 2 "r2").mainFailureRecorded = false := by
  decide +kernel

end Counter

end Workflow.MergedFailureFrames
