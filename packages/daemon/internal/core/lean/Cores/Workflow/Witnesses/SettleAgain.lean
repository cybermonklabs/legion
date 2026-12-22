import Cores.Workflow.SettleFixpoint

/-!
# Settling until a pass changes nothing

`wA`, `wB` and `wC` are states after an issue's pull request event. `wHold` is a task waiting for its
attestation. `wAs`, `wBs` and `wCs` are `wA`, `wB` and `wC` with `u`'s row and evidence passing `w` (`preSpared`), and
in `wAs` `t`'s join and read holding that pass (`tAs`). Their settles are at time 5.

- `one_pass_leaves`: one pass of `wHold` leaves a passed task whose attestation is complete. In `wA`, `wB` and `wC`,
  the waiting rejoin takes `u` on main, so `u` waits for its join and the pass leaves `t` as it was.
- `settle_leaves_nothing`: the copy's repeated settle makes `a` done in `wHold` and rejoins `u` in `wA`, `wB` and
  `wC`; one more pass changes neither state nor effects.
- `old_statements_false`: `wA`, `wB` and `wC` do not leave the moves claimed by the planted single-pass faults.
- `one_pass_leaves_spared`, `settle_leaves_nothing_spared`: in `wAs`, `wBs` and `wCs` one pass moves `u` to passed and
  leaves `t` for the next pass, and the copy's settle settles `t`. These states supply the planted single-pass faults
  (`Faults/FinishOwed.lean`, `Faults/StaleJoinUnrejoined.lean`, `Faults/AttestationReleasable.lean`).
-/

namespace Workflow.Witnesses.SettleAgain

open Workflow Workflow.SettleAttest

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

/-! ## Three states after the issue's pull request event -/

/-- `w` at its implementation step, its run open, its own pull request merged to main. -/
def w0 : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskRunning,
  passedHead := "hw", joinedHead := "hw", joinedInputs := [{ key := "head:w", head := "hw" }],
  pullState := PullRequestMerged, pullHead := "hw" }

/-- `u` tests `w`, waits for its attestation, its own pull request merged at `joined`. -/
def u0 (joined : String) : Task := { (default : Task) with
  id := "u", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["w"],
  passedHead := "hu", joinedHead := joined, joinedInputs := [{ key := "w", head := "hw" }],
  pullState := PullRequestMerged, pullHead := joined }

def wRow : Row := { (default : Row) with
  task := "w", place := 1, role := Implementer, claim := "i", commit := "hw", completed := 2 }

def uRow : Row := { (default : Row) with
  task := "u", place := 1, role := Tester, claim := "q", commit := "hu", verdict := VerdictFail, completed := 3 }

def uFails : Attestation := { (default : Attestation) with
  task := "w", attester := "u", position := 1, entry := 2, sourceHead := "hw", readHead := "ru",
  verdict := VerdictFail }

def wRun : Run := { (default : Run) with
  task := "w", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

def uRun : Run := { (default : Run) with
  task := "u", place := 1, role := Tester, claim := "q", entry := 2, given := true }

def pre (joined : String) (t : Task) (rows : List Row) (evidence : List Attestation) : State :=
  { (default : State) with
    attests := true, tasks := [w0, u0 joined, t], rows := [wRow, uRow] ++ rows, evidence := evidence ++ [uFails],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hw" },
    runs := [wRun, uRun], runningAgentsKnown := true,
    openRuns := [{ generation := 0, task := "w", place := 1, role := Implementer, claim := "i", entry := 1,
                   retroOpen := false }] }

/-- The issue's own pull request's event at `hw`, for `w`. -/
def passes : Event := NewPullRequest 4 {
  task := "w", own := true, tells := false,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hw" } }

/-- `t` implements and passed, its join current at `u`'s and `w`'s passed heads, its own head read: the read compared
`u` at `hu` and `w` at `hw`. -/
def tA : Task := { (default : Task) with
  id := "t", line := [implStep], «at» := 1, state := TaskPassed, needs := ["u"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }, { key := "w", head := "hw" }],
  readCompared := [{ key := "u", head := "hu" }, { key := "w", head := "hw" }], readComparedKnown := true }

/-- `t` a tester that implements nothing, passed; `u`'s join answered at `hj`. -/
def tB : Task := { tA with line := [testStep] }

def tPasses : Attestation := { (default : Attestation) with
  task := "w", attester := "t", position := 1, entry := 3, sourceHead := "hw", readHead := "rt",
  verdict := VerdictPass }

/-- `t` a tester that implements nothing, waiting for its attestation, its own test failed. -/
def tC : Task := { (default : Task) with
  id := "t", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["u"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }, { key := "w", head := "hw" }] }

def tRow : Row := { (default : Row) with
  task := "t", place := 1, role := Tester, claim := "q", commit := "h", verdict := VerdictFail, completed := 3 }

def tFails : Attestation := { (default : Attestation) with
  task := "w", attester := "t", position := 1, entry := 3, sourceHead := "hw", readHead := "rt",
  verdict := VerdictFail }

/-- The settle at 5 of the state a step leaves. -/
def settled (s : State) : Stepping := { s, effects := [], «at» := 5 }

