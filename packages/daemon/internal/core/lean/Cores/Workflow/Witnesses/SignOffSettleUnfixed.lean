import Cores.Workflow.ProgressCloseLacking
import Cores.Workflow.ProgressStalls
import Cores.Workflow.SettleDetermined

/-!
# The targeted re-settle left a task unsettled; the settle's rounds do not (INFRA-6532 S4, M1)

Before Go 812d36f2, a `Settle` ran one pass of the attestation settle, then the sign-off pass, which settled again only
the tasks its loop moved (`resettleMoved`; Go at 10fe4e16, `core/workflow/settle.go:34-37` and the tail of
`settleSignOffs`, 149-157, with `settleAttestations` one pass, `attest.go:1055-1064`). A move can change what
**another** task's join reads, and that re-settle never visited the other task. The copy now repeats its round
(`attestRound`: the sign-off pass, then the pass of the attestation settle) until a round changes nothing
(`settleAttestations`). `targetedSignOffs` is the old pass, copied here word for word from the copy at 10fe4e16
(`oldWalk`, `oldSettleAttestationOf`, `oldResettleMoved`), and `targetedSettle` the old settle of the attestations:
one pass, then that sign-off pass. This states the old Go: its attestation settle was one pass, and main's repeat of
that pass (#11227) came to this line only after 812d36f2 had fixed the re-settle. The copy's rounds with the targeted
pass in place of the sign-off pass would not state it: the pass after the targeted pass joins `b` again in the same
round. The settle's round rule (`SettlePasses.AttestationsRepeated`, through `RepeatedFor`) refutes the old settle at
`abAt` (`refutes`); `copy_meets` is the control, and `control` the same state with `b` joined at `a`'s new head, where
the old settle and the copy agree.

The state `witness`, decided by the kernel, with `Inv`:

- `a` implements nothing (a review, then the owner's acceptance, no merge) and needs nothing, so its join is always
  current. It stands signed off at its acceptance (place 2), its reviewer's row approved at `h2`.
- `b` implements nothing and needs `a`. It passed on an earlier join of `a` at `h1` (`joinedInputs` holds `a` at
  `h1`), and `a` has since gone back through its review. While `a` runs, `b`'s join is not ready (`joinInputs` reads
  only a need that passed), so the pass of the attestation settle leaves `b`, and `a` signed off
  (`signed_after_attestations`).
- The sign-off moves `a` past its line's last place: passed, its pass recording `h2` (the accepted review's approved
  head, `passHead`) as its passed and joined head. `b`'s join is now ready and holds `a` at `h1`, not `h2`: it is no
  longer current. The old pass re-settled `a` alone and left `b` passed; the copy's round runs the pass of the
  attestation settle after the sign-off pass, which rejoins `b` (`differs`). So one more pass of the attestation
  settle changes a task of the old settle's output, the SHARED stall "Settle fixpoint", and changes nothing of the
  copy's, nor does one more sign-off pass (`readings_agree`).
-/

namespace Workflow.Witnesses.SignOffSettleUnfixed

open SignOffRules Progress SettlePasses

/-! ## The old pass, the copy at 10fe4e16 -/

/-- The attestation settle of task `t` as `settled` holds it (the copy's `settleAttestationOf` at 10fe4e16, Go's of
`core/workflow/attest.go` there). -/
def oldSettleAttestationOf (settled : State) (t : Task) (st : Stepping) : Stepping := Id.run do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return rejoinAttester st ti
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    return st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    return rejoinAttester st ti
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := moveEnding st.s t step.phase row entry
  return acceptedMove step.phase t st.effects.length
    (moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                    verdict := row.verdict, summary := row.summary, body := row.report,
                    record := row.record } ended worked)

/-- The old pass's loop, and the ids of the tasks it moved (the copy's `signOffWalk` at 10fe4e16). -/
def oldWalk (st : Stepping) : Stepping × List String := Id.run do
  if st.s.lingers || signOffHeld st.s then
    return (st, [])
  let mut st := st
  let mut moved : List String := []
  for ti in [0:st.s.tasks.length] do
    let t := st.s.tasks.getD ti default
    if !signedOff st.s t then
      continue
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
    let (_, worked) := endingOf st.s t Accepting row entry
    st := acceptedMove step.phase t st.effects.length (moveOn st ti (acceptedReport st.s t) default worked)
    moved := moved ++ [t.id]
  return (st, moved)

