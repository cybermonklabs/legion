import Cores.Workflow.SettleFixpoint

/-!
# The settles that left a move for the next settle, on the copy that repeats its pass (INFRA-6532, #10082)

Four states where one pass of the settle of the attestations left a task that one more settle with nothing between
moved: ProgressProof's three (`ProgressCloseCx2.lean` on `infra-6532/progress-wip`, `413b4f83`: `sA`, `sB`, `sC`, here
`wA`, `wB`, `wC`, each the state after the issue's own pull request's event, settled at 5) and HoldsRemoval's
(`SettleNotFixpoint.lean`, here `wHold`). The states are copied as they were written there.

- `one_pass_leaves`: one pass (`settlePass`, the settle before LEGION's rule of 2026-12-18 01:41Z) leaves a move: in
  `wA` and `wHold` a passed task whose attestation is complete (FinishOwed), in `wB` a passed task that implements
  nothing whose join is ready and no longer current (StaleJoinUnrejoined), in `wC` a task waiting for attestation whose
  work stands and failed (AttestationReleasable); and the next pass makes the first two done and rejoins the others.
- `settle_leaves_nothing`: the copy's settle (`settleAttestations`, its pass repeated until a pass changes nothing)
  makes those two done and rejoins the others in one settle, and one more pass changes neither state nor effects.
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

/-- **One pass leaves a move for the next.** In `wA` and `wHold` the pass leaves a task passed whose attestation is
complete, which the next pass makes done (FinishOwed); in `wB` a passed task that implements nothing, its join ready
and no longer current, which the next pass rejoins (StaleJoinUnrejoined); in `wC` a task waiting for its attestation
whose work stands and failed, which the next pass rejoins (AttestationReleasable). -/
theorem one_pass_leaves :
    ((settlePass wA).s.tasks.getD 2 default).state = TaskPassed ∧
    AttestationComplete (settlePass wA).s ((settlePass wA).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wA)).s.tasks.getD 2 default).state = TaskDone ∧
    ((settlePass wB).s.tasks.getD 2 default).state = TaskPassed ∧
    RejoinsIdle (settlePass wB).s ((settlePass wB).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wB)).s.tasks.getD 2 default).wait = WaitJoin ∧
    ((settlePass wC).s.tasks.getD 2 default).wait = WaitAttestation ∧
    RejoinsWaiting (settlePass wC).s ((settlePass wC).s.tasks.getD 2 default) ∧
    ((settlePass (settlePass wC)).s.tasks.getD 2 default).wait = WaitJoin ∧
    ((settlePass wHold).s.tasks.getD 0 default).state = TaskPassed ∧
    AttestationComplete (settlePass wHold).s ((settlePass wHold).s.tasks.getD 0 default) ∧
    ((settlePass (settlePass wHold)).s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- **The copy's settle leaves nothing for the next.** It makes `t` done in `wA` and `a` done in `wHold`, and rejoins
`t` in `wB` and `wC`, in one settle; one more pass changes neither its state nor its effects. -/
theorem settle_leaves_nothing :
    ((settleAttestations wA).s.tasks.getD 2 default).state = TaskDone ∧
    SameStepping (settlePass (settleAttestations wA)) (settleAttestations wA) ∧
    ((settleAttestations wB).s.tasks.getD 2 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wB)) (settleAttestations wB) ∧
    ((settleAttestations wC).s.tasks.getD 2 default).wait = WaitJoin ∧
    SameStepping (settlePass (settleAttestations wC)) (settleAttestations wC) ∧
    ((settleAttestations wHold).s.tasks.getD 0 default).state = TaskDone ∧
    SameStepping (settlePass (settleAttestations wHold)) (settleAttestations wHold) := by
  decide +kernel

/-- Each state's task ids are distinct: the guarantee's hypothesis holds of each. -/
theorem ids_distinct :
    (wA.s.tasks.map (·.id)).Nodup ∧ (wB.s.tasks.map (·.id)).Nodup ∧ (wC.s.tasks.map (·.id)).Nodup ∧
    (wHold.s.tasks.map (·.id)).Nodup := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SettleAgain.one_pass_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_pass_leaves
/-- info: 'Workflow.Witnesses.SettleAgain.settle_leaves_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_nothing
/-- info: 'Workflow.Witnesses.SettleAgain.ids_distinct' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ids_distinct

end Workflow.Witnesses.SettleAgain
