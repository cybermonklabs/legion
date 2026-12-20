import Cores.Workflow.Proofs

/-!
# A pass that writes the verifying task's place and loses the witness (INFRA-3570)

Clause 14 of `ValidReportAdvances` reads its kept task through `Workflow.KeptFrom`: waiting for its attestation, waiting
for a verifying, or done; and where the state's task ids are distinct, a task that waits for a verifying names a task
of the output that verifies. The settle carries that verifying half as `Workflow.Kept` (`Workflow.settle_soFar`, under
distinct ids), and keeps it unless it emits. The settle's guard passes and moves only a running task, so no pass writes
the place of the verifying task a wait for a verifying reads (`keeps_passAttested`, `keeps_moveOn` take that the written
task does not verify).

The plant `losesWitness` is the copy's settle followed by a pass written at place 1 that emits nothing: the task there
passed, its wait left. On `heldWait`, task `a` runs and waits for the verifying of task `v` at place 1. The plant passes
`v`, so `a` waits for a verifying no task holds, and nothing was emitted: clause 14's kept task fails (`refutes`).

Controls: the copy's settle meets the statement over every stepping (`control`, `Workflow.settle_soFar`); and on the
same stepping the copy's settle writes no task and emits nothing, so `a` stays kept (`copy_keeps`).
-/

namespace Workflow.Faults.PassLosesWitness

open Workflow

/-- `Workflow.settle_soFar`'s statement, read over any settle: a kept task stays kept unless the settle emits. -/
def SettleKeepsKept (settle : Stepping → Stepping) : Prop :=
  ∀ (i : Nat) (st : Stepping), (st.s.tasks.map (·.id)).Nodup → Workflow.Kept (st.s.tasks.getD i default) st.s →
    Workflow.SoFar i st (settle st)

/-- The plant: the copy's settle, then the task at place 1 passed with its wait left, and nothing emitted. -/
def losesWitness (st : Stepping) : Stepping :=
  { settleAttestations st with
    s.tasks := (settleAttestations st).s.tasks.set 1
      { (settleAttestations st).s.tasks.getD 1 default with state := TaskPassed, wait := "" } }

def implStepA : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- Task `a`, running at its implementation, waiting for the verifying that holds it. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStepA], «at» := 1, state := TaskRunning, wait := WaitVerifying }

/-- Task `v`, verifying at its merge. -/
def vTask : Task :=
  { (default : Task) with id := "v", line := [implStepA], «at» := 1, state := TaskVerifying }

/-- `a` held while `v` verifies, on a plan that attests. -/
def heldWait : Stepping :=
  { s := { (default : State) with attests := true, tasks := [aTask, vTask] }, effects := [], «at» := 300 }

/-- **The fault**: `a` is kept in `heldWait`, and the plant passes `v`, emits nothing, and leaves `a` waiting for a
verifying no task holds. -/
theorem refutes : ¬ SettleKeepsKept losesWitness := by
  intro h
  obtain ⟨m, hm, hk⟩ := h 0 heldWait (by decide) (by decide)
  have he : (losesWitness heldWait).effects = [] := by decide +kernel
  have hm0 : m = [] := by
    rw [he] at hm
    simpa [heldWait] using hm.symm
  rcases hk with hne | hk
  · exact hne hm0
  · exact absurd hk (by decide +kernel)

/-- **The control**: the copy's settle meets the statement over every stepping. -/
theorem control : SettleKeepsKept settleAttestations := fun i st hN hK => Workflow.settle_soFar i st hN hK

/-- The control on the same stepping: the copy's settle writes no task and emits nothing, so `a` stays kept. -/
theorem copy_keeps :
    (settleAttestations heldWait).s.tasks = heldWait.s.tasks ∧ (settleAttestations heldWait).effects = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.PassLosesWitness.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.PassLosesWitness.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.PassLosesWitness.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps

end Workflow.Faults.PassLosesWitness