def wA : Stepping := settled (step (pre "hu" tA [] []) passes).1
def wB : Stepping := settled (step (pre "hj" tB [] [tPasses]) passes).1
def wC : Stepping := settled (step (pre "hu" tC [tRow] [tFails]) passes).1

/-- `u`'s row and evidence pass `w` at `hw`: the waiting rejoin spares `u`, so the first pass moves it to passed. -/
def uRowPasses : Row := { uRow with verdict := VerdictPass }
def uPassesW : Attestation := { uFails with verdict := VerdictPass }

def preSpared (joined : String) (t : Task) (rows : List Row) (evidence : List Attestation) : State :=
  { pre joined t rows evidence with rows := [wRow, uRowPasses] ++ rows, evidence := evidence ++ [uPassesW] }

/-- `tA` whose join and read hold `u`'s pass of `w`, read at `ru` (`neededAttestationHeads`): `u` does not read `t`. -/
def tAs : Task :=
  { tA with
    joinedInputs := [{ key := "attestation:w:u:1", head := "ru" }, { key := "head:t", head := "h" },
      { key := "u", head := "hu" }, { key := "w", head := "hw" }],
    readCompared := [{ key := "attestation:w:u:1", head := "ru" }, { key := "u", head := "hu" },
      { key := "w", head := "hw" }] }

def wAs : Stepping := settled (step (preSpared "hu" tAs [] []) passes).1
def wBs : Stepping := settled (step (preSpared "hj" tB [] [tPasses]) passes).1
def wCs : Stepping := settled (step (preSpared "hu" tC [tRow] [tFails]) passes).1

/-! ## A task waiting for its attestation at its only step -/

