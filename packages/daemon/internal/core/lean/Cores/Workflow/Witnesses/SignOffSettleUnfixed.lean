import Cores.Workflow.ProgressCloseLacking
import Cores.Workflow.ProgressStalls
import Cores.Workflow.SignOffRules

/-!
# The sign-off pass changes what the SHARED stall `SettleUnfixed` reads (INFRA-6532 S4, M1)

The close reads the SHARED stall "Settle fixpoint" on the stepping the settle's first two passes leave
(`Close.settleFix`: the settle of the attestations, then the owner's sign-offs). Since the core takes the owner's
sign-off on every plan (the review of cybermonklabs/legion#11047, M1), the sign-off pass moves tasks of a plan that
attests after the settle of the attestations, so one more attestation settle pass can change a task that the settle of
the attestations alone left settled. `readings_differ` is such a state, decided by the kernel, with `Inv`:

- `u` implements, done at its passed head `h1`. `t` implements nothing: a review, then the owner's acceptance, no
  merge. It needs `u`, and its joined head is `h1`, `u`'s work, which is what makes its join current: its
  `joinedInputs` hold no head of `u`.
- `t` stands signed off at its acceptance (place 2), its reviewer's row approved at `h2`.
- The settle of the attestations leaves the state, and one more pass leaves it again: no stall
  (`¬ SettleUnfixed (settleAttestations st)`).
- The sign-off pass moves `t` past its line's last place: passed, its pass recording `h2` (the accepted review's
  approved head, `passHead`) as its passed and joined head. Now `t`'s join is not current (`h2` is not `u`'s head), so
  one more attestation settle rejoins it (`RejoinsIdle`): the stall holds (`SettleUnfixed (settleFix st)`).

The direction: `SettleUnfixed (settleFix ..)` holds where `SettleUnfixed (settleAttestations ..)` does not.
`Close.settleUnfixed_settleFix` takes the premise that excludes this state (a plan that does not attest, or no task
signed off after the settle of the attestations); `t` is signed off in the settle of the attestations' output
(`signed_after_attestations`).
-/

namespace Workflow.Witnesses.SignOffSettleUnfixed

open SignOffRules Progress

/-- `u` implements, done at its passed head `h1`. -/
def uDone : Task := { (default : Task) with
  id := "u", line := [fixStep Implementing Implementer "i" true], «at» := 1, state := TaskDone, passedHead := "h1" }

/-- `t` implements nothing (a review, then the owner's acceptance, no merge), needs `u`, joined at `h1`, and stands at
its acceptance with no wait. -/
def tSigned : Task := { (default : Task) with
  id := "t", line := [fixStep Reviewing Reviewer "r", fixStep Accepting Architect ownerClaim false true], «at» := 2,
  state := TaskRunning, needs := ["u"], joinedHead := "h1" }

/-- `t`'s reviewer approved at `h2`. -/
def approvedRow : Row := { (default : Row) with
  task := "t", place := 1, role := Reviewer, claim := "r", commit := "h2", completed := 150,
  decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" } }

/-- The owner's sign-off of `t`'s acceptance, as the loader presents it. -/
def signedRow : Row := { (default : Row) with task := "t", place := 2, role := Architect, completed := 200 }

/-- A plan that attests, with `u` done and `t` signed off at its acceptance. -/
def witness : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 1, owner := ownerClaim, attests := true,
  tasks := [uDone, tSigned], rows := [approvedRow, signedRow], runningAgentsKnown := true }

/-- `t` needs `u`. -/
def rankW (x : String) : Nat := if x = "u" then 0 else 1

/-- `t` stands signed off in the settle of the attestations' output, so `settleUnfixed_settleFix`'s premise fails. -/
theorem signed_after_attestations :
    witness.attests = true ∧
      SignedOff (settleAttestations { s := witness, effects := [], «at» := 300 }).s
        ((settleAttestations { s := witness, effects := [], «at» := 300 }).s.tasks.getD 1 default) := by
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

/-- What the sign-off pass leaves of `t`: passed at its acceptance, `h2` recorded as its passed and joined head. -/
theorem signOff_records :
    let t := (Close.settleFix witness 300).s.tasks.getD 1 default
    t.state = TaskPassed ∧ t.«at» = 2 ∧ t.passedHead = "h2" ∧ t.joinedHead = "h2" := by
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

/-- info: 'Workflow.Witnesses.SignOffSettleUnfixed.signed_after_attestations' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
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
info: 'Workflow.Witnesses.SignOffSettleUnfixed.close_premises' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms close_premises

end Workflow.Witnesses.SignOffSettleUnfixed
