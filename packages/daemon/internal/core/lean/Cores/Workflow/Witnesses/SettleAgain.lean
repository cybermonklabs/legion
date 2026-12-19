import Cores.Workflow.SettleFixpoint

/-!
# The settles that left a move for the next settle, on the copy that repeats its pass (INFRA-6532, #10082)

Four states where one pass of the settle of the attestations left a task that one more settle with nothing between
moved: ProgressProof's three (`ProgressCloseCx2.lean` on `infra-6532/progress-wip`, `413b4f83`: `sA`, `sB`, `sC`, here
`wA`, `wB`, `wC`, each the state after the issue's own pull request's event, settled at 5) and HoldsRemoval's
(`SettleNotFixpoint.lean`, here `wHold`). The states are copied as they were written there.

- `one_pass_leaves`: one pass (`settlePass`, the settle before LEGION's rule of 2026-12-18 01:41Z) leaves a move in
  `wHold`: a passed task whose attestation is complete (FinishOwed), which the next pass makes done. In ProgressProof's
  three, since LEGION's decision of 2026-12-19 02:28:59Z (the waiting rejoin takes a task on main too), the first pass
  rejoins `u`, waiting for its attestation on main with its own evidence stale, and leaves `t`, whose join waits on it.
- `settle_leaves_nothing`: the copy's settle (`settleAttestations`, its pass repeated until a pass changes nothing)
  makes `a` done in `wHold` and rejoins `u` in the other three in one settle, and one more pass changes neither state
  nor effects.
- `old_statements_false`: the statements before 02:28:59Z, that the first pass left `t` to a second (FinishOwed in
  `wA`, StaleJoinUnrejoined in `wB`, AttestationReleasable in `wC`), are false on the copy.
-/

namespace Workflow.Witnesses.SettleAgain

open Workflow Workflow.SettleAttest

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

/-! ## ProgressProof's three -/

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
`u` at `hu` and `w` at `hw` (main's `read:t` digest, #9982). -/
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

/-- `u`'s row and evidence passing `w` at `hw`: the waiting rejoin spares `u` (its work not rejected, its own evidence
current), so the first pass moves it to passed, as it did in ProgressProof's three before LEGION's decision of
2026-12-19 02:28:59Z, when the waiting rejoin took no task on main. -/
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

/-! ## HoldsRemoval's -/

/-- `a` waits for its attestation at its only step, its row completed at `h1`, the read of its head standing: it
compared the inputs `a` needs now, none (main's `read:a` digest, #9982). -/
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

/-- **One pass leaves a move for the next** in `wHold`: the pass leaves a task passed whose attestation is complete,
which the next pass makes done (FinishOwed). In ProgressProof's three, since LEGION's decision of 2026-12-19 02:28:59Z
(the waiting rejoin takes a task on main too), the first pass rejoins `u`, which waits for its attestation on main with
its own evidence stale, and leaves `t` as it was: `t`'s join now waits on `u`. -/
theorem one_pass_leaves :
    onMain (wA.s.tasks.getD 1 default) = true ∧ RejoinsWaiting wA.s (wA.s.tasks.getD 1 default) ∧
    ownEvidenceStale wA.s (wA.s.tasks.getD 1 default) = true ∧
    ((settlePass wA).s.tasks.getD 1 default).wait = WaitJoin ∧
    (settlePass wA).s.tasks.getD 2 default = wA.s.tasks.getD 2 default ∧
    onMain (wB.s.tasks.getD 1 default) = true ∧ RejoinsWaiting wB.s (wB.s.tasks.getD 1 default) ∧
    ((settlePass wB).s.tasks.getD 1 default).wait = WaitJoin ∧
    (settlePass wB).s.tasks.getD 2 default = wB.s.tasks.getD 2 default ∧
    onMain (wC.s.tasks.getD 1 default) = true ∧ RejoinsWaiting wC.s (wC.s.tasks.getD 1 default) ∧
    ((settlePass wC).s.tasks.getD 1 default).wait = WaitJoin ∧
    (settlePass wC).s.tasks.getD 2 default = wC.s.tasks.getD 2 default ∧
    ((settlePass wHold).s.tasks.getD 0 default).state = TaskPassed ∧
    AttestationComplete (settlePass wHold).s ((settlePass wHold).s.tasks.getD 0 default) ∧
    ((settlePass (settlePass wHold)).s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- **The copy's settle leaves nothing for the next.** It makes `a` done in `wHold`, and rejoins `u` in each of
ProgressProof's three, in one settle; one more pass changes neither its state nor its effects. -/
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

/-- **The statements before LEGION's decision of 2026-12-19 02:28:59Z are false on the copy.** They said the first
pass left `t` in each of ProgressProof's three to a second pass (finished in `wA`, rejoined in `wB` and `wC`); the
waiting rejoin now takes `u` on main first, and `t`'s join waits on it. -/
theorem old_statements_false :
    ¬ (((settlePass wA).s.tasks.getD 2 default).state = TaskPassed ∧
      AttestationComplete (settlePass wA).s ((settlePass wA).s.tasks.getD 2 default) ∧
      ((settlePass (settlePass wA)).s.tasks.getD 2 default).state = TaskDone ∧
      ((settlePass wB).s.tasks.getD 2 default).state = TaskPassed ∧
      RejoinsIdle (settlePass wB).s ((settlePass wB).s.tasks.getD 2 default) ∧
      ((settlePass (settlePass wB)).s.tasks.getD 2 default).wait = WaitJoin ∧
      ((settlePass wC).s.tasks.getD 2 default).wait = WaitAttestation ∧
      RejoinsWaiting (settlePass wC).s ((settlePass wC).s.tasks.getD 2 default) ∧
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

/-- **One pass leaves a move for the next** where the waiting rejoin spares `u` (`wAs`, `wBs`, `wCs`): the pass moves
`u` to passed and leaves `t` to the next pass, finished in `wAs` (FinishOwed), rejoined in `wBs` (StaleJoinUnrejoined)
and in `wCs` (AttestationReleasable), as ProgressProof's three did before LEGION's decision of 2026-12-19 02:28:59Z. -/
theorem one_pass_leaves_spared :
    ((settlePass wAs).s.tasks.getD 2 default).state = TaskPassed ∧
    AttestationComplete (settlePass wAs).s ((settlePass wAs).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wAs)).s.tasks.getD 2 default).state = TaskDone ∧
    ((settlePass wBs).s.tasks.getD 2 default).state = TaskPassed ∧
    RejoinsIdle (settlePass wBs).s ((settlePass wBs).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wBs)).s.tasks.getD 2 default).wait = WaitJoin ∧
    ((settlePass wCs).s.tasks.getD 2 default).wait = WaitAttestation ∧
    RejoinsWaiting (settlePass wCs).s ((settlePass wCs).s.tasks.getD 2 default) ∧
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