/-- `a` waits for its attestation at its only step, its row completed at `h1`, the read of its head standing: it
compared the inputs `a` needs now, none. -/
def a0 : Task := { (default : Task) with
  id := "a", line := [implStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "h1",
  joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

def aRun : Run := { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

def aRow : Row := { (default : Row) with task := "a", place := 1, role := Implementer, claim := "i", commit := "h1", completed := 2 }

def wHold : Stepping := settled { (default : State) with
  issue := "LEG-1", tree := "LEG-1", generation := 1, attests := true, tasks := [a0], runs := [aRun], rows := [aRow] }

/-! ## One pass leaves a move; the copy's settle leaves none -/

/-- `x` and `y` are the same stepping, field by field. -/
def SameStepping (x y : Stepping) : Prop := x.s = y.s ∧ x.effects = y.effects ∧ x.«at» = y.«at»

instance (x y : Stepping) : Decidable (SameStepping x y) := by unfold SameStepping; infer_instance

theorem same_eq {x y : Stepping} (h : SameStepping x y) : x = y := by
  obtain ⟨s, e, a⟩ := x
  obtain ⟨s', e', a'⟩ := y
  obtain ⟨h1, h2, h3⟩ := h
  simp only at h1 h2 h3
  subst h1 h2 h3
  rfl

/-- In `wHold` one pass leaves a passed task whose attestation is complete, which the next pass makes done.
In `wA`, `wB` and `wC`, the first pass rejoins `u` on main, so `u` waits for its join, and leaves `t` as it was. -/
theorem one_pass_leaves :
    onMain (wA.s.tasks.getD 1 default) = true ∧
    RejoinsWaiting wA.s (settleAt wA 1).s (wA.s.tasks.getD 1 default) ∧
    WorkRejected wA.s (settleAt wA 1).s (wA.s.tasks.getD 1 default) ∧
    ((settlePass wA).s.tasks.getD 1 default).wait = WaitJoin ∧
    (settlePass wA).s.tasks.getD 2 default = wA.s.tasks.getD 2 default ∧
    onMain (wB.s.tasks.getD 1 default) = true ∧
    RejoinsWaiting wB.s (settleAt wB 1).s (wB.s.tasks.getD 1 default) ∧
    ((settlePass wB).s.tasks.getD 1 default).wait = WaitJoin ∧
    (settlePass wB).s.tasks.getD 2 default = wB.s.tasks.getD 2 default ∧
    onMain (wC.s.tasks.getD 1 default) = true ∧
    RejoinsWaiting wC.s (settleAt wC 1).s (wC.s.tasks.getD 1 default) ∧
    ((settlePass wC).s.tasks.getD 1 default).wait = WaitJoin ∧
    (settlePass wC).s.tasks.getD 2 default = wC.s.tasks.getD 2 default ∧
    ((settlePass wHold).s.tasks.getD 0 default).state = TaskPassed ∧
    AttestationComplete (settlePass wHold).s ((settlePass wHold).s.tasks.getD 0 default) ∧
    ((settlePass (settlePass wHold)).s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- **The copy's settle leaves nothing for the next.** It makes `a` done in `wHold`, and rejoins `u` in each of `wA`,
`wB` and `wC`, in one settle; one more pass changes neither its state nor its effects. -/
theorem settle_leaves_nothing :
    ((settleAttestations wA).s.tasks.getD 1 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wA)) (settleAttestations wA) ∧
    ((settleAttestations wB).s.tasks.getD 1 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wB)) (settleAttestations wB) ∧
    ((settleAttestations wC).s.tasks.getD 1 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wC)) (settleAttestations wC) ∧
    ((settleAttestations wHold).s.tasks.getD 0 default).state = TaskDone ∧
    SameStepping (settlePass (settleAttestations wHold)) (settleAttestations wHold) := by
  decide +kernel

/-- `wA`, `wB` and `wC` do not leave `t` to be finished or rejoined on a second pass: the waiting rejoin takes `u` on
main first, and `t`'s join waits on it. -/
theorem old_statements_false :
    ¬ (((settlePass wA).s.tasks.getD 2 default).state = TaskPassed ∧
      AttestationComplete (settlePass wA).s ((settlePass wA).s.tasks.getD 2 default) ∧
      ((settlePass (settlePass wA)).s.tasks.getD 2 default).state = TaskDone ∧
      ((settlePass wB).s.tasks.getD 2 default).state = TaskPassed ∧
      RejoinsIdle (settlePass wB).s ((settlePass wB).s.tasks.getD 2 default) ∧
      ((settlePass (settlePass wB)).s.tasks.getD 2 default).wait = WaitJoin ∧
      ((settlePass wC).s.tasks.getD 2 default).wait = WaitAttestation ∧
      RejoinsWaiting (settlePass wC).s (settleAt (settlePass wC) 2).s ((settlePass wC).s.tasks.getD 2 default) ∧
      ((settlePass (settlePass wC)).s.tasks.getD 2 default).wait = WaitJoin) ∧
    ¬ (((settleAttestations wA).s.tasks.getD 2 default).state = TaskDone ∧
      ((settleAttestations wB).s.tasks.getD 2 default).wait = WaitJoin ∧
      ((settleAttestations wC).s.tasks.getD 2 default).wait = WaitJoin) := by
  decide +kernel

/-- Each state's task ids are distinct: the guarantee's hypothesis holds of each. -/
theorem ids_distinct :
    (wA.s.tasks.map (·.id)).Nodup ∧ (wB.s.tasks.map (·.id)).Nodup ∧ (wC.s.tasks.map (·.id)).Nodup ∧
    (wHold.s.tasks.map (·.id)).Nodup := by
  decide +kernel

/-! ## The three with `u` spared by the waiting rejoin -/

/-- Where the waiting rejoin spares `u` (`wAs`, `wBs`, `wCs`), one pass moves `u` to passed and leaves `t`
for the next pass: finished in `wAs`, rejoined in `wBs` and `wCs`. -/
theorem one_pass_leaves_spared :
    ((settlePass wAs).s.tasks.getD 2 default).state = TaskPassed ∧
    AttestationComplete (settlePass wAs).s ((settlePass wAs).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wAs)).s.tasks.getD 2 default).state = TaskDone ∧
    ((settlePass wBs).s.tasks.getD 2 default).state = TaskPassed ∧
    RejoinsIdle (settlePass wBs).s ((settlePass wBs).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wBs)).s.tasks.getD 2 default).wait = WaitJoin ∧
    ((settlePass wCs).s.tasks.getD 2 default).wait = WaitAttestation ∧
    RejoinsWaiting (settlePass wCs).s (settleAt (settlePass wCs) 2).s ((settlePass wCs).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wCs)).s.tasks.getD 2 default).wait = WaitJoin := by
  decide +kernel

/-- **The copy's settle leaves nothing for the next** at the three with `u` spared: it makes `t` done in `wAs` and
rejoins it in `wBs` and `wCs`, in one settle; one more pass changes neither its state nor its effects. -/
theorem settle_leaves_nothing_spared :
    ((settleAttestations wAs).s.tasks.getD 2 default).state = TaskDone ∧
    SameStepping (settlePass (settleAttestations wAs)) (settleAttestations wAs) ∧
    ((settleAttestations wBs).s.tasks.getD 2 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wBs)) (settleAttestations wBs) ∧
    ((settleAttestations wCs).s.tasks.getD 2 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wCs)) (settleAttestations wCs) := by
  decide +kernel

theorem ids_distinct_spared :
    (wAs.s.tasks.map (·.id)).Nodup ∧ (wBs.s.tasks.map (·.id)).Nodup ∧ (wCs.s.tasks.map (·.id)).Nodup := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SettleAgain.one_pass_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_pass_leaves
/-- info: 'Workflow.Witnesses.SettleAgain.settle_leaves_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_nothing
/-- info: 'Workflow.Witnesses.SettleAgain.ids_distinct' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ids_distinct
/-- info: 'Workflow.Witnesses.SettleAgain.old_statements_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_statements_false
/--
info: 'Workflow.Witnesses.SettleAgain.one_pass_leaves_spared' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms one_pass_leaves_spared
/--
info: 'Workflow.Witnesses.SettleAgain.settle_leaves_nothing_spared' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_leaves_nothing_spared
/-- info: 'Workflow.Witnesses.SettleAgain.ids_distinct_spared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ids_distinct_spared

end Workflow.Witnesses.SettleAgain
