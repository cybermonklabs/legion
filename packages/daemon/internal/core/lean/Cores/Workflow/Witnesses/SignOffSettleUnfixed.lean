import Cores.Workflow.ProgressCloseLacking
import Cores.Workflow.ProgressStalls
import Cores.Workflow.SignOffRules

/-!
# The sign-off pass can leave a task the attestation settle would change (INFRA-6532 S4, M1)

The close reads the SHARED stall "Settle fixpoint" on the stepping the settle's first two passes leave
(`Close.settleFix`: the settle of the attestations, then the owner's sign-offs). Since the core takes the owner's
sign-off on every plan (the review of cybermonklabs/legion#11047, M1), the sign-off pass moves tasks of a plan that
attests after the settle of the attestations. Its re-settle (`resettleMoved`, Go's tail of `settleSignOffs`,
`core/workflow/settle.go:149-157` at 10fe4e16) settles again only the tasks the loop moved. A move can change what
**another** task's join reads, and the re-settle never visits that task. `readings_differ` is such a state, decided
by the kernel, with `Inv`:

- `a` implements nothing (a review, then the owner's acceptance, no merge) and needs nothing, so its join is always
  current. It stands signed off at its acceptance (place 2), its reviewer's row approved at `h2`.
- `b` implements nothing and needs `a`. It passed on an earlier join of `a` at `h1` (`joinedInputs` holds `a` at
  `h1`), and `a` has since gone back through its review. While `a` runs, `b`'s join is not ready
  (`joinInputs` reads only a need that passed), so the settle of the attestations leaves `b`, and one more pass
  leaves it too: no stall (`¬ SettleUnfixed (settleAttestations st)`).
- The sign-off pass moves `a` past its line's last place: passed, its pass recording `h2` (the accepted review's
  approved head, `passHead`) as its passed and joined head. `a`'s own join stays current, so the re-settle of `a`
  changes nothing. Now `b`'s join is ready and holds `a` at `h1`, not `h2`: it is no longer current, and the settle
  of the attestations would rejoin `b` (`settleAttestationOf`'s first branch, Go's `attest.go:1073-1077`). `b` is not
  an id the loop moved (`signOffMoved`), so the pass's re-settle does not visit it: the stall holds
  (`SettleUnfixed (settleFix st)`).

The direction: `SettleUnfixed (settleFix ..)` holds where `SettleUnfixed (settleAttestations ..)` does not.
`Close.settleUnfixed_settleFix` takes the premise that excludes this state (a plan that does not attest, or no task
signed off after the settle of the attestations); `a` is signed off in the settle of the attestations' output
(`signed_after_attestations`). `control` is the same state with `b` joined at `h2`, `a`'s new head: there the pass
leaves the settle fixed, so the reading can come out either way.
-/

namespace Workflow.Witnesses.SignOffSettleUnfixed

open SignOffRules Progress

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

/-- `a` stands signed off in the settle of the attestations' output, so `settleUnfixed_settleFix`'s premise fails. -/
theorem signed_after_attestations :
    witness.attests = true ∧
      SignedOff (settleAttestations { s := witness, effects := [], «at» := 300 }).s
        ((settleAttestations { s := witness, effects := [], «at» := 300 }).s.tasks.getD 0 default) := by
  decide +kernel

/-- **The two readings of the stall differ**: one more attestation settle pass changes a task of the settle's first
two passes (`settleFix`), and none of the settle of the attestations alone; on a state that keeps `Inv`. -/
theorem readings_differ :
    Progress.Inv witness ∧ Close.SettleUnfixed (Close.settleFix witness 300) ∧
      ¬ Close.SettleUnfixed (settleAttestations { s := witness, effects := [], «at» := 300 }) := by
  refine ⟨by inv_dec rankW, ?_, ?_⟩
  · unfold Close.SettleUnfixed Close.settleFix
    decide +kernel
  · unfold Close.SettleUnfixed
    decide +kernel

/-- What the sign-off pass leaves: `a` passed with `h2` as its passed and joined head; the loop moved `a` alone, so
the re-settle visits `a` alone; `b` still passed, and one more attestation settle rejoins `b` (back at its first
attesting place, running, waiting for the join of its next attempt). -/
theorem signOff_records :
    let st : Stepping := settleAttestations { s := witness, effects := [], «at» := 300 }
    let out := Close.settleFix witness 300
    let a := out.s.tasks.getD 0 default
    let b := out.s.tasks.getD 1 default
    let b' := (settleAttestations out).s.tasks.getD 1 default
    signOffMoved st = ["a"] ∧ a.state = TaskPassed ∧ a.passedHead = "h2" ∧ a.joinedHead = "h2" ∧
      b = bPassed "h1" ∧ b'.state = TaskRunning ∧ b'.wait = WaitJoin ∧ b'.pass = 1 := by
  decide +kernel

/-- **Control**: the same state with `b` joined at `h2`, `a`'s new head. The pass moves `a` as before, and `b`'s join
is current after it: the settle is fixed after the pass. -/
theorem control :
    Progress.Inv (stateAt "h2") ∧ ¬ Close.SettleUnfixed (Close.settleFix (stateAt "h2") 300) ∧
      ((Close.settleFix (stateAt "h2") 300).s.tasks.getD 0 default).state = TaskPassed := by
  refine ⟨by inv_dec rankW, ?_, by decide +kernel⟩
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
info: 'Workflow.Witnesses.SignOffSettleUnfixed.signed_after_attestations' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms signed_after_attestations
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.readings_differ' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readings_differ
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.signOff_records' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOff_records
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Witnesses.SignOffSettleUnfixed.close_premises' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms close_premises

end Workflow.Witnesses.SignOffSettleUnfixed
