import Cores.Workflow.Proofs

/-!
# A pass that writes the verifying task's place and loses the witness

Clause 14 of `ValidReportAdvances` reads its kept task through `Workflow.KeptFrom`: waiting for its attestation, waiting
for a verifying, or done; and where the state's task ids are distinct, a task that waits for a verifying names a task
of the output that verifies. The settle preserves `Workflow.Kept` unless it emits, even with repeated task ids
(`Workflow.settle_soFar`). A gate read preserves a verifying task even at the index it writes: it records heads,
finishes only passed tasks and changes the written task's wait, not its verifying state.

The plant `losesWitness` is the copy's settle followed by a pass written at place 1 that emits nothing: the task there
passed, its wait left. On `heldWait`, task `a` runs and waits for the verifying of task `v` at place 1. The plant passes
`v`, so `a` waits for a verifying no task holds, and nothing was emitted: clause 14's kept task fails (`refutes`).

Controls: the copy's settle meets the statement over every stepping (`control`); on the plant's input the copy
changes no task and emits nothing (`copy_keeps`); and reading a shut gate at the verifying index writes its wait
without losing that verifier (`gate_keeps_written_verifier`).
-/

namespace Workflow.Faults.PassLosesWitness

open Workflow

/-- `Workflow.settle_soFar`'s statement, read over any settle: a kept task stays kept unless the settle emits. -/
def SettleKeepsKept (settle : Stepping → Stepping) : Prop :=
  ∀ (i : Nat) (st : Stepping), SettleAttest.AcceptanceNoAttest st.s → Workflow.Kept (st.s.tasks.getD i default) st.s →
    Workflow.SoFar i st (settle st)

/-- The plant: the copy's settle, then mark task 1 passed with no wait, without emitting an effect. -/
def losesWitness (st : Stepping) : Stepping :=
  { settleAttestations st with
    s.tasks := (settleAttestations st).s.tasks.set 1
      { (settleAttestations st).s.tasks.getD 1 default with state := TaskPassed, wait := "" } }

def implStepA : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- Task `a`, running at its implementation, waiting for the verifying that holds it. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStepA], «at» := 1, state := TaskRunning, wait := WaitVerifying }

/-- Task `v`, the verifier in the fixture. -/
def vTask : Task :=
  { (default : Task) with id := "v", line := [implStepA], «at» := 1, state := TaskVerifying }

/-- `a` held while `v` verifies, on a plan that attests. -/
def heldWait : Stepping :=
  { s := { (default : State) with attests := true, tasks := [aTask, vTask] }, effects := [], «at» := 300 }

/-- **The fault**: `a` is kept in `heldWait`, and the plant passes `v`, emits nothing, and leaves `a` waiting for a
verifying no task holds. -/
theorem refutes : ¬ SettleKeepsKept losesWitness := by
  intro h
  obtain ⟨m, hm, hk⟩ := h 0 heldWait (by decide +kernel) (by decide)
  have he : (losesWitness heldWait).effects = [] := by decide +kernel
  have hm0 : m = [] := by
    rw [he] at hm
    simpa [heldWait] using hm.symm
  rcases hk with hne | hk
  · exact hne hm0
  · exact absurd hk (by decide +kernel)

/-- **The control**: the copy's settle meets the statement over every stepping. -/
theorem control : SettleKeepsKept settleAttestations := Workflow.settle_soFar

/-- The control on the same stepping: the copy's settle writes no task and emits nothing, so `a` stays kept. -/
theorem copy_keeps :
    (settleAttestations heldWait).s.tasks = heldWait.s.tasks ∧ (settleAttestations heldWait).effects = [] := by
  decide +kernel

/-- `v` verifies at the index the gate read writes. `a` keeps the gate shut. -/
def heldGate : Stepping :=
  { heldWait with s.tasks := [aTask, { vTask with
      needs := ["a"], line := [implStepA, { (default : LineStep) with phase := Merging, role := Merger }] }] }

/-- The gate read really writes the wait at `v`'s index, but does not lose `a`'s verifier or emit an effect. -/
theorem gate_keeps_written_verifier :
    let p := passAttested heldGate 1
    p.1 = true ∧ (heldGate.s.tasks.getD 1 default).wait = "" ∧
      (p.2.s.tasks.getD 1 default).wait = WaitAttestation ∧
      (p.2.s.tasks.getD 1 default).state = TaskVerifying ∧
      p.2.s.tasks.getD 0 default = aTask ∧ p.2.effects = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.PassLosesWitness.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.PassLosesWitness.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.PassLosesWitness.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps
/-- info: 'Workflow.Faults.PassLosesWitness.gate_keeps_written_verifier' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms gate_keeps_written_verifier

end Workflow.Faults.PassLosesWitness
