import Cores.Close.Unmerged

/-!
# ClosesOverUnmerged: the close of `mainGate`'s issue over `t@h1`

Before LEGION's decision of 2026-12-18 15:49Z the close read no task's passed head: `record.CloseFacts` holds none,
and `CloseWait.Done` (`record/close_wait.go:377-380` at `0877bae8`) reads every term but one. At `mainGate`'s end state
(ProgressProof's `r5_stuck` with the merge gate fixed, `infra-6532/main-gate`) `m`'s own pull request #12 merged at
`hm` and the issue stands in verifying with its checks read and none listed, while `t`'s passed head `h1` is on no
merged head: the close then writes done and `t@h1` is lost.

`todayJudge` is the ruled judge with that term dropped (the wait before the rule had none). `refutes` reads
`Unmerged.ruled_no_close_unmerged`'s statement (`NoCloseOverUnmerged`) at `Unmerged.mainGateFacts`. `control`: there
the plant's wait is done where the copy's is not, and with `t@h1` merged both are done, so the plant differs from the
copy on the unmerged head alone; and the door of the judge writes done with the plant where the copy writes none.
-/

namespace Close.Faults.ClosesOverUnmerged

open Close Close.Rules Close.Doors Close.Unmerged

/-- The judge before the rule: no task's passed head holds the close. -/
def todayJudge (f : Facts) : Wait := { Rules.closeWaitOf f with unmerged := [] }

/-- The done the judge's door writes with a judge `judge` (`Doors.writesDone` of `.judgeClose`). -/
def judgeDoorDone (judge : Facts → Wait) (f : Facts) : Option DoneBy :=
  if (judge f).done then some .closeOnChecks else none

theorem control :
    (todayJudge mainGateFacts).done = true ∧ (Rules.closeWaitOf mainGateFacts).done = false ∧
      (todayJudge { mainGateFacts with unmerged := [] }).done = true ∧
      (Rules.closeWaitOf { mainGateFacts with unmerged := [] }).done = true ∧
      judgeDoorDone todayJudge mainGateFacts = some .closeOnChecks ∧
      judgeDoorDone Rules.closeWaitOf mainGateFacts = none ∧
      writesDone (Doors.decide .judge) mainGateFacts = none := by
  decide

theorem refutes : ¬ NoCloseOverUnmerged todayJudge := by
  intro h
  have := h mainGateFacts control.1
  simp [mainGateFacts] at this

/-- info: 'Close.Faults.ClosesOverUnmerged.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Close.Faults.ClosesOverUnmerged.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Close.Faults.ClosesOverUnmerged
