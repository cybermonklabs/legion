import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressStalls

/-!
# A close that forgets the settle's release (INFRA-3570)

LEGION's rule and ruling (a): a task the settle's guard holds waits for the verifying that holds it (`WaitVerifying`),
and the next settle's first pass (`releaseVerifying`) gives it back its wait once no task verifies. What the close
leaves, `close_verifying` (`ProgressCloseWhole.lean`): every wait for a verifying has a task that verifies
(`VerifyingStands`), so the hold is a next move (`NextMove.heldByVerifying`) and no stall.

The plant `forgetsRelease` is the copy (`step`) except at the `Settle` of `heldNoVerifier`, where it leaves the state as
it was: the release skipped. In `heldNoVerifier` task `a` passed and waits for a verifying, and no task verifies (that
verifying ended). The plant's close leaves `a` waiting for a verifying no task holds (`plant_close`), so the statement
`close_verifying` proves of the copy fails of the plant (`refutes`).

Controls: the copy meets the statement over every close (`control`, which is `close_verifying`); and at the same state
the copy's settle differs from the plant only by the release, which leaves `a` waiting for nothing, and the copy's close
leaves every wait for a verifying with a task that verifies (`copy_releases`).
-/

namespace Workflow.Faults.ReleaseForgotten

open Workflow Progress Close Stalls

/-- The statement `close_verifying` proves of the copy, read over any step: every wait for a verifying that a close
meeting its contract leaves has a task that verifies. -/
def CloseLeavesVerifier (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (tm : Core.Time) (mid post : List Act), Progress.Inv s →
    Progress.Inv (Progress.closeFact stepFn s tm mid post) → Progress.CloseOK stepFn tm mid post s →
    Close.VerifyingStands (Progress.closeFact stepFn s tm mid post)

/-- Task `a` implements at place 1 and attests itself at its test, place 2; it passed at `h1`, its own head read, and
waits for the verifying that held it. -/
def heldTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep], «at» := 2, state := TaskPassed, wait := WaitVerifying,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }],
    readComparedKnown := true }

/-- `a` held for a verifying that has ended: no task verifies. `a`'s test's evidence attests it at `h0`. -/
def heldNoVerifier : State :=
  { (default : State) with
    attests := true, tasks := [heldTask], runningAgentsKnown := true, runs := [ran "a" Tester "t" 2 2],
    evidence := [{ (default : Attestation) with
      task := "a", attester := "a", position := 2, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

def settleEvent : Event := NewSettle 300

/-- The plant: the copy, except at `heldNoVerifier`'s `Settle`, where it skips the release and leaves the state as it
was. -/
def forgetsRelease (s : State) (e : Event) : State × List Effect :=
  if s = heldNoVerifier ∧ e = settleEvent then (heldNoVerifier, []) else step s e

/-- The plant's close at `heldNoVerifier` leaves it as it was: `a` still waits for a verifying. -/
theorem plant_close : Progress.closeFact forgetsRelease heldNoVerifier 300 [] [] = heldNoVerifier := by
  decide +kernel

theorem held_inv : Progress.Inv heldNoVerifier := by inv_dec (fun _ => 0)

/-- The plant's close meets its contract: its `Settle` mints nothing and its `AgentAvailable` mints ids above 0. -/
theorem plant_ok : Progress.CloseOK forgetsRelease 300 [] [] heldNoVerifier :=
  ⟨by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- **The fault**: the plant's close keeps the invariant and meets its contract, and leaves `a` waiting for a verifying
while no task verifies. -/
theorem refutes : ¬ CloseLeavesVerifier forgetsRelease := by
  intro h
  have hv := h heldNoVerifier 300 [] [] held_inv (by rw [plant_close]; exact held_inv) plant_ok
  rw [plant_close] at hv
  have hn : ¬ Close.VerifyingStands heldNoVerifier := by
    unfold Close.VerifyingStands
    decide +kernel
  exact hn hv

/-- **The control**: the copy meets the statement over every close (`close_verifying`). -/
theorem control : CloseLeavesVerifier step := fun s tm mid post hs hS hM =>
  Close.close_verifying s tm mid post hs hS hM

/-- The control at the same state: the copy's settle differs from the plant only by the release, which leaves `a`
waiting for nothing, and the copy's close leaves every wait for a verifying with a task that verifies. -/
theorem copy_releases :
    (step heldNoVerifier settleEvent).1.tasks = [{ heldTask with wait := "" }] ∧
      Close.VerifyingStands (Progress.closeFact step heldNoVerifier 300 [] []) := by
  refine ⟨by decide +kernel, ?_⟩
  unfold Close.VerifyingStands
  decide +kernel

/-- info: 'Workflow.Faults.ReleaseForgotten.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReleaseForgotten.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReleaseForgotten.copy_releases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_releases

end Workflow.Faults.ReleaseForgotten
