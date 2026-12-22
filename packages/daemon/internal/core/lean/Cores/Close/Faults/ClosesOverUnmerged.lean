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

namespace CarryFaults

open Close.Unmerged.CarryCases

/-- Treating the receipt as proof loses the carried commit before the read can check it. -/
def retireAtMerge (generation : UInt64) (r : CarriedHead) : CarriedHead :=
  let merged := markCarriedMerge generation r
  if merged.state == .pendingProof then { merged with state := .proved } else merged

theorem refutes_merge_as_proof :
    (retireAtMerge 3 original).live = false ∧ receipt.live = true := by decide

/-- The old equality fence misses a still-unproved receipt of an earlier change. -/
def readOnlyCurrent (generation : UInt64) (rs : List CarriedHead) : List UnmergedHead :=
  headsToCompare generation (rs.filter fun r => r.carriedBy == generation)

theorem refutes_read_only_current :
    readOnlyCurrent 4 [receipt] = [] ∧ headsToCompare 4 [receipt] = [original.input] := by decide

/-- Copy the positive result without checking the read's entry and generation. -/
def provesStale (f : Facts) (held : List String) (r : CarriedHead) : CarriedHead :=
  if r.pendingFor f.generation && held.contains r.input.head then { r with state := .proved } else r

theorem refutes_stale_carried_proof : ¬ OnlyProvesCounted provesStale := by
  intro h
  have hc := h stale ["h1"] receipt (by decide) (by decide)
  exact (by decide : stale.fresh.isSome ≠ true) hc.1

/-- A new request that carries only open rows leaves a pending receipt behind. -/
def carryOnlyOpen (generation : UInt64) (rs : List CarriedHead) : List CarriedHead :=
  carryNextChange generation (rs.filter fun r => r.state == .open)

theorem refutes_carry_only_open :
    carryOnlyOpen 4 [receipt] = [] ∧ carryNextChange 4 [receipt] = [{ original with carriedBy := 4 }] := by
  decide

/-- A non-person's status write must not withdraw a pending receipt. -/
def closeWithoutPerson (_byPerson : Bool) (r : CarriedHead) : CarriedHead := closeCarriedByPerson true r

theorem refutes_close_without_person :
    (closeWithoutPerson false receipt).state = .withdrawn ∧ closeCarriedByPerson false receipt = receipt := by
  decide

end CarryFaults

/-- info: 'Close.Faults.ClosesOverUnmerged.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Close.Faults.ClosesOverUnmerged.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Close.Faults.ClosesOverUnmerged
