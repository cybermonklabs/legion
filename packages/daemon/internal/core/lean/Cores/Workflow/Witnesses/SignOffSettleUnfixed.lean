import Cores.Workflow.ProgressCloseLacking
import Cores.Workflow.ProgressStalls
import Cores.Workflow.SettleDetermined

/-!
# The targeted re-settle left a task unsettled; the settle run to rest does not (INFRA-6532 S4, M1)

Before Go 812d36f2, the sign-off pass settled again only the tasks its loop moved (`resettleMoved`, Go's tail of
`settleSignOffs` at 10fe4e16, `core/workflow/settle.go:149-157`). A move can change what **another** task's join reads,
and that re-settle never visited the other task. Go now runs the pass to rest (`settleSignOffsToRest`): while the pass
moves a task on a plan that attests, the whole attestation settle and the pass again. `targetedSignOffs` is the old
pass, copied here word for word from the copy at 10fe4e16 (`oldWalk`, `oldSettleAttestationOf`, `oldResettleMoved`),
and the rule of the pass run to rest (`SettlePasses.SignOffsRested`, through `SignOffsRestedFor`) refutes it at `abAt`
(`refutes`); `copy_meets` is the control, and `control` the same state with `b` joined at `a`'s new head, where the old
pass and the copy agree.

The state `witness`, decided by the kernel, with `Inv`:

- `a` implements nothing (a review, then the owner's acceptance, no merge) and needs nothing, so its join is always
  current. It stands signed off at its acceptance (place 2), its reviewer's row approved at `h2`.
- `b` implements nothing and needs `a`. It passed on an earlier join of `a` at `h1` (`joinedInputs` holds `a` at
  `h1`), and `a` has since gone back through its review. While `a` runs, `b`'s join is not ready (`joinInputs` reads
  only a need that passed), so the settle of the attestations leaves `b`.
- The pass moves `a` past its line's last place: passed, its pass recording `h2` (the accepted review's approved head,
  `passHead`) as its passed and joined head. `b`'s join is now ready and holds `a` at `h1`, not `h2`: it is no longer
  current. The old pass re-settled `a` alone and left `b` passed; the pass run to rest settles the attestations again
  and rejoins `b` (`differs`). So the SHARED stall "Settle fixpoint" read after the sign-offs, `Close.settleFix`, no
  longer holds here: the settle is fixed after the sign-off, as before it (`readings_agree`).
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
                    verdict := row.verdict, summary := row.summary, body := row.report } ended worked)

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

/-- The rule of the pass run to rest, as a statement of a pass `p`. -/
def SignOffsRestedFor (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → SignOffsRested st (p st)

/-- Control: the copy's pass run to rest meets the rule. -/
theorem copy_meets : SignOffsRestedFor settleSignOffsToRest := fun st hN => signOffsRested_copy st hN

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

/-- The stepping the sign-offs read at the witness's `Settle`: the attestation settle's output. -/
def abAt : Stepping := settleAttestations { s := witness, effects := [], «at» := 300 }

/-- `a` stands signed off in the settle of the attestations' output, on a plan that attests. -/
theorem signed_after_attestations :
    witness.attests = true ∧ SignedOff abAt.s (abAt.s.tasks.getD 0 default) := by
  decide +kernel

/-- **The old pass and the pass run to rest differ at `abAt`**: both move `a` to passed with `h2` as its passed and
joined head; the old pass leaves `b` passed, joined at `h1`; the pass run to rest rejoins `b`, running, waiting for the
join of its next attempt. -/
theorem differs :
    ((targetedSignOffs abAt).s.tasks.getD 0 default).state = TaskPassed ∧
      ((targetedSignOffs abAt).s.tasks.getD 0 default).passedHead = "h2" ∧
      (targetedSignOffs abAt).s.tasks.getD 1 default = bPassed "h1" ∧
      ((settleSignOffsToRest abAt).s.tasks.getD 0 default).joinedHead = "h2" ∧
      ((settleSignOffsToRest abAt).s.tasks.getD 1 default).state = TaskRunning ∧
      ((settleSignOffsToRest abAt).s.tasks.getD 1 default).wait = WaitJoin ∧
      ((settleSignOffsToRest abAt).s.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-- **The rule refutes the old pass**: the rule fixes the pass's output (`SettleDetermined.signOffsRested_unique`), the
copy meets it, and the two differ at `abAt`. -/
theorem refutes : ¬ SignOffsRestedFor targetedSignOffs := by
  intro h
  have hN : (abAt.s.tasks.map (·.id)).Nodup := by decide +kernel
  have he := SettleDetermined.signOffsRested_unique (h abAt hN) (copy_meets abAt hN)
  have h1 := differs.2.2.1
  have h2 := differs.2.2.2.2.1
  rw [he] at h1
  rw [h1] at h2
  exact absurd h2 (by decide)

/-- **The settle is fixed after the sign-off**: at the witness, the stall reads the same after the sign-offs run to
rest as after the attestation settle alone, and holds after neither; on a state that keeps `Inv`. -/
theorem readings_agree :
    Progress.Inv witness ∧ ¬ Close.SettleUnfixed (Close.settleFix witness 300) ∧
      ¬ Close.SettleUnfixed (settleAttestations { s := witness, effects := [], «at» := 300 }) := by
  refine ⟨by inv_dec rankW, ?_, ?_⟩
  · unfold Close.SettleUnfixed Close.settleFix
    decide +kernel
  · unfold Close.SettleUnfixed
    decide +kernel

/-- **Control**: the same state with `b` joined at `h2`, `a`'s new head. The pass moves `a` as before, `b`'s join is
current after it, and the old pass and the copy leave the same state and effects there: the old pass differs only where
a move leaves another task's join stale. -/
theorem control :
    Progress.Inv (stateAt "h2") ∧ ¬ Close.SettleUnfixed (Close.settleFix (stateAt "h2") 300) ∧
      (targetedSignOffs (settleAttestations { s := stateAt "h2", effects := [], «at» := 300 })).s =
        (settleSignOffsToRest (settleAttestations { s := stateAt "h2", effects := [], «at» := 300 })).s ∧
      (targetedSignOffs (settleAttestations { s := stateAt "h2", effects := [], «at» := 300 })).effects =
        (settleSignOffsToRest (settleAttestations { s := stateAt "h2", effects := [], «at» := 300 })).effects := by
  refine ⟨by inv_dec rankW, ?_, by decide +kernel, by decide +kernel⟩
  unfold Close.SettleUnfixed Close.settleFix
  decide +kernel

/-- The witness is in `closeProgress_step`'s domain with no engine acts (`mid = post = []`): `Inv` before and after the
close, its contract `CloseOK`, and `Kept` of its result; so the close of this state enters the stall's branch, where
the reading of the settle of the attestations alone would not. -/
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