/-- The attestation settle of each task the old loop moved (the copy's `resettleMoved` at 10fe4e16). -/
def oldResettleMoved (settled : State) (moved : List String) (st : Stepping) : Stepping := Id.run do
  let mut st := st
  for id in moved do
    let (t, ok) := taskOf settled.tasks id
    if ok then
      st := oldSettleAttestationOf settled t st
  return st

/-- **The planted pass**: the old sign-off pass, its loop, then on a plan that attests the attestation settle again of
each task the loop moved, and no other (the copy's `settleSignOffs` at 10fe4e16). -/
def targetedSignOffs (st : Stepping) : Stepping :=
  let out := (oldWalk st).1
  let moved := (oldWalk st).2
  if !out.s.attests || moved.isEmpty then out else oldResettleMoved out.s moved out

/-- **The planted settle of the attestations**, Go's at 10fe4e16 (`settle.go:35-36` there): one pass of the
attestation settle (`settlePass`; Go's `settleAttestations` there), then the old sign-off pass. -/
def targetedSettle (st : Stepping) : Stepping := targetedSignOffs (settlePass st)

/-- The settle's round rule over a settle of the attestations `f`: at every input whose tasks' ids are distinct, `f`'s
output is the chain of rounds `SettlePasses.AttestationsRepeated` states. -/
def RepeatedFor (f : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsRepeated st (f st)

/-- Control: the copy's settle of the attestations meets the rule. -/
theorem copy_meets : RepeatedFor settleAttestations := fun st hN => copy_repeated st hN

/-! ## The state -/

/-- `a` implements nothing (a review, then the owner's acceptance), needs nothing, and stands at its acceptance with
no wait. -/
def aSigned : Task := { (default : Task) with
  id := "a", line := [fixStep Reviewing Reviewer "r", fixStep Accepting Architect ownerClaim false true], «at» := 2,
  state := TaskRunning }

/-- `a`'s reviewer approved at `h2`. -/
def approvedRow : Row := { (default : Row) with
  task := "a", place := 1, role := Reviewer, claim := "r", commit := "h2", completed := 150,
  decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" } }

/-- The owner's sign-off of `a`'s acceptance, as the loader presents it. -/
def signedRow : Row := { (default : Row) with task := "a", place := 2, role := Architect, completed := 200 }

/-- `b` implements nothing, needs `a`, and passed on its join of `a` at `joinedAt`. -/
def bPassed (joinedAt : String) : Task := { (default : Task) with
  id := "b", line := [fixStep Reviewing Reviewer "r2"], «at» := 1, state := TaskPassed, needs := ["a"],
  joinedInputs := [{ key := "a", head := joinedAt }], joinedHead := "hb", passedHead := "hb" }

/-- A plan that attests, with `a` signed off at its acceptance and `b` passed on its join of `a` at `joinedAt`. -/
def stateAt (joinedAt : String) : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 1, owner := ownerClaim, attests := true,
  tasks := [aSigned, bPassed joinedAt], rows := [approvedRow, signedRow], runningAgentsKnown := true }

/-- The witness: `b` joined `a` at `h1`, before `a`'s second review. -/
def witness : State := stateAt "h1"

/-- `b` needs `a`. -/
def rankW (x : String) : Nat := if x = "a" then 0 else 1

/-- The stepping the witness's `Settle` at 300 settles the attestations from. -/
def abAt : Stepping := { s := witness, effects := [], «at» := 300 }

/-- `a` stands signed off in the output of the pass of the attestation settle, the stepping the old sign-off pass read,
on a plan that attests. -/
theorem signed_after_attestations :
    witness.attests = true ∧ SignedOff (settlePass abAt).s ((settlePass abAt).s.tasks.getD 0 default) := by
  decide +kernel

/-- **The old settle and the copy's differ at `abAt`**: both move `a` to passed with `h2` as its passed and joined
head; the old settle leaves `b` passed, joined at `h1`; the copy's round rejoins `b`, running, waiting for the join of
its next attempt. -/
theorem differs :
    ((targetedSettle abAt).s.tasks.getD 0 default).state = TaskPassed ∧
      ((targetedSettle abAt).s.tasks.getD 0 default).passedHead = "h2" ∧
      (targetedSettle abAt).s.tasks.getD 1 default = bPassed "h1" ∧
      ((settleAttestations abAt).s.tasks.getD 0 default).joinedHead = "h2" ∧
      ((settleAttestations abAt).s.tasks.getD 1 default).state = TaskRunning ∧
      ((settleAttestations abAt).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((settleAttestations abAt).s.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-- **The rule refutes the old settle**: the rule fixes the settle's output (`SettleDetermined.repeated_unique`), the
copy meets it, and the two differ at `abAt`. -/
theorem refutes : ¬ RepeatedFor targetedSettle := by
  intro h
  have hN : (abAt.s.tasks.map (·.id)).Nodup := by decide +kernel
  have he := SettleDetermined.repeated_unique hN (h abAt hN) (copy_meets abAt hN)
  have h1 := differs.2.2.1
  have h2 := differs.2.2.2.2.1
  rw [he] at h1
  rw [h1] at h2
  exact absurd h2 (by decide)

/-- **The settle is fixed after the sign-off**: at the witness, a state that keeps `Inv`, one more pass of the
attestation settle and one more sign-off pass each change nothing of the stepping the settle leaves (`Close.settleFix`,
the reading of the SHARED stall "Settle fixpoint" the close takes, `Close.settleFix_fixpoint`): the two readings agree.
The close's settle begins with the release of the verifying holds, so the fixpoint is read of
`settleAttestations (releaseVerifying abAt)`, which is `Close.settleFix witness 300`.
After the old settle one more pass of the attestation settle changes a task: it rejoins `b`. -/
theorem readings_agree :
    Progress.Inv witness ∧ settlePass (Close.settleFix witness 300) = Close.settleFix witness 300 ∧
      settleSignOffs (Close.settleFix witness 300) = Close.settleFix witness 300 ∧
      (settlePass (targetedSettle abAt)).s.tasks ≠ (targetedSettle abAt).s.tasks := by
  have hN : (witness.tasks.map (·.id)).Nodup := by decide +kernel
  exact ⟨by inv_dec rankW, Close.settleFix_fixpoint witness 300 hN,
    SettleFixpoint.settle_signOffs_fixpoint (releaseVerifying abAt) (by rw [releaseVerifying_ids]; exact hN),
    by decide +kernel⟩

/-- **Control**: the same state with `b` joined at `h2`, `a`'s new head. The sign-off moves `a` as before, `b`'s join
is current after it, and the old settle and the copy leave the same state and effects there: the old settle differs
only where a move leaves another task's join stale. One more pass changes nothing of the copy's settle, nor any task of
the old settle's output there. -/
theorem control :
    Progress.Inv (stateAt "h2") ∧
      settlePass (Close.settleFix (stateAt "h2") 300) = Close.settleFix (stateAt "h2") 300 ∧
      (settlePass (targetedSettle { s := stateAt "h2", effects := [], «at» := 300 })).s.tasks =
        (targetedSettle { s := stateAt "h2", effects := [], «at» := 300 }).s.tasks ∧
      (targetedSettle { s := stateAt "h2", effects := [], «at» := 300 }).s =
        (settleAttestations { s := stateAt "h2", effects := [], «at» := 300 }).s ∧
      (targetedSettle { s := stateAt "h2", effects := [], «at» := 300 }).effects =
        (settleAttestations { s := stateAt "h2", effects := [], «at» := 300 }).effects := by
  exact ⟨by inv_dec rankW, Close.settleFix_fixpoint (stateAt "h2") 300 (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- The witness is in `closeProgress_step`'s domain with no engine acts (`mid = post = []`): `Inv` before and after the
close, its contract `CloseOK`, and `Kept` of its result; so the close's guarantee reads this state, which the old
settle left with `b`'s join stale. -/
theorem close_premises :
    Progress.Inv (runActs step (step witness (NewSettle 300)).1 []) ∧
      Progress.Inv (closeFact step witness 300 [] []) ∧ Progress.CloseOK step 300 [] [] witness ∧
      Progress.Kept (closeFact step witness 300 [] []) := by
  refine ⟨by inv_dec rankW, by inv_dec rankW, ?_, by decide +kernel⟩
  simp only [Progress.CloseOK, ActsOK, HandOrder, and_true]
  decide +kernel

/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_meets
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.signed_after_attestations' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms signed_after_attestations
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.differs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms differs
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.readings_agree' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readings_agree
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.close_premises' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms close_premises

end Workflow.Witnesses.SignOffSettleUnfixed
